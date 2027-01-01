package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/sso"
)

type hubTestBlacklist map[string]bool

func (blacklist hubTestBlacklist) CheckBlackList(_ context.Context, subject string) (bool, error) {
	return blacklist[subject], nil
}

func hubTestToken(t *testing.T, secret []byte, subject string) string {
	t.Helper()
	now := time.Now()
	claims, err := pkgauth.NewMapClaims(&pkgauth.CustomClaimType{
		RegisteredClaims: jwt.RegisteredClaims{
			ID: uuid.NewString(), Subject: subject, Audience: jwt.ClaimStrings{pkgauth.AudSession},
			NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		},
		Username: "test-user",
	})
	if err != nil {
		t.Fatal(err)
	}
	token, err := pkgauth.NewStaticKeyJWTIssuer(pkgauth.NewStaticSecretProvider(secret), "cloudping-test").IssueToken(context.Background(), claims)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func hubTestCommand() *HubCmd {
	return &HubCmd{
		JWTIssuerId:            "cloudping-test",
		RedirectIfNoAuth:       "/login",
		VisitorSessionValidity: time.Hour, VisitorSessionTicketGenIntv: time.Millisecond,
		LoginSessionValidity: time.Hour, NonceValidity: 5 * time.Minute,
		PublicSlidingWindowRateLimitWindowLength: time.Minute, PublicSlidingWindowRateLimitNumRequests: 1000,
	}
}

func newHubTestHandler(t *testing.T, command *HubCmd, blacklist pkgauth.BlackListProvider, oauthServices ...http.Handler) (http.Handler, []byte) {
	t.Helper()
	secret := []byte("hub-test-secret")
	if blacklist == nil {
		blacklist = pkgauth.NewNullBlackListProvider()
	}
	validator := pkgauth.NewStaticKeyJWTValidator(pkgauth.NewStaticSecretProvider(secret), blacklist, command.RejectVisitor)
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-Handler", "api")
		_, _ = fmt.Fprintf(w, "api:%s", r.URL.Path)
	})
	web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-Handler", "web")
		_, _ = fmt.Fprintf(w, "web:%s", r.URL.Path)
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	icon := "data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciLz4="
	providers := []sso.Provider{
		{ID: "visitor", Type: sso.ProviderTypeVisitor, DisplayName: "Visitor", Enabled: true, IconDataURL: icon, Config: map[string]any{}},
		{ID: "github", Type: sso.ProviderTypeGitHub, DisplayName: "GitHub", Enabled: true, IconDataURL: icon, Config: map[string]any{
			"client_id": "test-client", "client_secret": "test-secret", "redirect_url": "https://hub.example/api/login/as/github/auth",
		}},
		{ID: "google", Type: sso.ProviderTypeGoogle, DisplayName: "Google", Enabled: true, IconDataURL: icon, Config: map[string]any{
			"client_id": "test-client", "client_secret": "test-secret", "redirect_url": "https://hub.example/api/login/as/google/auth",
		}},
	}
	handler, _, err := command.assembleHubPublicHandler(ctx, api, web, validator, pkgauth.NewStaticSecretProvider(secret), providers, oauthServices...)
	if err != nil {
		t.Fatal(err)
	}
	return handler, secret
}

