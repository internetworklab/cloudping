package ssoweb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"
	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/sso"
)

const (
	entraE2EClientID          = "entra-e2e-client"
	entraE2EClientSecret      = "entra-e2e-throwaway-secret"
	entraE2EAuthorizationCode = "entra-e2e-authorization-code"
	entraE2EObjectID          = "entra-e2e-object-id"
	entraE2EEmail             = "user@example.test"
	entraE2EPreferredName     = "preferred@example.test"
	entraE2ETargetBody        = "entra e2e target"
)

type entraE2EAuthority struct {
	*httptest.Server
	t           *testing.T
	redirectURI string

	mu             sync.Mutex
	codeIssued     bool
	codeConsumed   bool
	discoveryCalls int
	authorizeCalls int
	tokenCalls     int
}

func newEntraE2EAuthority(t *testing.T) *entraE2EAuthority {
	t.Helper()
	idp := &entraE2EAuthority{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("/tenant/v2.0/.well-known/openid-configuration", idp.serveDiscovery)
	mux.HandleFunc("/authorize", idp.serveAuthorize)
	mux.HandleFunc("/token", idp.serveToken)
	idp.Server = httptest.NewTLSServer(mux)
	t.Cleanup(idp.Close)
	return idp
}

func (idp *entraE2EAuthority) serveDiscovery(w http.ResponseWriter, r *http.Request) {
	idp.mu.Lock()
	idp.discoveryCalls++
	idp.mu.Unlock()
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"issuer":                 idp.URL + "/tenant/v2.0",
		"authorization_endpoint": idp.URL + "/authorize",
		"token_endpoint":         idp.URL + "/token",
	})
}

func (idp *entraE2EAuthority) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	idp.mu.Lock()
	idp.authorizeCalls++
	idp.mu.Unlock()
	query := r.URL.Query()
	if r.Method != http.MethodGet || query.Get("client_id") != entraE2EClientID ||
		query.Get("redirect_uri") != idp.redirectURI || query.Get("response_type") != "code" ||
		query.Get("response_mode") != "query" || query.Get("state") == "" {
		idp.t.Errorf("authorize request did not contain the expected OAuth parameters")
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	idp.mu.Lock()
	idp.codeIssued = true
	idp.codeConsumed = false
	idp.mu.Unlock()
	callback, err := url.Parse(idp.redirectURI)
	if err != nil {
		idp.t.Errorf("parse test redirect URI: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	values := callback.Query()
	values.Set("code", entraE2EAuthorizationCode)
	values.Set("state", query.Get("state"))
	callback.RawQuery = values.Encode()
	http.Redirect(w, r, callback.String(), http.StatusFound)
}

func (idp *entraE2EAuthority) serveToken(w http.ResponseWriter, r *http.Request) {
	idp.mu.Lock()
	idp.tokenCalls++
	idp.mu.Unlock()
	if r.Method != http.MethodPost {
		idp.writeTokenError(w, http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		idp.t.Errorf("parse token form: %v", err)
		idp.writeTokenError(w, http.StatusBadRequest)
		return
	}
	form := r.PostForm
	if form.Get("grant_type") != "authorization_code" || form.Get("client_id") != entraE2EClientID ||
		form.Get("client_secret") != entraE2EClientSecret || form.Get("redirect_uri") != idp.redirectURI {
		idp.t.Errorf("token request did not contain the expected client, secret, grant, and redirect parameters")
		idp.writeTokenError(w, http.StatusBadRequest)
		return
	}
	idp.mu.Lock()
	codeValid := form.Get("code") == entraE2EAuthorizationCode && idp.codeIssued && !idp.codeConsumed
	if codeValid {
		idp.codeConsumed = true
	}
	idp.mu.Unlock()
	if !codeValid {
		idp.writeTokenError(w, http.StatusBadRequest)
		return
	}

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, err := json.Marshal(map[string]any{
		"oid":                entraE2EObjectID,
		"sub":                entraE2EObjectID,
		"preferred_username": entraE2EPreferredName,
		"email":              entraE2EEmail,
		"tid":                "entra-e2e-tenant-id",
		"organization":       "Entra E2E Org",
		"iss":                idp.URL + "/tenant/v2.0",
		"aud":                entraE2EClientID,
		"iat":                time.Now().Unix(),
		"exp":                time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		idp.t.Errorf("marshal test ID token: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	idToken := header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".test-signature"
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "entra-e2e-access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"scope":        "openid profile email",
		"id_token":     idToken,
	})
}

func (idp *entraE2EAuthority) writeTokenError(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             "invalid_grant",
		"error_description": "authorization code or client validation failed",
	})
}

func (idp *entraE2EAuthority) counts() (discovery, authorize, token int) {
	idp.mu.Lock()
	defer idp.mu.Unlock()
	return idp.discoveryCalls, idp.authorizeCalls, idp.tokenCalls
}

type entraE2ELocalTransport struct {
	base  http.RoundTripper
	hosts map[string]struct{}
}

func (transport entraE2ELocalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil || r.URL.Scheme != "https" {
		return nil, fmt.Errorf("blocked non-HTTPS test request")
	}
	if _, ok := transport.hosts[r.URL.Host]; !ok {
		return nil, fmt.Errorf("blocked request outside the local Entra test servers")
	}
	return transport.base.RoundTrip(r)
}

func newEntraE2EBrowser(t *testing.T, hub *httptest.Server, idp *entraE2EAuthority) (*http.Client, *cookiejar.Jar) {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(hub.Certificate())
	roots.AddCert(idp.Certificate())
	base := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(base.CloseIdleConnections)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("create cookie jar: %v", err)
	}
	client := &http.Client{
		Jar: jar,
		Transport: entraE2ELocalTransport{base: base, hosts: map[string]struct{}{
			mustEntraE2EURL(t, hub.URL).Host: {},
			mustEntraE2EURL(t, idp.URL).Host: {},
		}},
	}
	return client, jar
}

func mustEntraE2EURL(t *testing.T, rawURL string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse local test URL: %v", err)
	}
	return parsed
}

