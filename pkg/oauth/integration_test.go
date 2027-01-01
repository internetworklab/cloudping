package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/auth"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type oauthTestClock struct {
	mu  sync.RWMutex
	now time.Time
}

func (c *oauthTestClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *oauthTestClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

type oauthMongoTest struct {
	service       *Service
	handler       http.Handler
	store         *Store
	client        *mongo.Client
	database      *mongo.Database
	clock         *oauthTestClock
	sessionCookie *http.Cookie
	secret        []byte
	validator     auth.JWTValidator
}

func newOAuthMongoTest(t *testing.T) *oauthMongoTest {
	t.Helper()
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("CLOUDPING_TEST_MONGODB_URI is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("connect test MongoDB: %v", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		t.Fatalf("ping test MongoDB: %v", err)
	}
	var hello bson.M
	if err := client.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		_ = client.Disconnect(context.Background())
		t.Fatalf("inspect test MongoDB replica set: %v", err)
	}
	if _, ok := hello["setName"]; !ok {
		_ = client.Disconnect(context.Background())
		t.Fatal("OAuth integration tests require a replica set for approval transactions")
	}
	databaseName := fmt.Sprintf("cloudping_oauth_test_%d", time.Now().UnixNano())
	database := client.Database(databaseName)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if err := database.Drop(cleanupCtx); err != nil {
			t.Errorf("drop OAuth test database: %v", err)
		}
		if err := client.Disconnect(cleanupCtx); err != nil {
			t.Errorf("disconnect OAuth test MongoDB: %v", err)
		}
	})
	secret := []byte("oauth-integration-test-signing-key")
	keys := auth.NewStaticSecretProvider(secret)
	issuer := auth.NewStaticKeyJWTIssuer(keys, "session-test-issuer")
	validator := auth.NewStaticKeyJWTValidator(keys, auth.NewNullBlackListProvider(), false)
	service, err := NewService(Config{
		Client: client, Database: databaseName, Origin: "https://example.test", IssuerID: "oauth-test-issuer",
		TokenIssuer: issuer, SessionValidator: validator, SessionCookieName: "jwt",
		TokenTTL: time.Hour, RequestTTL: 10 * time.Minute, CodeTTL: 5 * time.Minute,
		DeviceTTL: 10 * time.Minute, PollInterval: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.EnsureIndexes(ctx); err != nil {
		t.Fatalf("EnsureIndexes: %v", err)
	}
	clock := &oauthTestClock{now: time.Now().UTC().Truncate(time.Millisecond)}
	service.clock = clock.Now
	now := time.Now()
	sessionMap, err := auth.NewMapClaims(&auth.CustomClaimType{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: "session-test-issuer", Subject: "test:subject", Audience: jwt.ClaimStrings{auth.AudSession},
			ID: "original-session-id", IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
			NotBefore: jwt.NewNumericDate(now.Add(-time.Minute)), ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		},
		Username: "integration-user",
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionToken, err := issuer.IssueToken(context.Background(), sessionMap)
	if err != nil {
		t.Fatal(err)
	}
	return &oauthMongoTest{
		service: service, handler: http.StripPrefix("/api", service), store: service.store,
		client: client, database: database, clock: clock, secret: secret, validator: validator,
		sessionCookie: &http.Cookie{Name: "jwt", Value: sessionToken},
	}
}

func (env *oauthMongoTest) request(method, target string, body *strings.Reader, contentType string, session bool) *httptest.ResponseRecorder {
	if body == nil {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, target, body)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.Header.Set("Origin", "https://example.test")
	if session {
		r.AddCookie(env.sessionCookie)
	}
	w := httptest.NewRecorder()
	env.handler.ServeHTTP(w, r)
	return w
}

func decodeResponse[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var response T
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v; status=%d body=%q", err, recorder.Code, recorder.Body.String())
	}
	return response
}

func assertOAuthError(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status=%d want %d; body=%s", recorder.Code, status, recorder.Body.String())
	}
	response := decodeResponse[map[string]string](t, recorder)
	if response["error"] != code {
		t.Fatalf("error=%q want %q; body=%s", response["error"], code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("Pragma") != "no-cache" {
		t.Fatal("OAuth response is cacheable")
	}
}

type testAuthorizationFlow struct {
	RequestID   string
	Verifier    string
	RedirectURI string
	State       string
}

func createAuthorizationRequest(t *testing.T, env *oauthMongoTest) testAuthorizationFlow {
	t.Helper()
	flow := testAuthorizationFlow{
		Verifier: strings.Repeat("a", 43), RedirectURI: "http://127.0.0.1:49152/callback", State: "random-state-123",
	}
	query := url.Values{
		"response_type": []string{"code"}, "client_id": []string{ClientID}, "redirect_uri": []string{flow.RedirectURI},
		"state": []string{flow.State}, "scope": []string{Scope}, "code_challenge": []string{pkceS256(flow.Verifier)},
		"code_challenge_method": []string{"S256"},
	}
	recorder := env.request(http.MethodGet, "/api/oauth/authorize?"+query.Encode(), nil, "", false)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("authorize status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	location, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil || location.IsAbs() || location.Path != "/login/authorize" {
		t.Fatalf("invalid authorize Location %q: %v", recorder.Header().Get("Location"), err)
	}
	flow.RequestID = location.Query().Get("request_id")
	if !validRequestID(flow.RequestID) || len(location.Query()) != 1 {
		t.Fatalf("invalid request ID or Location query: %q", location.String())
	}
	return flow
}

func authorizeDecision(t *testing.T, env *oauthMongoTest, requestID, decision string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"request_id": requestID, "decision": decision})
	if err != nil {
		t.Fatal(err)
	}
	return env.request(http.MethodPost, "/api/oauth/authorize/decision", strings.NewReader(string(body)), "application/json", true)
}

