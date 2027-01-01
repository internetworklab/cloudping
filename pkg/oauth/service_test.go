package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/auth"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type testSessionValidator struct {
	claims    *auth.CustomClaimType
	err       error
	lastToken string
}

func (v *testSessionValidator) ValidateToken(_ context.Context, token string) (bool, string, error) {
	_, _, err := v.ParseToken(context.Background(), token)
	return err == nil, "", err
}

func (v *testSessionValidator) ParseToken(_ context.Context, token string) (*jwt.RegisteredClaims, any, error) {
	v.lastToken = token
	if v.err != nil {
		return nil, nil, v.err
	}
	if v.claims == nil {
		return nil, nil, errors.New("invalid test session")
	}
	return &v.claims.RegisteredClaims, v.claims, nil
}

type testTokenIssuer struct {
	claims jwt.MapClaims
	err    error
}

func (i *testTokenIssuer) IssueToken(_ context.Context, claims jwt.MapClaims) (string, error) {
	i.claims = claims
	if i.err != nil {
		return "", i.err
	}
	return "signed-test-token", nil
}

func testSessionClaims() *auth.CustomClaimType {
	now := time.Now().Add(-time.Minute)
	return &auth.CustomClaimType{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: "session-issuer", Subject: "test:subject", Audience: jwt.ClaimStrings{auth.AudSession},
			ID: "old-session-id", IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
		Username: "test-user",
	}
}

func newUnitService() (*Service, *testSessionValidator, *testTokenIssuer) {
	validator := &testSessionValidator{claims: testSessionClaims()}
	issuer := &testTokenIssuer{}
	fixed := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	service := &Service{
		config: Config{
			Origin: "https://example.test", IssuerID: "oauth-issuer", TokenIssuer: issuer,
			SessionValidator: validator, SessionCookieName: "jwt", TokenTTL: time.Hour,
			RequestTTL: 10 * time.Minute, CodeTTL: 5 * time.Minute, DeviceTTL: 10 * time.Minute, PollInterval: 5 * time.Second,
		},
		clock:  func() time.Time { return fixed },
		random: bytes.NewReader(make([]byte, 128)),
	}
	return service, validator, issuer
}

