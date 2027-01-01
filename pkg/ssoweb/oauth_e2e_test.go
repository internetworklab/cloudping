package ssoweb

import (
	"crypto/rand"
	"crypto/rsa"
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

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/sso"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type mockOAuthProvider struct {
	kind       sso.ProviderType
	server     *httptest.Server
	privateKey *rsa.PrivateKey
	mu         sync.Mutex
	code       string
	nonce      string
	revoked    bool
	wrongNonce bool
}

func newMockOAuthProvider(t *testing.T, kind sso.ProviderType) *mockOAuthProvider {
	t.Helper()
	m := &mockOAuthProvider{kind: kind}
	if kind == sso.ProviderTypeGenericOIDC {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		m.privateKey = key
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", m.serveHTTP)
	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockOAuthProvider) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		if m.kind != sso.ProviderTypeGenericOIDC {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": m.server.URL, "authorization_endpoint": m.server.URL + "/authorize",
			"token_endpoint": m.server.URL + "/token", "userinfo_endpoint": m.server.URL + "/userinfo",
			"jwks_uri": m.server.URL + "/jwks",
		})
	case "/jwks":
		if m.kind != sso.ProviderTypeGenericOIDC {
			http.NotFound(w, r)
			return
		}
		n := base64.RawURLEncoding.EncodeToString(m.privateKey.PublicKey.N.Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "mock-key", "use": "sig", "alg": "RS256", "n": n, "e": "AQAB"}}})
	case "/authorize":
		if r.URL.Query().Get("client_id") != "mock-client" || r.URL.Query().Get("redirect_uri") == "" || r.URL.Query().Get("state") == "" {
			http.Error(w, "invalid authorization request", http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		m.code = "mock-code-" + string(m.kind)
		m.nonce = r.URL.Query().Get("nonce")
		m.mu.Unlock()
		redirect, _ := url.Parse(r.URL.Query().Get("redirect_uri"))
		query := redirect.Query()
		query.Set("code", m.code)
		query.Set("state", r.URL.Query().Get("state"))
		redirect.RawQuery = query.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	case "/token":
		m.handleToken(w, r)
	case "/userinfo":
		m.handleUserInfo(w, r)
	case "/revoke":
		m.mu.Lock()
		m.revoked = true
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockOAuthProvider) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	code := m.code
	m.code = ""
	nonce := m.nonce
	wrongNonce := m.wrongNonce
	m.mu.Unlock()
	if code == "" || r.Form.Get("code") != code || r.Form.Get("client_id") != "mock-client" || r.Form.Get("client_secret") != "mock-secret" || r.Form.Get("redirect_uri") == "" {
		http.Error(w, "invalid token request", http.StatusUnauthorized)
		return
	}
	response := map[string]any{"access_token": "mock-access-token", "token_type": "Bearer", "expires_in": 3600}
	switch m.kind {
	case sso.ProviderTypeGitHub:
		response["scope"] = "read:user"
	case sso.ProviderTypeGoogle:
		response["scope"] = "openid profile email"
	case sso.ProviderTypeGenericOIDC:
		response["scope"] = "openid profile email"
		if wrongNonce {
			nonce += "-wrong"
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": m.server.URL, "aud": "mock-client", "sub": "oidc-subject",
			"preferred_username": "oidc-user", "nonce": nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(),
		})
		token.Header["kid"] = "mock-key"
		signed, err := token.SignedString(m.privateKey)
		if err != nil {
			http.Error(w, "sign token", http.StatusInternalServerError)
			return
		}
		response["id_token"] = signed
	default:
		http.Error(w, "unsupported provider", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func (m *mockOAuthProvider) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer mock-access-token" {
		http.Error(w, "missing access token", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch m.kind {
	case sso.ProviderTypeGitHub:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 12345, "login": "github-user"})
	case sso.ProviderTypeGoogle:
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "google-subject", "email": "google-user@example.test"})
	case sso.ProviderTypeGenericOIDC:
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "oidc-subject", "preferred_username": "oidc-user"})
	default:
		http.Error(w, "unsupported provider", http.StatusBadRequest)
	}
}

func mockProvider(id string, kind sso.ProviderType, mock *mockOAuthProvider, hubURL string) sso.Provider {
	provider := sso.Provider{ID: id, Type: kind, DisplayName: id, Enabled: true, IconDataURL: testIcon, Config: map[string]any{
		"client_id": "mock-client", "client_secret": "mock-secret", "redirect_url": hubURL + "/login/as/" + id + "/auth", "allow_insecure_http": true,
	}}
	switch kind {
	case sso.ProviderTypeGitHub, sso.ProviderTypeGoogle:
		provider.Config["authorize_url"] = mock.server.URL + "/authorize"
		provider.Config["token_url"] = mock.server.URL + "/token"
		provider.Config["userinfo_url"] = mock.server.URL + "/userinfo"
		provider.Config["revocation_url"] = mock.server.URL + "/revoke"
	case sso.ProviderTypeGenericOIDC:
		provider.Config["issuer_url"] = mock.server.URL
	}
	return provider
}

