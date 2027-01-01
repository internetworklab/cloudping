package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type mockIdP struct {
	kind, baseURL, subject, username, clientID, clientSecret string
	key                                                      *rsa.PrivateKey
	mu                                                       sync.Mutex
	code, nonce                                              string
}

func (m *mockIdP) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		w.WriteHeader(http.StatusOK)
	case "/.well-known/openid-configuration":
		if m.kind != "generic_oidc" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": m.baseURL, "authorization_endpoint": m.baseURL + "/authorize",
			"token_endpoint": m.baseURL + "/token", "userinfo_endpoint": m.baseURL + "/userinfo",
			"jwks_uri": m.baseURL + "/jwks",
		})
	case "/jwks":
		n := base64.RawURLEncoding.EncodeToString(m.key.PublicKey.N.Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "e2e-key", "use": "sig", "alg": "RS256", "n": n, "e": "AQAB"}}})
	case "/authorize":
		m.authorize(w, r)
	case "/token":
		m.token(w, r)
	case "/userinfo":
		m.userinfo(w, r)
	case "/revoke":
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockIdP) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != m.clientID || q.Get("redirect_uri") == "" || q.Get("state") == "" {
		http.Error(w, "invalid authorization request", http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.code = fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	m.nonce = q.Get("nonce")
	code := m.code
	m.mu.Unlock()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "invalid redirect", http.StatusBadRequest)
		return
	}
	query := redirect.Query()
	query.Set("code", code)
	query.Set("state", q.Get("state"))
	redirect.RawQuery = query.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (m *mockIdP) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	code, nonce := m.code, m.nonce
	m.code = ""
	m.mu.Unlock()
	if code == "" || r.Form.Get("code") != code || r.Form.Get("client_id") != m.clientID || r.Form.Get("client_secret") != m.clientSecret || r.Form.Get("redirect_uri") == "" {
		http.Error(w, "invalid token request", http.StatusUnauthorized)
		return
	}
	response := map[string]any{"access_token": "e2e-access-token", "token_type": "Bearer", "expires_in": 3600}
	switch m.kind {
	case "github":
		response["scope"] = "read:user"
	case "google":
		response["scope"] = "openid profile email"
	case "generic_oidc":
		response["scope"] = "openid profile email"
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": m.baseURL, "aud": m.clientID, "sub": m.subject, "preferred_username": m.username,
			"employee_id": m.subject, "email": m.username + "@example.test",
			"organization": "Example Organization", "organization_id": "org-example",
			"nonce": nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(),
		})
		token.Header["kid"] = "e2e-key"
		signed, err := token.SignedString(m.key)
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

func (m *mockIdP) userinfo(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer e2e-access-token" {
		http.Error(w, "missing access token", http.StatusUnauthorized)
		return
	}
	switch m.kind {
	case "github":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 12345, "login": m.username})
	case "google":
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": m.subject, "email": m.username + "@example.test"})
	case "generic_oidc":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub": m.subject, "preferred_username": m.username, "employee_id": m.subject,
			"email": m.username + "@example.test", "organization": "Example Organization", "organization_id": "org-example",
		})
	default:
		http.Error(w, "unsupported provider", http.StatusBadRequest)
	}
}

func main() {
	kind := flag.String("type", "generic_oidc", "github, google, or generic_oidc")
	listen := flag.String("listen", "127.0.0.1:19083", "loopback listen address")
	subject := flag.String("subject", "oidc-subject", "stable mock user subject")
	username := flag.String("username", "oidc-user", "mock display username")
	flag.Parse()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	clientSecret := os.Getenv("MOCK_CLIENT_SECRET")
	if clientSecret == "" {
		clientSecret = "mock-secret"
	}
	mock := &mockIdP{kind: *kind, baseURL: "http://" + *listen, subject: *subject, username: *username, clientID: "mock-client", clientSecret: clientSecret, key: key}
	server := &http.Server{Addr: *listen, Handler: http.HandlerFunc(mock.serveHTTP), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		log.Printf("mock %s provider listening on %s", *kind, mock.baseURL)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}