func TestNewServiceDefaultsAndValidation(t *testing.T) {
	issuer := &testTokenIssuer{}
	validator := &testSessionValidator{claims: testSessionClaims()}
	service, err := NewService(Config{
		Client: new(mongo.Client), Database: "oauth_test", Origin: "http://localhost:8082/",
		IssuerID: "issuer", TokenIssuer: issuer, SessionValidator: validator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if service.config.SessionCookieName != "jwt" || service.config.TokenTTL != time.Hour || service.config.RequestTTL != 10*time.Minute || service.config.CodeTTL != 5*time.Minute || service.config.DeviceTTL != 10*time.Minute || service.config.PollInterval != 5*time.Second {
		t.Fatalf("unexpected defaults: %+v", service.config)
	}
	if service.config.Origin != "http://localhost:8082" || service.Handler() != service {
		t.Fatal("origin normalization or Handler integration failed")
	}
	base := Config{Client: new(mongo.Client), Database: "db", Origin: "https://example.test", IssuerID: "issuer", TokenIssuer: issuer, SessionValidator: validator}
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{name: "nil client", mutate: func(c *Config) { c.Client = nil }},
		{name: "database", mutate: func(c *Config) { c.Database = " " }},
		{name: "origin", mutate: func(c *Config) { c.Origin = "https://example.test/path" }},
		{name: "issuer", mutate: func(c *Config) { c.IssuerID = " " }},
		{name: "token issuer", mutate: func(c *Config) { c.TokenIssuer = nil }},
		{name: "validator", mutate: func(c *Config) { c.SessionValidator = nil }},
		{name: "cookie", mutate: func(c *Config) { c.SessionCookieName = "bad cookie" }},
		{name: "token TTL", mutate: func(c *Config) { c.TokenTTL = -time.Second }},
		{name: "request TTL", mutate: func(c *Config) { c.RequestTTL = -time.Second }},
		{name: "code TTL", mutate: func(c *Config) { c.CodeTTL = -time.Second }},
		{name: "device TTL", mutate: func(c *Config) { c.DeviceTTL = -time.Second }},
		{name: "poll interval", mutate: func(c *Config) { c.PollInterval = -time.Second }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := base
			test.mutate(&config)
			if _, err := NewService(config); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
	if err := NewStore(nil, "db").EnsureIndexes(context.Background()); err == nil {
		t.Fatal("nil Mongo store initialized")
	}
}

func TestSameOriginChecks(t *testing.T) {
	service, _, _ := newUnitService()
	tests := []struct {
		name         string
		configOrigin string
		origin       string
		referer      string
		fetchSite    string
		want         bool
	}{
		{name: "origin", origin: "https://example.test", want: true},
		{name: "origin with fetch metadata", origin: "https://example.test", fetchSite: "same-origin", want: true},
		{name: "referer fallback", referer: "https://example.test/login/authorize?x=1", want: true},
		{name: "origin with default HTTPS port", origin: "https://example.test:443", want: true},
		{name: "referer with default HTTPS port", referer: "https://example.test:443/login/authorize?x=1", want: true},
		{name: "origin with default HTTP port", configOrigin: "http://localhost", origin: "http://localhost:80", want: true},
		{name: "referer with default HTTP port", configOrigin: "http://localhost", referer: "http://localhost:80/login/authorize?x=1", want: true},
		{name: "nondefault origin port", origin: "https://example.test:444", want: false},
		{name: "default HTTP port with HTTPS", origin: "https://example.test:80", want: false},
		{name: "missing", want: false},
		{name: "wrong origin", origin: "https://other.test", want: false},
		{name: "null origin", origin: "null", want: false},
		{name: "wrong referer", referer: "https://other.test/login", want: false},
		{name: "cross site metadata", origin: "https://example.test", fetchSite: "cross-site", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service := service
			if test.configOrigin != "" {
				service.config.Origin = test.configOrigin
			}
			r := httptest.NewRequest(http.MethodPost, "/oauth/authorize/decision", nil)
			if test.origin != "" {
				r.Header.Set("Origin", test.origin)
			}
			if test.referer != "" {
				r.Header.Set("Referer", test.referer)
			}
			if test.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", test.fetchSite)
			}
			if got := service.requireSameOrigin(r); got != test.want {
				t.Fatalf("requireSameOrigin = %v, want %v", got, test.want)
			}
		})
	}
	r := httptest.NewRequest(http.MethodPost, "/oauth/authorize/decision", nil)
	r.Header.Add("Origin", "https://example.test")
	r.Header.Add("Origin", "https://other.test")
	if service.requireSameOrigin(r) {
		t.Fatal("multiple Origin headers accepted")
	}
}

func TestReadSessionRequiresCookieAudienceAndSubject(t *testing.T) {
	service, validator, _ := newUnitService()
	r := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	r.Header.Set("Authorization", "Bearer session-token")
	if _, ok := service.readSession(r); ok {
		t.Fatal("Authorization header accepted instead of session cookie")
	}
	r.AddCookie(&http.Cookie{Name: "jwt", Value: "session-token"})
	claims, ok := service.readSession(r)
	if !ok || claims["sub"] != "test:subject" || claims["username"] != "test-user" || validator.lastToken != "session-token" {
		t.Fatalf("valid session not preserved: %v, %v", claims, ok)
	}
	validator.claims.Audience = nil
	if _, ok := service.readSession(r); ok {
		t.Fatal("non-session audience accepted")
	}
	validator.claims.Audience = jwt.ClaimStrings{auth.AudSession}
	validator.claims.Subject = ""
	if _, ok := service.readSession(r); ok {
		t.Fatal("empty subject accepted")
	}
	validator.claims.Subject = "test:subject"
	validator.err = errors.New("expired")
	if _, ok := service.readSession(r); ok {
		t.Fatal("validator error accepted")
	}
}

func TestIssueAccessTokenRebuildsRegisteredClaims(t *testing.T) {
	service, _, issuer := newUnitService()
	snapshot := jwt.MapClaims{
		"iss": "old-issuer", "aud": []any{"other"}, "sub": "test:subject", "username": "test-user",
		"jti": "old-id", "iat": int64(1), "nbf": int64(2), "exp": int64(3), "custom": "preserved",
	}
	token, err := service.issueAccessToken(context.Background(), snapshot)
	if err != nil || token != "signed-test-token" {
		t.Fatalf("issueAccessToken = %q, %v", token, err)
	}
	now := service.now()
	if issuer.claims["iss"] != "oauth-issuer" || issuer.claims["sub"] != "test:subject" || issuer.claims["username"] != "test-user" || issuer.claims["custom"] != "preserved" {
		t.Fatalf("session claims not preserved: %#v", issuer.claims)
	}
	if issuer.claims["jti"] == "old-id" || issuer.claims["iat"] != now.Unix() || issuer.claims["nbf"] != now.Unix() || issuer.claims["exp"] != now.Add(time.Hour).Unix() {
		t.Fatalf("registered claims not rebuilt: %#v", issuer.claims)
	}
	audience, ok := issuer.claims["aud"].([]string)
	if !ok || len(audience) != 1 || audience[0] != auth.AudSession {
		t.Fatalf("audience = %#v", issuer.claims["aud"])
	}
	if snapshot["jti"] != "old-id" {
		t.Fatal("session snapshot was mutated")
	}
	if _, err := service.issueAccessToken(context.Background(), jwt.MapClaims{"username": "missing-subject"}); err == nil {
		t.Fatal("snapshot without subject accepted")
	}
	issuer.err = errors.New("signing failed")
	if _, err := service.issueAccessToken(context.Background(), snapshot); err == nil {
		t.Fatal("issuer failure was ignored")
	}
}

func validCodeTokenValues() url.Values {
	return url.Values{
		"grant_type": []string{authorizationCodeGrant}, "client_id": []string{ClientID},
		"code": []string{strings.Repeat("A", 43)}, "redirect_uri": []string{"http://127.0.0.1:1234/callback"},
		"code_verifier": []string{strings.Repeat("a", 43)},
	}
}

func performForm(service *Service, path string, values url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	service.ServeHTTP(w, r)
	return w
}

func decodeErrorResponse(t *testing.T, recorder *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var response map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode error response: %v; body=%q", err, recorder.Body.String())
	}
	return response
}