func newLoginTestHub(t *testing.T, provider sso.Provider) *httptest.Server {
	t.Helper()
	secret := []byte("login-test-signing-secret")
	issuer := pkgauth.NewStaticKeyJWTIssuer(pkgauth.NewStaticSecretProvider(secret), "login-test")
	validator := pkgauth.NewStaticKeyJWTValidator(pkgauth.NewStaticSecretProvider(secret), pkgauth.NewNullBlackListProvider(), false)
	registry := NewRegistry(Config{SessionLifespan: time.Hour, TokenIssuer: issuer, NonceIssuer: &pkgauth.StaticKeyNonceIssuer{NonceLifespan: 5 * time.Minute, SecretProvider: pkgauth.NewStaticSecretProvider(secret)}})
	mux := http.NewServeMux()
	mux.Handle("/login/as/", registry)
	mux.Handle("/login/providers", http.HandlerFunc(registry.ServeProvidersHTTP))
	mux.Handle("/", pkghandler.WithJWTAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, r.Context().Value(pkgutils.CtxKeySubjectId))
	}), validator, nil))
	hub := httptest.NewTLSServer(mux)
	t.Cleanup(hub.Close)
	provider.Config["redirect_url"] = hub.URL + "/login/as/" + provider.ID + "/auth"
	if err := registry.Apply([]sso.Provider{provider}); err != nil {
		t.Fatal(err)
	}
	return hub
}

func loginClient(hub *httptest.Server) *http.Client {
	client := hub.Client()
	jar, _ := cookiejar.New(nil)
	client.Jar = jar
	return client
}

func readResponseBody(t *testing.T, response *http.Response) string {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestOAuthAndArbitraryOIDCLoginFlows(t *testing.T) {
	tests := []struct {
		name, id, wantSubject string
		kind                  sso.ProviderType
	}{
		{name: "github", id: "github", kind: sso.ProviderTypeGitHub, wantSubject: "github:12345"},
		{name: "google", id: "google", kind: sso.ProviderTypeGoogle, wantSubject: "google:google-subject"},
		{name: "generic one", id: "acme", kind: sso.ProviderTypeGenericOIDC, wantSubject: "oidc-acme:oidc-subject"},
		{name: "generic two", id: "other-realm", kind: sso.ProviderTypeGenericOIDC, wantSubject: "oidc-other-realm:oidc-subject"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mock := newMockOAuthProvider(t, test.kind)
			hub := newLoginTestHub(t, mockProvider(test.id, test.kind, mock, ""))
			response, err := loginClient(hub).Get(hub.URL + "/login/as/" + test.id + "/start")
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK || response.Request.URL.Path != "/" {
				t.Fatalf("login final = %d %s", response.StatusCode, response.Request.URL.String())
			}
			if body := readResponseBody(t, response); body != test.wantSubject {
				t.Fatalf("subject = %q, want %q", body, test.wantSubject)
			}
			mock.mu.Lock()
			revoked := mock.revoked
			mock.mu.Unlock()
			if test.kind != sso.ProviderTypeGenericOIDC && !revoked {
				t.Error("access token was not revoked at the mock provider")
			}
		})
	}
}

func TestLoginRejectsBadStateAndCode(t *testing.T) {
	mock := newMockOAuthProvider(t, sso.ProviderTypeGitHub)
	hub := newLoginTestHub(t, mockProvider("github", sso.ProviderTypeGitHub, mock, ""))
	client := loginClient(hub)
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Get(hub.URL + "/login/as/github/start")
	if err != nil {
		t.Fatal(err)
	}
	location := response.Header.Get("Location")
	response.Body.Close()
	authorize, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	state := authorize.Query().Get("state")
	response, err = client.Get(hub.URL + "/login/as/github/auth?code=mock-code-github&state=" + url.QueryEscape(state+"-wrong"))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad state status = %d", response.StatusCode)
	}
	response.Body.Close()
	response, err = client.Get(hub.URL + "/login/as/github/auth?code=wrong-code&state=" + url.QueryEscape(state))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad code status = %d", response.StatusCode)
	}
	response.Body.Close()
}

func TestGenericOIDCRejectsNonceMismatch(t *testing.T) {
	mock := newMockOAuthProvider(t, sso.ProviderTypeGenericOIDC)
	mock.wrongNonce = true
	hub := newLoginTestHub(t, mockProvider("acme", sso.ProviderTypeGenericOIDC, mock, ""))
	response, err := loginClient(hub).Get(hub.URL + "/login/as/acme/start")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("nonce mismatch status = %d", response.StatusCode)
	}
	response.Body.Close()
}