func doHubTestRequest(t *testing.T, client *http.Client, serverURL, method, path, token string) (*http.Response, string) {
	t.Helper()
	request, err := http.NewRequest(method, serverURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func TestHubPublicRoutingAndLoginAuthentication(t *testing.T) {
	command := hubTestCommand()
	command.WhiteListPaths = []string{"/public", "/api"}
	handler, secret := newHubTestHandler(t, command, nil)
	server := httptest.NewServer(handler)
	defer server.Close()
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	token := hubTestToken(t, secret, "named:owner")

	response, body := doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/v1/tasks/task-1", token)
	if response.StatusCode != http.StatusOK || body != "api:/v1/tasks/task-1" {
		t.Fatalf("Task API response = %d %q", response.StatusCode, body)
	}
	response, body = doHubTestRequest(t, client, server.URL, http.MethodGet, "/api", token)
	if response.StatusCode != http.StatusOK || body != "api:/" {
		t.Fatalf("exact /api did not enter API: %d %q", response.StatusCode, body)
	}

	for _, path := range []string{"/login", "/login/authorize", "/login/device", "/_next/static/app.js", "/public/reports"} {
		response, body = doHubTestRequest(t, client, server.URL, http.MethodGet, path, "")
		if response.StatusCode != http.StatusOK || !strings.HasPrefix(body, "web:") {
			t.Errorf("public Web path %s = %d %q", path, response.StatusCode, body)
		}
	}
	response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, "/", "")
	if response.StatusCode != http.StatusTemporaryRedirect || response.Header.Get("Location") != "/login" {
		t.Fatalf("unauthenticated Web redirect = %d %q", response.StatusCode, response.Header.Get("Location"))
	}
	response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/version", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Web whitelist bypassed API authentication: %d", response.StatusCode)
	}

	for _, path := range []string{"/v1/tasks/task-1", "/mcp", "/ws", "/version", "/login/as/visitor", "/apiv1", "/apiary"} {
		response, body = doHubTestRequest(t, client, server.URL, http.MethodGet, path, token)
		if response.StatusCode != http.StatusOK || body != "web:"+path || response.Header.Get("Set-Cookie") != "" {
			t.Errorf("legacy/non-API path %s reached dynamic API: %d %q cookies=%q", path, response.StatusCode, body, response.Header.Get("Set-Cookie"))
		}
	}

	response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/login/profile", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous profile status = %d", response.StatusCode)
	}
	response, body = doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/login/profile", token)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "test-user") {
		t.Fatalf("authenticated profile = %d %q", response.StatusCode, body)
	}
	response, _ = doHubTestRequest(t, client, server.URL, http.MethodPost, "/api/login/wt-ticket", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous Task signaling ticket status = %d", response.StatusCode)
	}
	response, body = doHubTestRequest(t, client, server.URL, http.MethodPost, "/api/login/wt-ticket", token)
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Task signaling ticket = %d cache=%q", response.StatusCode, response.Header.Get("Cache-Control"))
	}
	var ticket struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &ticket); err != nil || ticket.Token == "" {
		t.Fatalf("invalid Task signaling ticket response: %q, %v", body, err)
	}
	validator := pkgauth.NewStaticKeyJWTValidator(pkgauth.NewStaticSecretProvider(secret), pkgauth.NewNullBlackListProvider(), false)
	claims, _, err := validator.ParseToken(context.Background(), ticket.Token)
	if err != nil || claims == nil || claims.Subject != "named:owner" {
		t.Fatalf("Task signaling ticket subject = %q, err=%v", claims.Subject, err)
	}
	response, body = doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/login/providers", "")
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("public providers = %d cache=%q", response.StatusCode, response.Header.Get("Cache-Control"))
	}
	for _, expected := range []string{"github", "google", "visitor", "start_url", "icon_data_url", "sort_order"} {
		if !strings.Contains(body, expected) {
			t.Errorf("public providers response missing %q: %s", expected, body)
		}
	}
	if strings.Contains(body, "test-secret") || strings.Contains(body, "client_secret") || strings.Contains(body, "config") {
		t.Fatalf("public providers leaked private config: %s", body)
	}
	response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/login/as/visitor", "")
	if response.StatusCode != http.StatusTemporaryRedirect || response.Header.Get("Location") != "/" || len(response.Cookies()) == 0 {
		t.Fatalf("visitor login = %d location=%q cookies=%v", response.StatusCode, response.Header.Get("Location"), response.Cookies())
	}
	for _, path := range []string{"/api/login/as/github/start", "/api/login/as/google/start"} {
		response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, path, "")
		if response.StatusCode != http.StatusTemporaryRedirect {
			t.Errorf("SSO start %s = %d, want 307", path, response.StatusCode)
		}
	}
	response, _ = doHubTestRequest(t, client, server.URL, http.MethodPost, "/api/login/exit", "")
	if response.StatusCode != http.StatusFound || len(response.Cookies()) == 0 {
		t.Fatalf("logout = %d cookies=%v", response.StatusCode, response.Cookies())
	}
}

func TestHubOAuthRoutesBypassTaskAuthentication(t *testing.T) {
	command := hubTestCommand()
	oauth := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, "{\"path\":%q}", r.URL.Path)
	})
	handler, _ := newHubTestHandler(t, command, nil, oauth)
	server := httptest.NewServer(handler)
	defer server.Close()
	response, body := doHubTestRequest(t, server.Client(), server.URL, http.MethodPost, "/api/oauth/token", "")
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "/oauth/token") {
		t.Fatalf("OAuth route response = %d %q", response.StatusCode, body)
	}
}

func TestHubWebAndAPIShareVisitorAndBlacklistPolicy(t *testing.T) {
	command := hubTestCommand()
	command.RejectVisitor = true
	handler, secret := newHubTestHandler(t, command, hubTestBlacklist{"blocked:owner": true})
	server := httptest.NewServer(handler)
	defer server.Close()
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}

	for _, test := range []struct {
		name    string
		subject string
	}{
		{name: "visitor", subject: "visitor:test"},
		{name: "blacklisted", subject: "blocked:owner"},
	} {
		t.Run(test.name, func(t *testing.T) {
			token := hubTestToken(t, secret, test.subject)
			response, _ := doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/version", token)
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("API status = %d", response.StatusCode)
			}
			response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, "/", token)
			if response.StatusCode != http.StatusTemporaryRedirect || response.Header.Get("Location") != "/login" {
				t.Fatalf("Web status = %d location=%q", response.StatusCode, response.Header.Get("Location"))
			}
		})
	}
	token := hubTestToken(t, secret, "named:owner")
	response, _ := doHubTestRequest(t, client, server.URL, http.MethodGet, "/api/version", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("named API token was rejected: %d", response.StatusCode)
	}
	response, _ = doHubTestRequest(t, client, server.URL, http.MethodGet, "/", token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("named Web token was rejected: %d", response.StatusCode)
	}
}