func TestTokenRequestValidationWithoutMongo(t *testing.T) {
	service, _, _ := newUnitService()
	tests := []struct {
		name   string
		values url.Values
		want   string
	}{
		{name: "missing grant", values: url.Values{}, want: "invalid_request"},
		{name: "duplicate grant", values: url.Values{"grant_type": []string{"authorization_code", "authorization_code"}}, want: "invalid_request"},
		{name: "refresh not implemented", values: url.Values{"grant_type": []string{"refresh_token"}}, want: "unsupported_grant_type"},
		{name: "unknown grant", values: url.Values{"grant_type": []string{"password"}}, want: "unsupported_grant_type"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := performForm(service, "/oauth/token", test.values)
			if recorder.Code != http.StatusBadRequest || decodeErrorResponse(t, recorder)["error"] != test.want {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("Pragma") != "no-cache" {
				t.Fatal("token error is cacheable")
			}
		})
	}
	codeTests := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "unknown parameter", mutate: func(v url.Values) { v.Set("extra", "x") }},
		{name: "duplicate client", mutate: func(v url.Values) { v["client_id"] = []string{ClientID, ClientID} }},
		{name: "missing code", mutate: func(v url.Values) { v.Del("code") }},
		{name: "bad code shape", mutate: func(v url.Values) { v.Set("code", "short") }},
		{name: "missing verifier", mutate: func(v url.Values) { v.Del("code_verifier") }},
		{name: "bad verifier", mutate: func(v url.Values) { v.Set("code_verifier", "short") }},
		{name: "bad redirect", mutate: func(v url.Values) { v.Set("redirect_uri", "http://localhost:1234/callback") }},
	}
	for _, test := range codeTests {
		t.Run(test.name, func(t *testing.T) {
			values := validCodeTokenValues()
			test.mutate(values)
			recorder := performForm(service, "/oauth/token", values)
			if recorder.Code != http.StatusBadRequest || decodeErrorResponse(t, recorder)["error"] != "invalid_request" {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
	deviceTests := []url.Values{
		{"grant_type": []string{deviceCodeGrant}},
		{"grant_type": []string{deviceCodeGrant}, "client_id": []string{ClientID}, "device_code": []string{"short"}},
		{"grant_type": []string{deviceCodeGrant}, "client_id": []string{ClientID}, "device_code": []string{strings.Repeat("A", 43)}, "extra": []string{"x"}},
	}
	for _, values := range deviceTests {
		recorder := performForm(service, "/oauth/token", values)
		if recorder.Code != http.StatusBadRequest || decodeErrorResponse(t, recorder)["error"] != "invalid_request" {
			t.Fatalf("device validation status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
}

func TestTokenUnknownClientConsistentWithoutMongo(t *testing.T) {
	service, _, _ := newUnitService()
	codeValues := validCodeTokenValues()
	codeValues.Set("client_id", "other")
	deviceValues := url.Values{
		"grant_type": []string{deviceCodeGrant}, "client_id": []string{"other"},
		"device_code": []string{strings.Repeat("A", 43)},
	}
	for _, test := range []struct {
		name   string
		values url.Values
	}{
		{name: "authorization code", values: codeValues},
		{name: "device code", values: deviceValues},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := performForm(service, "/oauth/token", test.values)
			if recorder.Code != http.StatusBadRequest || decodeErrorResponse(t, recorder)["error"] != "invalid_client" {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}
func TestDeviceAuthorizationRequestValidationWithoutMongo(t *testing.T) {
	service, _, _ := newUnitService()
	tests := []struct {
		values url.Values
		want   string
	}{
		{values: url.Values{}, want: "invalid_request"},
		{values: url.Values{"client_id": []string{ClientID}}, want: "invalid_request"},
		{values: url.Values{"client_id": []string{"other"}, "scope": []string{Scope}}, want: "invalid_client"},
		{values: url.Values{"client_id": []string{ClientID}, "scope": []string{"other"}}, want: "invalid_scope"},
		{values: url.Values{"client_id": []string{ClientID, ClientID}, "scope": []string{Scope}}, want: "invalid_request"},
		{values: url.Values{"client_id": []string{ClientID}, "scope": []string{Scope}, "extra": []string{"x"}}, want: "invalid_request"},
	}
	for _, test := range tests {
		recorder := performForm(service, "/oauth/device_authorization", test.values)
		if recorder.Code != http.StatusBadRequest || decodeErrorResponse(t, recorder)["error"] != test.want {
			t.Fatalf("status=%d body=%s values=%v want=%s", recorder.Code, recorder.Body.String(), test.values, test.want)
		}
	}
}

func TestAuthorizeDeniedStatusWithoutMongo(t *testing.T) {
	service, _, _ := newUnitService()
	r := httptest.NewRequest(http.MethodGet, "/oauth/authorize", nil)
	request := authorizationRequest{Status: statusDenied, ExpiresAt: service.now().Add(time.Minute)}
	if got := service.authorizationRequestStatus(r, request); got != "denied" {
		t.Fatalf("denied request status=%q", got)
	}
	request.ExpiresAt = service.now()
	if got := service.authorizationRequestStatus(r, request); got != "expired" {
		t.Fatalf("expired denied request status=%q", got)
	}
	request = authorizationRequest{Status: statusPending, ExpiresAt: service.now().Add(time.Minute)}
	if got := service.authorizationRequestStatus(r, request); got != "login_required" {
		t.Fatalf("logged-out request status=%q", got)
	}
	r.AddCookie(&http.Cookie{Name: "jwt", Value: "session-token"})
	if got := service.authorizationRequestStatus(r, request); got != "approval_required" {
		t.Fatalf("logged-in request status=%q", got)
	}
	request.Status = statusApproved
	if got := service.authorizationRequestStatus(r, request); got != "completed" {
		t.Fatalf("approved request status=%q", got)
	}
}

func assertAuthorizeErrorRedirect(t *testing.T, recorder *httptest.ResponseRecorder, values url.Values, errorCode string) {
	t.Helper()
	if recorder.Code != http.StatusFound {
		t.Fatalf("authorize error status=%d want %d; body=%s", recorder.Code, http.StatusFound, recorder.Body.String())
	}
	callback, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse authorize error Location: %v", err)
	}
	expected, err := url.Parse(values.Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	if callback.Scheme != expected.Scheme || callback.Host != expected.Host || callback.Path != expected.Path {
		t.Fatalf("authorize error callback=%q want origin %q", callback.String(), expected.String())
	}
	query := callback.Query()
	if query.Get("error") != errorCode || query.Get("state") != values.Get("state") || len(query) != 2 {
		t.Fatalf("authorize error query=%v want error=%q state=%q", query, errorCode, values.Get("state"))
	}
}

func TestAuthorizeErrorsRedirectToValidatedLoopback(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(url.Values)
		errorCode string
	}{
		{name: "scope", mutate: func(v url.Values) { v.Set("scope", "other") }, errorCode: "invalid_scope"},
		{name: "response type", mutate: func(v url.Values) { v.Set("response_type", "token") }, errorCode: "unsupported_response_type"},
		{name: "missing response type", mutate: func(v url.Values) { v.Del("response_type") }, errorCode: "invalid_request"},
		{name: "unknown parameter", mutate: func(v url.Values) { v.Set("extra", "x") }, errorCode: "invalid_request"},
		{name: "invalid PKCE", mutate: func(v url.Values) { v.Set("code_challenge", "short") }, errorCode: "invalid_request"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, _ := newUnitService()
			values := validAuthorizeValues()
			values.Set("state", "original state/+&=")
			test.mutate(values)
			recorder := httptest.NewRecorder()
			service.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil))
			assertAuthorizeErrorRedirect(t, recorder, values, test.errorCode)
		})
	}
}

func TestAuthorizeServerErrorsRedirectToValidatedLoopback(t *testing.T) {
	t.Run("random source", func(t *testing.T) {
		service, _, _ := newUnitService()
		service.random = iotest.ErrReader(errors.New("random source failed"))
		values := validAuthorizeValues()
		recorder := httptest.NewRecorder()
		service.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil))
		assertAuthorizeErrorRedirect(t, recorder, values, "server_error")
	})
	t.Run("Mongo persistence", func(t *testing.T) {
		service, _, _ := newUnitService()
		client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1").SetServerSelectionTimeout(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
		service.store = NewStore(client, "oauth_test")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		values := validAuthorizeValues()
		recorder := httptest.NewRecorder()
		service.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil).WithContext(ctx))
		assertAuthorizeErrorRedirect(t, recorder, values, "server_error")
	})
}