func approveAuthorization(t *testing.T, env *oauthMongoTest, flow testAuthorizationFlow) string {
	t.Helper()
	recorder := authorizeDecision(t, env, flow.RequestID, "approve")
	if recorder.Code != http.StatusOK {
		t.Fatalf("approve status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	response := decodeResponse[map[string]string](t, recorder)
	callback, err := url.Parse(response["redirect_uri"])
	if err != nil || callback.Query().Get("state") != flow.State {
		t.Fatalf("invalid approval callback %q: %v", response["redirect_uri"], err)
	}
	code := callback.Query().Get("code")
	if !validSecretToken(code) {
		t.Fatalf("invalid authorization code shape in callback")
	}
	return code
}

func codeTokenValues(flow testAuthorizationFlow, code string) url.Values {
	return url.Values{
		"grant_type": []string{authorizationCodeGrant}, "client_id": []string{ClientID}, "code": []string{code},
		"redirect_uri": []string{flow.RedirectURI}, "code_verifier": []string{flow.Verifier},
	}
}

func tokenRequest(env *oauthMongoTest, values url.Values) *httptest.ResponseRecorder {
	return env.request(http.MethodPost, "/api/oauth/token", strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", false)
}

func assertNoRawSecretInDocument(t *testing.T, document any, secrets ...string) {
	t.Helper()
	encoded, err := bson.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if secret != "" && bytes.Contains(encoded, []byte(secret)) {
			t.Fatal("MongoDB document contains a raw OAuth secret")
		}
	}
}

func TestMongoOAuthIndexes(t *testing.T) {
	env := newOAuthMongoTest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tests := []struct {
		collection *mongo.Collection
		unique     []string
		ttl        string
	}{
		{env.store.requests, []string{"oauth_request_id_unique"}, "oauth_request_ttl"},
		{env.store.codes, []string{"oauth_code_hash_unique", "oauth_code_request_unique"}, "oauth_code_ttl"},
		{env.store.devices, []string{"oauth_device_code_hash_unique", "oauth_user_code_hash_unique"}, "oauth_device_ttl"},
	}
	for _, test := range tests {
		cursor, err := test.collection.Indexes().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var indexes []bson.M
		if err := cursor.All(ctx, &indexes); err != nil {
			t.Fatal(err)
		}
		byName := make(map[string]bson.M)
		for _, index := range indexes {
			byName[index["name"].(string)] = index
		}
		for _, name := range test.unique {
			index, ok := byName[name]
			if !ok || index["unique"] != true {
				t.Errorf("%s missing unique index %q: %#v", test.collection.Name(), name, indexes)
			}
		}
		index, ok := byName[test.ttl]
		if !ok {
			t.Errorf("%s missing TTL index %q", test.collection.Name(), test.ttl)
		} else if fmt.Sprint(index["expireAfterSeconds"]) != "0" {
			t.Errorf("%s TTL = %#v, want 0", test.ttl, index["expireAfterSeconds"])
		}
	}
}