func entraE2EFindCookie(t *testing.T, jar *cookiejar.Jar, rawURL, name string) *http.Cookie {
	t.Helper()
	for _, cookie := range jar.Cookies(mustEntraE2EURL(t, rawURL)) {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func closeEntraE2EResponse(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close response body: %v", err)
	}
	return string(body)
}

func TestRegistryEntraIDEndToEnd(t *testing.T) {
	idp := newEntraE2EAuthority(t)
	var registry *Registry
	mux := http.NewServeMux()
	mux.Handle("/api/login/as/", http.StripPrefix("/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registry.ServeHTTP(w, r)
	})))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(entraE2ETargetBody))
	})
	hub := httptest.NewTLSServer(mux)
	t.Cleanup(hub.Close)
	idp.redirectURI = hub.URL + "/api/login/as/entra/auth"

	keys := pkgauth.NewStaticSecretProvider([]byte("entra-e2e-throwaway-signing-key"))
	validator := pkgauth.NewStaticKeyJWTValidator(keys, pkgauth.NewNullBlackListProvider(), false)
	factoryCalls := 0
	registry = NewRegistry(Config{
		SessionLifespan: time.Hour,
		TokenIssuer:     pkgauth.NewStaticKeyJWTIssuer(keys, "entra-e2e-issuer"),
		NonceIssuer: &pkgauth.StaticKeyNonceIssuer{
			NonceLifespan:  5 * time.Minute,
			SecretProvider: keys,
		},
		EntraClientFactory: func(authority, clientID, clientSecret string) (confidential.Client, error) {
			factoryCalls++
			if authority != idp.URL+"/tenant" || clientID != entraE2EClientID || clientSecret != entraE2EClientSecret {
				return confidential.Client{}, fmt.Errorf("unexpected Entra client factory arguments")
			}
			credential, err := confidential.NewCredFromSecret(clientSecret)
			if err != nil {
				return confidential.Client{}, err
			}
			return confidential.New(authority, clientID, credential,
				confidential.WithInstanceDiscovery(false), confidential.WithHTTPClient(idp.Client()))
		},
	})
	if err := registry.Apply([]sso.Provider{{
		ID: "entra", Type: sso.ProviderTypeEntraID, DisplayName: "Entra test", Enabled: true,
		Config: sso.ProviderConfig{
			"tenant_id":     "tenant",
			"client_id":     entraE2EClientID,
			"client_secret": entraE2EClientSecret,
			"redirect_url":  idp.redirectURI,
			"authority_url": idp.URL + "/tenant",
		},
	}}); err != nil {
		t.Fatalf("apply Entra provider: %v", err)
	}
	if factoryCalls != 1 {
		t.Fatalf("Entra client factory calls = %d, want 1", factoryCalls)
	}

	browser, jar := newEntraE2EBrowser(t, hub, idp)
	response, err := browser.Get(hub.URL + "/api/login/as/entra/start")
	if err != nil {
		t.Fatalf("run Entra login flow: %v", err)
	}
	body := closeEntraE2EResponse(t, response)
	if response.StatusCode != http.StatusOK || response.Request.URL.String() != hub.URL+"/" || body != entraE2ETargetBody {
		t.Fatalf("login destination status = %d, path = %q, body = %q", response.StatusCode, response.Request.URL.Path, body)
	}
	sessionCookie := entraE2EFindCookie(t, jar, hub.URL, pkghandler.DefaultJWTCookieKey)
	if sessionCookie == nil {
		t.Fatal("session JWT cookie was not stored")
	}
	claims := &pkgauth.CustomClaimType{}
	token, err := jwt.ParseWithClaims(sessionCookie.Value, claims, keys.GetSecret,
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !token.Valid {
		t.Fatalf("parse session JWT: %v", err)
	}
	if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
		t.Errorf("session signing algorithm = %q, want HS256", token.Method.Alg())
	}
	if claims.Subject != "entraid-entra:"+entraE2EObjectID {
		t.Errorf("session subject = %q, want Entra object subject", claims.Subject)
	}
	if claims.Username != entraE2EEmail {
		t.Errorf("session username = %q, want mock email", claims.Username)
	}
	if claims.IdpID != "entra" || claims.ExternalSubject != entraE2EObjectID || claims.Email != entraE2EEmail || claims.Organization != "Entra E2E Org" || claims.OrganizationID != "entra-e2e-tenant-id" {
		t.Errorf("Entra normalized identity claims = %+v", claims)
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != pkgauth.AudSession {
		t.Errorf("session audience = %v, want session", claims.Audience)
	}
	if valid, reason, err := validator.ValidateToken(context.Background(), sessionCookie.Value); err != nil || !valid {
		t.Errorf("real JWT validator rejected session: valid=%v reason=%q err=%v", valid, reason, err)
	}
	if cookie := entraE2EFindCookie(t, jar, hub.URL, pkghandler.DefaultNonceCookieKey); cookie != nil {
		t.Error("nonce cookie remained after a successful callback")
	}
	if discovery, authorize, tokenCalls := idp.counts(); discovery != 1 || authorize != 1 || tokenCalls != 1 {
		t.Errorf("successful flow calls = discovery:%d authorize:%d token:%d", discovery, authorize, tokenCalls)
	}

	t.Run("state mismatch", func(t *testing.T) {
		client, negativeJar := newEntraE2EBrowser(t, hub, idp)
		client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
		startResponse, err := client.Get(hub.URL + "/api/login/as/entra/start")
		if err != nil {
			t.Fatalf("start login for state mismatch: %v", err)
		}
		closeEntraE2EResponse(t, startResponse)
		if startResponse.StatusCode != http.StatusTemporaryRedirect {
			t.Fatalf("start status = %d, want 307", startResponse.StatusCode)
		}
		callback := hub.URL + "/api/login/as/entra/auth?" + url.Values{
			"code":  {entraE2EAuthorizationCode},
			"state": {"not-the-issued-state"},
		}.Encode()
		callbackResponse, err := client.Get(callback)
		if err != nil {
			t.Fatalf("request callback with mismatched state: %v", err)
		}
		closeEntraE2EResponse(t, callbackResponse)
		if callbackResponse.StatusCode != http.StatusUnauthorized {
			t.Errorf("mismatched state status = %d, want 401", callbackResponse.StatusCode)
		}
		if _, _, tokenCalls := idp.counts(); tokenCalls != 1 {
			t.Errorf("mismatched state reached token endpoint %d times, want no new call", tokenCalls-1)
		}
		if cookie := entraE2EFindCookie(t, negativeJar, hub.URL, pkghandler.DefaultJWTCookieKey); cookie != nil {
			t.Error("mismatched state issued a session cookie")
		}
	})

	t.Run("invalid authorization code", func(t *testing.T) {
		client, negativeJar := newEntraE2EBrowser(t, hub, idp)
		client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
		startResponse, err := client.Get(hub.URL + "/api/login/as/entra/start")
		if err != nil {
			t.Fatalf("start login for invalid code: %v", err)
		}
		closeEntraE2EResponse(t, startResponse)
		if startResponse.StatusCode != http.StatusTemporaryRedirect {
			t.Fatalf("start status = %d, want 307", startResponse.StatusCode)
		}
		authorizeURL, err := url.Parse(startResponse.Header.Get("Location"))
		if err != nil || authorizeURL.Query().Get("state") == "" {
			t.Fatalf("start redirect did not contain a state: %v", err)
		}
		callback := hub.URL + "/api/login/as/entra/auth?" + url.Values{
			"code":  {"incorrect-authorization-code"},
			"state": {authorizeURL.Query().Get("state")},
		}.Encode()
		callbackResponse, err := client.Get(callback)
		if err != nil {
			t.Fatalf("request callback with invalid code: %v", err)
		}
		closeEntraE2EResponse(t, callbackResponse)
		if callbackResponse.StatusCode != http.StatusUnauthorized {
			t.Errorf("invalid code status = %d, want 401", callbackResponse.StatusCode)
		}
		if _, _, tokenCalls := idp.counts(); tokenCalls != 2 {
			t.Errorf("token endpoint calls = %d, want success plus invalid code", tokenCalls)
		}
		if cookie := entraE2EFindCookie(t, negativeJar, hub.URL, pkghandler.DefaultJWTCookieKey); cookie != nil {
			t.Error("invalid code issued a session cookie")
		}
	})
}