func TestAuthorizeDoesNotRedirectUnvalidatedClientRedirectOrState(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(url.Values)
	}{
		{name: "unknown client", mutate: func(v url.Values) { v.Set("client_id", "other"); v.Set("scope", "other") }},
		{name: "missing client", mutate: func(v url.Values) { v.Del("client_id") }},
		{name: "duplicate client", mutate: func(v url.Values) { v["client_id"] = []string{ClientID, ClientID} }},
		{name: "non-loopback redirect", mutate: func(v url.Values) {
			v.Set("redirect_uri", "http://192.0.2.1:49152/callback")
			v.Set("response_type", "token")
		}},
		{name: "redirect with query", mutate: func(v url.Values) {
			v.Set("redirect_uri", "http://127.0.0.1:49152/callback?target=https://attacker.test")
		}},
		{name: "duplicate redirect", mutate: func(v url.Values) {
			v["redirect_uri"] = []string{"http://127.0.0.1:49152/callback", "http://192.0.2.1:49152/callback"}
		}},
		{name: "missing redirect", mutate: func(v url.Values) { v.Del("redirect_uri") }},
		{name: "invalid state", mutate: func(v url.Values) { v.Set("state", "bad\nstate") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, _ := newUnitService()
			values := validAuthorizeValues()
			test.mutate(values)
			recorder := httptest.NewRecorder()
			service.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+values.Encode(), nil))
			if recorder.Code != http.StatusBadRequest || recorder.Header().Get("Location") != "" || decodeErrorResponse(t, recorder)["error"] != "invalid_request" {
				t.Fatalf("unvalidated authorize failure status=%d Location=%q body=%s", recorder.Code, recorder.Header().Get("Location"), recorder.Body.String())
			}
		})
	}
}

func TestDecisionValidationWithoutMongo(t *testing.T) {
	service, _, _ := newUnitService()
	validID := strings.Repeat("A", 22)
	tests := []struct {
		name        string
		body        string
		origin      string
		referer     string
		contentType string
		cookie      bool
		wantStatus  int
	}{
		{name: "cross origin", body: `{"request_id":"` + validID + `","decision":"approve"}`, origin: "https://other.test", contentType: "application/json", wantStatus: http.StatusForbidden},
		{name: "missing origin", body: `{"request_id":"` + validID + `","decision":"approve"}`, contentType: "application/json", wantStatus: http.StatusForbidden},
		{name: "default HTTPS Origin port", body: `{"request_id":"` + validID + `","decision":"approve"}`, origin: "https://example.test:443", contentType: "application/json", wantStatus: http.StatusUnauthorized},
		{name: "default HTTPS Referer port", body: `{"request_id":"` + validID + `","decision":"approve"}`, referer: "https://example.test:443/login/authorize", contentType: "application/json", wantStatus: http.StatusUnauthorized},
		{name: "content type", body: `{"request_id":"` + validID + `","decision":"approve"}`, origin: "https://example.test", contentType: "text/plain", wantStatus: http.StatusBadRequest},
		{name: "unknown JSON field", body: `{"request_id":"` + validID + `","decision":"approve","extra":true}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "multiple JSON values", body: `{"request_id":"` + validID + `","decision":"approve"} {}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "bad request id", body: `{"request_id":"bad","decision":"approve"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "bad decision", body: `{"request_id":"` + validID + `","decision":"maybe"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "missing session", body: `{"request_id":"` + validID + `","decision":"approve"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusUnauthorized},
		{name: "oversized body", body: `{"request_id":"` + validID + `","decision":"approve","padding":"` + strings.Repeat("x", maxBodyBytes) + `"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/oauth/authorize/decision", strings.NewReader(test.body))
			if test.origin != "" {
				r.Header.Set("Origin", test.origin)
			}
			if test.referer != "" {
				r.Header.Set("Referer", test.referer)
			}
			r.Header.Set("Content-Type", test.contentType)
			if test.cookie {
				r.AddCookie(&http.Cookie{Name: "jwt", Value: "session"})
			}
			w := httptest.NewRecorder()
			service.ServeHTTP(w, r)
			if w.Code != test.wantStatus {
				t.Fatalf("status=%d, want %d; body=%s", w.Code, test.wantStatus, w.Body.String())
			}
		})
	}
}

func TestDeviceDecisionAndStatusValidationWithoutMongo(t *testing.T) {
	service, _, _ := newUnitService()
	tests := []struct {
		name        string
		body        string
		origin      string
		contentType string
		wantStatus  int
	}{
		{name: "cross origin", body: `{"user_code":"ABCDE-FGHJK","decision":"approve"}`, origin: "https://other.test", contentType: "application/json", wantStatus: http.StatusForbidden},
		{name: "content type", body: `{"user_code":"ABCDE-FGHJK","decision":"approve"}`, origin: "https://example.test", contentType: "text/plain", wantStatus: http.StatusBadRequest},
		{name: "unknown JSON field", body: `{"user_code":"ABCDE-FGHJK","decision":"approve","extra":true}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "bad user code", body: `{"user_code":"bad","decision":"approve"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "bad decision", body: `{"user_code":"ABCDE-FGHJK","decision":"maybe"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusBadRequest},
		{name: "missing session", body: `{"user_code":"ABCDE-FGHJK","decision":"approve"}`, origin: "https://example.test", contentType: "application/json", wantStatus: http.StatusUnauthorized},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/oauth/device/decision", strings.NewReader(test.body))
			r.Header.Set("Origin", test.origin)
			r.Header.Set("Content-Type", test.contentType)
			w := httptest.NewRecorder()
			service.ServeHTTP(w, r)
			if w.Code != test.wantStatus {
				t.Fatalf("status=%d want %d; body=%s", w.Code, test.wantStatus, w.Body.String())
			}
		})
	}
	for _, target := range []string{"/oauth/device", "/oauth/device?user_code=bad", "/oauth/device?user_code=ABCDE-FGHJK&extra=x", "/oauth/authorize?request_id=bad"} {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		service.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("GET %s status=%d want 400", target, w.Code)
		}
	}
}
func TestRoutingMethodAndURLLimit(t *testing.T) {
	service, _, _ := newUnitService()
	for _, test := range []struct {
		method string
		path   string
		status int
	}{
		{method: http.MethodGet, path: "/oauth/unknown", status: http.StatusNotFound},
		{method: http.MethodPost, path: "/oauth/authorize", status: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/oauth/token", status: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/oauth/device?user_code=" + strings.Repeat("A", maxURLBytes), status: http.StatusRequestURITooLong},
	} {
		r := httptest.NewRequest(test.method, test.path, nil)
		w := httptest.NewRecorder()
		service.ServeHTTP(w, r)
		if w.Code != test.status {
			t.Errorf("%s %s: status=%d want %d", test.method, test.path, w.Code, test.status)
		}
	}
}

func TestDurationSeconds(t *testing.T) {
	for _, test := range []struct {
		duration time.Duration
		want     int64
	}{{0, 1}, {time.Millisecond, 1}, {time.Second, 1}, {1500 * time.Millisecond, 2}, {5 * time.Second, 5}} {
		if got := durationSeconds(test.duration); got != test.want {
			t.Errorf("durationSeconds(%v)=%d want %d", test.duration, got, test.want)
		}
	}
}
