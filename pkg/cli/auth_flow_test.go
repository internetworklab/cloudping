package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type authRoundTripFunc func(*http.Request) (*http.Response, error)

func (f authRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func writeAuthTestJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func successfulAuthTestToken(accessToken string) map[string]any {
	return map[string]any{"access_token": accessToken, "token_type": "Bearer", "expires_in": 120, "scope": "cloudping"}
}

func TestAuthFlowRejectsInvalidFlowAndOrigin(t *testing.T) {
	resolver := &authFlowResolver{flow: "automatic", disableCache: true}
	if _, err := resolver.resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "must be pkce or device") {
		t.Fatalf("invalid flow error = %v", err)
	}
	for _, origin := range []string{"http://hub.example", "https://hub.example/path", "ftp://hub.example"} {
		t.Run(origin, func(t *testing.T) {
			if _, err := normalizeAuthOrigin(origin); err == nil {
				t.Fatalf("origin %q was accepted", origin)
			}
		})
	}
	for _, origin := range []string{"https://hub.example", "http://localhost", "http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080"} {
		t.Run(origin, func(t *testing.T) {
			if _, err := normalizeAuthOrigin(origin); err != nil {
				t.Fatalf("origin %q was rejected: %v", origin, err)
			}
		})
	}
}

func TestNormalizeAuthOriginDefaultPorts(t *testing.T) {
	for _, test := range []struct {
		raw  string
		want string
	}{
		{raw: "https://hub.example:443", want: "https://hub.example"},
		{raw: "http://localhost:80", want: "http://localhost"},
		{raw: "https://hub.example:444", want: "https://hub.example:444"},
		{raw: "http://localhost:8080", want: "http://localhost:8080"},
	} {
		t.Run(test.raw, func(t *testing.T) {
			origin, err := normalizeAuthOrigin(test.raw)
			if err != nil {
				t.Fatal(err)
			}
			if origin != test.want {
				t.Fatalf("normalized origin = %q, want %q", origin, test.want)
			}
		})
	}
}

func TestAuthFlowPKCESuccess(t *testing.T) {
	var mutex sync.Mutex
	var expectedChallenge, expectedRedirect string
	var tokenRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/oauth/authorize":
			if request.Method != http.MethodGet {
				t.Errorf("authorize method = %s", request.Method)
			}
			query := request.URL.Query()
			for key, want := range map[string]string{
				"response_type": "code", "client_id": "cloudping-cli", "scope": "cloudping", "code_challenge_method": "S256",
			} {
				if got := query.Get(key); got != want {
					t.Errorf("authorize %s = %q, want %q", key, got, want)
				}
			}
			state, err := base64.RawURLEncoding.DecodeString(query.Get("state"))
			if err != nil || len(state) < 32 {
				t.Errorf("state is not at least 256 bits: length=%d error=%v", len(state), err)
			}
			redirectURI, err := url.Parse(query.Get("redirect_uri"))
			if err != nil || redirectURI.Scheme != "http" || redirectURI.Hostname() != "127.0.0.1" || redirectURI.Path != "/callback" || redirectURI.Port() == "" {
				t.Errorf("redirect URI = %q, parse error = %v", query.Get("redirect_uri"), err)
				http.Error(w, "bad redirect", http.StatusBadRequest)
				return
			}
			mutex.Lock()
			expectedChallenge = query.Get("code_challenge")
			expectedRedirect = redirectURI.String()
			mutex.Unlock()
			callback := *redirectURI
			callback.RawQuery = url.Values{"code": {"test-authorization-code"}, "state": {query.Get("state")}}.Encode()
			http.Redirect(w, request, callback.String(), http.StatusFound)
		case "/api/oauth/token":
			tokenRequests.Add(1)
			if request.Method != http.MethodPost {
				t.Errorf("token method = %s", request.Method)
			}
			if err := request.ParseForm(); err != nil {
				t.Errorf("parse token form: %v", err)
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			for key, want := range map[string]string{
				"grant_type": "authorization_code", "client_id": "cloudping-cli", "code": "test-authorization-code",
			} {
				if got := request.Form.Get(key); got != want {
					t.Errorf("token %s = %q, want %q", key, got, want)
				}
			}
			verifier := request.Form.Get("code_verifier")
			decodedVerifier, err := base64.RawURLEncoding.DecodeString(verifier)
			if err != nil || len(decodedVerifier) < 32 || len(verifier) < 43 || len(verifier) > 128 {
				t.Errorf("invalid PKCE verifier: length=%d decoded=%d error=%v", len(verifier), len(decodedVerifier), err)
			}
			mutex.Lock()
			challenge, redirectURI := expectedChallenge, expectedRedirect
			mutex.Unlock()
			if pkceS256(verifier) != challenge {
				t.Errorf("code challenge does not match verifier")
			}
			if request.Form.Get("redirect_uri") != redirectURI {
				t.Errorf("token redirect URI = %q, want exact %q", request.Form.Get("redirect_uri"), redirectURI)
			}
			if request.Form.Get("refresh_token") != "" {
				t.Error("unexpected refresh grant field")
			}
			writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken("pkce-test-token"))
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()

	var callbackBody string
	opener := func(ctx context.Context, target string) error {
		parsed, err := url.Parse(target)
		if err != nil {
			return err
		}
		redirectURI, err := url.Parse(parsed.Query().Get("redirect_uri"))
		if err != nil {
			return err
		}
		wrongPath := *redirectURI
		wrongPath.Path = "/callback/"
		wrongRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, wrongPath.String(), nil)
		if err != nil {
			return err
		}
		wrongResponse, err := server.Client().Do(wrongRequest)
		if err != nil {
			return err
		}
		wrongResponse.Body.Close()
		if wrongResponse.StatusCode != http.StatusNotFound {
			return fmt.Errorf("non-exact callback path returned %s", wrongResponse.Status)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		response, err := server.Client().Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
		if err != nil {
			return err
		}
		if response.StatusCode != http.StatusOK {
			return fmt.Errorf("authorization browser response = %s", response.Status)
		}
		callbackBody = string(body)
		return nil
	}
	var output bytes.Buffer
	resolver := &authFlowResolver{
		originDomain: server.URL, flow: "pkce", timeout: 2 * time.Second,
		httpClient: server.Client(), out: &output, disableCache: true, openBrowser: opener,
	}
	token, err := resolver.resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token != "pkce-test-token" || tokenRequests.Load() != 1 {
		t.Fatalf("token = %q, token requests = %d", token, tokenRequests.Load())
	}
	if !strings.Contains(callbackBody, "Return to your terminal") || strings.Contains(callbackBody, token) {
		t.Fatalf("callback HTML = %q", callbackBody)
	}
}

func TestAuthFlowPKCERejectsInvalidCallbacks(t *testing.T) {
	tests := []struct {
		name      string
		query     func(url.Values) url.Values
		wantError string
	}{
		{name: "state", query: func(query url.Values) url.Values {
			return url.Values{"code": {"code"}, "state": {"wrong-state"}}
		}, wantError: "state mismatch"},
		{name: "OAuth error", query: func(query url.Values) url.Values {
			return url.Values{"error": {"access_denied"}, "error_description": {"denied by test"}, "state": {query.Get("state")}}
		}, wantError: "access_denied"},
		{name: "OAuth error with wrong state", query: func(query url.Values) url.Values {
			return url.Values{"error": {"access_denied"}, "state": {"wrong-state"}}
		}, wantError: "state mismatch"},
		{name: "OAuth error with missing state", query: func(query url.Values) url.Values {
			return url.Values{"error": {"access_denied"}}
		}, wantError: "state mismatch"},
		{name: "missing code", query: func(query url.Values) url.Values {
			return url.Values{"state": {query.Get("state")}}
		}, wantError: "did not include an authorization code"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var tokenRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				tokenRequests.Add(1)
				writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken("unexpected-token"))
			}))
			defer server.Close()
			opener := func(ctx context.Context, target string) error {
				parsed, err := url.Parse(target)
				if err != nil {
					return err
				}
				callback, err := url.Parse(parsed.Query().Get("redirect_uri"))
				if err != nil {
					return err
				}
				callback.RawQuery = test.query(parsed.Query()).Encode()
				request, err := http.NewRequestWithContext(ctx, http.MethodGet, callback.String(), nil)
				if err != nil {
					return err
				}
				response, err := server.Client().Do(request)
				if err != nil {
					return err
				}
				response.Body.Close()
				if response.StatusCode != http.StatusBadRequest {
					return fmt.Errorf("callback response = %s", response.Status)
				}
				return nil
			}
			resolver := &authFlowResolver{
				originDomain: server.URL, timeout: time.Second, httpClient: server.Client(),
				out: io.Discard, disableCache: true, openBrowser: opener,
			}
			_, err := resolver.resolve(context.Background())
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("callback error = %v, want substring %q", err, test.wantError)
			}
			if tokenRequests.Load() != 0 {
				t.Fatalf("invalid callback reached token endpoint %d times", tokenRequests.Load())
			}
		})
	}
}

func TestAuthFlowPKCEBrowserFailurePrintsURLAndWaits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/oauth/token" {
			http.NotFound(w, request)
			return
		}
		writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken("fallback-test-token"))
	}))
	defer server.Close()
	callbackDone := make(chan error, 1)
	var authorizationURL string
	opener := func(ctx context.Context, target string) error {
		authorizationURL = target
		parsed, err := url.Parse(target)
		if err != nil {
			return err
		}
		callback, err := url.Parse(parsed.Query().Get("redirect_uri"))
		if err != nil {
			return err
		}
		callback.RawQuery = url.Values{"code": {"code"}, "state": {parsed.Query().Get("state")}}.Encode()
		go func() {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, callback.String(), nil)
			if err != nil {
				callbackDone <- err
				return
			}
			response, err := server.Client().Do(request)
			if err == nil {
				response.Body.Close()
			}
			callbackDone <- err
		}()
		return errors.New("test browser unavailable")
	}
	var output bytes.Buffer
	resolver := &authFlowResolver{
		originDomain: server.URL, timeout: time.Second, httpClient: server.Client(),
		out: &output, disableCache: true, openBrowser: opener,
	}
	token, err := resolver.resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token != "fallback-test-token" {
		t.Fatalf("token = %q", token)
	}
	if err := <-callbackDone; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Could not open the browser") || !strings.Contains(output.String(), authorizationURL) {
		t.Fatalf("browser fallback output = %q", output.String())
	}
}

func TestAuthFlowPKCETimeoutCancelsWait(t *testing.T) {
	resolver := &authFlowResolver{
		originDomain: "https://hub.example", timeout: 20 * time.Millisecond, out: io.Discard, disableCache: true,
		openBrowser: func(context.Context, string) error { return nil },
	}
	if _, err := resolver.resolve(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PKCE timeout error = %v", err)
	}
}

func TestPlatformBrowserCommandWindowsUsesNoShell(t *testing.T) {
	const target = "https://hub.example/verify?code=test&state=value"
	name, args := platformBrowserCommand("windows", target)
	if name != "rundll32" || len(args) != 2 || args[0] != "url.dll,FileProtocolHandler" || args[1] != target {
		t.Fatalf("Windows browser command = %q %q", name, args)
	}
}

func TestAuthFlowDevicePendingSlowDownAndSuccess(t *testing.T) {
	for _, test := range []struct {
		name         string
		slowDownBody map[string]any
		wantSleeps   []time.Duration
	}{
		{name: "increase five seconds", slowDownBody: map[string]any{"error": "slow_down"}, wantSleeps: []time.Duration{2 * time.Second, 7 * time.Second}},
		{name: "smaller server interval", slowDownBody: map[string]any{"error": "slow_down", "interval": 3}, wantSleeps: []time.Duration{2 * time.Second, 7 * time.Second}},
		{name: "larger server interval", slowDownBody: map[string]any{"error": "slow_down", "interval": 11}, wantSleeps: []time.Duration{2 * time.Second, 11 * time.Second}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const deviceCode = "device-secret-for-test"
			var polls atomic.Int32
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if err := request.ParseForm(); err != nil {
					t.Errorf("parse form: %v", err)
				}
				switch request.URL.Path {
				case "/api/oauth/device_authorization":
					if request.Form.Get("client_id") != "cloudping-cli" || request.Form.Get("scope") != "cloudping" {
						t.Errorf("device authorization form = %v", request.Form)
					}
					writeAuthTestJSON(w, http.StatusOK, map[string]any{
						"device_code": deviceCode, "user_code": "ABCD-EFGH",
						"verification_uri": server.URL + "/verify", "verification_uri_complete": server.URL + "/verify?code=ABCD-EFGH",
						"expires_in": 60, "interval": 2,
					})
				case "/api/oauth/token":
					if request.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" ||
						request.Form.Get("client_id") != "cloudping-cli" || request.Form.Get("device_code") != deviceCode {
						t.Errorf("device token form has incorrect grant, client or device code")
					}
					if request.Form.Get("code") != "" || request.Form.Get("code_verifier") != "" || request.Form.Get("refresh_token") != "" {
						t.Error("device polling included a PKCE or refresh grant field")
					}
					switch polls.Add(1) {
					case 1:
						writeAuthTestJSON(w, http.StatusBadRequest, map[string]any{"error": "authorization_pending"})
					case 2:
						writeAuthTestJSON(w, http.StatusBadRequest, test.slowDownBody)
					default:
						writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken("device-test-token"))
					}
				default:
					http.NotFound(w, request)
				}
			}))
			defer server.Close()
			now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
			var sleeps []time.Duration
			var openedURL string
			var output bytes.Buffer
			resolver := &authFlowResolver{
				originDomain: server.URL, flow: "device", timeout: time.Second, httpClient: server.Client(), out: &output, disableCache: true,
				openBrowser: func(_ context.Context, target string) error {
					openedURL = target
					return errors.New("test browser unavailable")
				},
				now: func() time.Time { return now },
				sleep: func(_ context.Context, duration time.Duration) error {
					sleeps = append(sleeps, duration)
					now = now.Add(duration)
					return nil
				},
			}
			token, err := resolver.resolve(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if token != "device-test-token" || polls.Load() != 3 {
				t.Fatalf("token = %q, polls = %d", token, polls.Load())
			}
			if len(sleeps) != len(test.wantSleeps) {
				t.Fatalf("sleeps = %v, want %v", sleeps, test.wantSleeps)
			}
			for index := range sleeps {
				if sleeps[index] != test.wantSleeps[index] {
					t.Fatalf("sleeps = %v, want %v", sleeps, test.wantSleeps)
				}
			}
			if openedURL != server.URL+"/verify?code=ABCD-EFGH" {
				t.Fatalf("opened URL = %q", openedURL)
			}
			text := output.String()
			if !strings.Contains(text, server.URL+"/verify") || !strings.Contains(text, "ABCD-EFGH") || !strings.Contains(text, "Could not open the browser") {
				t.Fatalf("device instructions = %q", text)
			}
			if strings.Contains(text, deviceCode) || strings.Contains(text, token) {
				t.Fatalf("device output leaked credentials: %q", text)
			}
		})
	}
}

func TestAuthFlowDeviceNetworkErrorBacksOffAndRetries(t *testing.T) {
	const deviceCode = "network-error-device-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/oauth/device_authorization":
			writeAuthTestJSON(w, http.StatusOK, map[string]any{
				"device_code": deviceCode, "user_code": "NETWORK-CODE", "verification_uri": "https://hub.example/verify", "expires_in": 60, "interval": 2,
			})
		case "/api/oauth/token":
			writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken("network-retry-token"))
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	baseTransport := server.Client().Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	var tokenAttempts atomic.Int32
	httpClient := &http.Client{Transport: authRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/api/oauth/token" && tokenAttempts.Add(1) == 1 {
			return nil, errors.New("temporary network failure containing " + deviceCode)
		}
		return baseTransport.RoundTrip(request)
	})}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	var output bytes.Buffer
	resolver := &authFlowResolver{
		originDomain: server.URL, flow: "device", timeout: time.Second, httpClient: httpClient, out: &output, disableCache: true,
		openBrowser: func(context.Context, string) error { return nil },
		now:         func() time.Time { return now },
		sleep: func(_ context.Context, duration time.Duration) error {
			sleeps = append(sleeps, duration)
			now = now.Add(duration)
			return nil
		},
	}
	token, err := resolver.resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token != "network-retry-token" || tokenAttempts.Load() != 2 {
		t.Fatalf("token = %q, token attempts = %d", token, tokenAttempts.Load())
	}
	if len(sleeps) != 1 || sleeps[0] != 7*time.Second {
		t.Fatalf("network backoff sleeps = %v, want [7s]", sleeps)
	}
	if strings.Contains(output.String(), deviceCode) || strings.Contains(output.String(), token) {
		t.Fatalf("network retry output leaked credentials: %q", output.String())
	}
}

func TestAuthFlowDeviceDenyAndExpiredToken(t *testing.T) {
	for _, test := range []struct {
		oauthError string
		want       string
	}{
		{oauthError: "access_denied", want: "denied"},
		{oauthError: "expired_token", want: "expired"},
	} {
		t.Run(test.oauthError, func(t *testing.T) {
			const deviceCode = "sensitive-device-code"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/api/oauth/device_authorization":
					writeAuthTestJSON(w, http.StatusOK, map[string]any{
						"device_code": deviceCode, "user_code": "CODE", "verification_uri": "https://hub.example/verify", "expires_in": 60, "interval": 1,
					})
				case "/api/oauth/token":
					writeAuthTestJSON(w, http.StatusBadRequest, map[string]any{"error": test.oauthError, "error_description": "details " + deviceCode})
				default:
					http.NotFound(w, request)
				}
			}))
			defer server.Close()
			var output bytes.Buffer
			resolver := &authFlowResolver{
				originDomain: server.URL, flow: "device", httpClient: server.Client(), out: &output, disableCache: true,
				openBrowser: func(context.Context, string) error { return nil },
			}
			_, err := resolver.resolve(context.Background())
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("device error = %v", err)
			}
			if strings.Contains(err.Error(), deviceCode) || strings.Contains(output.String(), deviceCode) {
				t.Fatalf("device code leaked: error=%v output=%q", err, output.String())
			}
		})
	}
}

func TestAuthFlowDeviceHonorsExpiryAndCancellation(t *testing.T) {
	for _, test := range []struct {
		name      string
		sleep     func(*time.Time, context.Context, time.Duration) error
		wantError string
		wantIs    error
	}{
		{name: "expiry", sleep: func(now *time.Time, _ context.Context, duration time.Duration) error {
			*now = now.Add(duration)
			return nil
		}, wantError: "expired"},
		{name: "cancellation", sleep: func(_ *time.Time, _ context.Context, _ time.Duration) error {
			return context.Canceled
		}, wantError: "wait to poll", wantIs: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path == "/api/oauth/device_authorization" {
					writeAuthTestJSON(w, http.StatusOK, map[string]any{
						"device_code": "device-code", "user_code": "CODE", "verification_uri": "https://hub.example/verify", "expires_in": 5, "interval": 10,
					})
					return
				}
				writeAuthTestJSON(w, http.StatusBadRequest, map[string]any{"error": "authorization_pending"})
			}))
			defer server.Close()
			now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
			resolver := &authFlowResolver{
				originDomain: server.URL, flow: "device", httpClient: server.Client(), out: io.Discard, disableCache: true,
				openBrowser: func(context.Context, string) error { return nil },
				now:         func() time.Time { return now },
				sleep:       func(ctx context.Context, duration time.Duration) error { return test.sleep(&now, ctx, duration) },
			}
			_, err := resolver.resolve(context.Background())
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("device error = %v, want %q", err, test.wantError)
			}
			if test.wantIs != nil && !errors.Is(err, test.wantIs) {
				t.Fatalf("device error = %v, want errors.Is %v", err, test.wantIs)
			}
		})
	}
}

func TestAuthFlowErrorBodyIsBoundedAndRedacted(t *testing.T) {
	const deviceCode = "never-print-this-device-code"
	const accessToken = "never-print-this-access-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api/oauth/device_authorization" {
			writeAuthTestJSON(w, http.StatusOK, map[string]any{
				"device_code": deviceCode, "user_code": "CODE", "verification_uri": "https://hub.example/verify", "expires_in": 60,
			})
			return
		}
		writeAuthTestJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_request", "error_description": deviceCode + " " + accessToken + " " + strings.Repeat("x", maxOAuthErrorText+1000),
			"access_token": accessToken,
		})
	}))
	defer server.Close()
	resolver := &authFlowResolver{
		originDomain: server.URL, flow: "device", httpClient: server.Client(), out: io.Discard, disableCache: true,
		openBrowser: func(context.Context, string) error { return nil },
	}
	_, err := resolver.resolve(context.Background())
	if err == nil {
		t.Fatal("expected token polling error")
	}
	if strings.Contains(err.Error(), deviceCode) || strings.Contains(err.Error(), accessToken) {
		t.Fatalf("error leaked OAuth credentials: %v", err)
	}
	if len(err.Error()) > maxOAuthErrorText+512 {
		t.Fatalf("error body was not bounded: %d bytes", len(err.Error()))
	}
}

func TestAuthFlowCachePermissionsReuseAndExpiry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not available on Windows")
	}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	const origin = "https://hub-one.example"
	cacheDir := filepath.Join(t.TempDir(), "cloudping")
	resolver := &authFlowResolver{originDomain: origin, flow: "device", cacheDir: cacheDir, now: func() time.Time { return now }}
	path, err := resolver.credentialsPath(origin)
	if err != nil {
		t.Fatal(err)
	}
	otherPath, err := resolver.credentialsPath("https://hub-two.example")
	if err != nil {
		t.Fatal(err)
	}
	if path == otherPath {
		t.Fatal("different origins share a credential cache path")
	}
	if err := resolver.saveCachedAuthToken(path, origin, authFlowDevice, oauthToken{AccessToken: "cached-token", TokenType: "Bearer", ExpiresIn: 120, Scope: "cloudping"}); err != nil {
		t.Fatal(err)
	}
	directoryInfo, err := os.Stat(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o700 || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("cache permissions: directory=%#o file=%#o", directoryInfo.Mode().Perm(), fileInfo.Mode().Perm())
	}
	var cached cachedAuthToken
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(file).Decode(&cached); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()
	if cached.Version != authCacheVersion || cached.Origin != origin || cached.Flow != authFlowDevice {
		t.Fatalf("cached credentials = %+v", cached)
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("temporary cache files remain: %v", entries)
	}
	resolver.httpClient = &http.Client{Transport: authRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected HTTP request to %s", request.URL)
	})}
	resolver.openBrowser = func(context.Context, string) error { return errors.New("unexpected browser open") }
	token, err := resolver.resolve(context.Background())
	if err != nil || token != "cached-token" {
		t.Fatalf("cached token = %q, error = %v", token, err)
	}
	if tokenAtSkew, err := loadCachedAuthToken(path, origin, authFlowDevice, now.Add(91*time.Second)); err != nil || tokenAtSkew != "" {
		t.Fatalf("token inside expiry skew = %q, error = %v", tokenAtSkew, err)
	}
	if otherOriginToken, err := loadCachedAuthToken(path, "https://hub-two.example", authFlowDevice, now); err != nil || otherOriginToken != "" {
		t.Fatalf("wrong-origin token = %q, error = %v", otherOriginToken, err)
	}
}

func TestAuthFlowCacheHonorsSelectedFlow(t *testing.T) {
	tests := []struct {
		name              string
		cachedFlow        string
		selectedFlow      string
		cachedToken       string
		wantToken         string
		legacy            bool
		wantAuthorization bool
	}{
		{name: "PKCE to device", cachedFlow: authFlowPKCE, selectedFlow: authFlowDevice, cachedToken: "cached-pkce-token", wantToken: "device-reauthorized-token", wantAuthorization: true},
		{name: "device to PKCE", cachedFlow: authFlowDevice, selectedFlow: authFlowPKCE, cachedToken: "cached-device-token", wantToken: "pkce-reauthorized-token", wantAuthorization: true},
		{name: "same PKCE flow", cachedFlow: authFlowPKCE, selectedFlow: authFlowPKCE, cachedToken: "cached-pkce-token", wantToken: "cached-pkce-token"},
		{name: "same device flow", cachedFlow: authFlowDevice, selectedFlow: authFlowDevice, cachedToken: "cached-device-token", wantToken: "cached-device-token"},
		{name: "legacy cache without flow", selectedFlow: authFlowDevice, cachedToken: "legacy-token", wantToken: "device-reauthorized-token", legacy: true, wantAuthorization: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
			freshToken := test.selectedFlow + "-reauthorized-token"
			var tokenRequests, deviceAuthorizations atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/api/oauth/device_authorization":
					deviceAuthorizations.Add(1)
					writeAuthTestJSON(w, http.StatusOK, map[string]any{
						"device_code": "cache-flow-device-code", "user_code": "CACHE-FLOW",
						"verification_uri": "https://hub.example/verify", "expires_in": 60,
					})
				case "/api/oauth/token":
					tokenRequests.Add(1)
					if err := request.ParseForm(); err != nil {
						t.Errorf("parse token form: %v", err)
						http.Error(w, "bad form", http.StatusBadRequest)
						return
					}
					switch request.Form.Get("grant_type") {
					case "authorization_code":
						if test.selectedFlow != authFlowPKCE {
							t.Errorf("selected flow %q used PKCE authorization", test.selectedFlow)
						}
					case "urn:ietf:params:oauth:grant-type:device_code":
						if test.selectedFlow != authFlowDevice {
							t.Errorf("selected flow %q used device authorization", test.selectedFlow)
						}
					default:
						t.Errorf("unexpected grant type %q", request.Form.Get("grant_type"))
					}
					writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken(freshToken))
				default:
					http.NotFound(w, request)
				}
			}))
			defer server.Close()
			origin, err := normalizeAuthOrigin(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "credentials.json")
			if test.legacy {
				contents, err := json.Marshal(map[string]any{
					"version": authCacheVersion, "origin": origin, "access_token": test.cachedToken,
					"token_type": "Bearer", "scope": oauthScope, "expires_at": now.Add(120 * time.Second),
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, contents, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				writer := &authFlowResolver{now: func() time.Time { return now }}
				if err := writer.saveCachedAuthToken(path, origin, test.cachedFlow, oauthToken{
					AccessToken: test.cachedToken, TokenType: "Bearer", ExpiresIn: 120, Scope: oauthScope,
				}); err != nil {
					t.Fatal(err)
				}
			}
			resolver := &authFlowResolver{
				originDomain: origin, flow: test.selectedFlow, timeout: 2 * time.Second,
				httpClient: server.Client(), out: io.Discard, cachePath: path,
				now: func() time.Time { return now },
				openBrowser: func(ctx context.Context, target string) error {
					if test.selectedFlow == authFlowDevice {
						return nil
					}
					parsed, err := url.Parse(target)
					if err != nil {
						return err
					}
					callback, err := url.Parse(parsed.Query().Get("redirect_uri"))
					if err != nil {
						return err
					}
					callback.RawQuery = url.Values{"code": {"cache-flow-code"}, "state": {parsed.Query().Get("state")}}.Encode()
					request, err := http.NewRequestWithContext(ctx, http.MethodGet, callback.String(), nil)
					if err != nil {
						return err
					}
					response, err := server.Client().Do(request)
					if err != nil {
						return err
					}
					response.Body.Close()
					return nil
				},
			}
			token, err := resolver.resolve(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if token != test.wantToken {
				t.Fatalf("token = %q, want %q", token, test.wantToken)
			}
			wantTokenRequests, wantDeviceAuthorizations := 0, 0
			if test.wantAuthorization {
				wantTokenRequests = 1
				if test.selectedFlow == authFlowDevice {
					wantDeviceAuthorizations = 1
				}
			}
			if got := int(tokenRequests.Load()); got != wantTokenRequests {
				t.Fatalf("token requests = %d, want %d", got, wantTokenRequests)
			}
			if got := int(deviceAuthorizations.Load()); got != wantDeviceAuthorizations {
				t.Fatalf("device authorizations = %d, want %d", got, wantDeviceAuthorizations)
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cached cachedAuthToken
			if err := json.Unmarshal(contents, &cached); err != nil {
				t.Fatal(err)
			}
			if cached.Flow != test.selectedFlow || cached.AccessToken != test.wantToken {
				t.Fatalf("cached flow = %q, token = %q", cached.Flow, cached.AccessToken)
			}
		})
	}
}

func TestAuthFlowExpiredCacheReauthorizesAndSaves(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api/oauth/device_authorization" {
			writeAuthTestJSON(w, http.StatusOK, map[string]any{
				"device_code": "new-device-code", "user_code": "NEW-CODE", "verification_uri": "https://hub.example/verify", "expires_in": 60,
			})
			return
		}
		writeAuthTestJSON(w, http.StatusOK, successfulAuthTestToken("replacement-token"))
	}))
	defer server.Close()
	origin, err := normalizeAuthOrigin(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "nested", "credentials.json")
	resolver := &authFlowResolver{
		originDomain: origin, flow: "device", cachePath: path, httpClient: server.Client(), out: io.Discard,
		now: func() time.Time { return now }, openBrowser: func(context.Context, string) error { return nil },
	}
	if err := resolver.saveCachedAuthToken(path, origin, authFlowDevice, oauthToken{AccessToken: "expired-token", TokenType: "Bearer", ExpiresIn: 20, Scope: "cloudping"}); err != nil {
		t.Fatal(err)
	}
	token, err := resolver.resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token != "replacement-token" {
		t.Fatalf("token = %q", token)
	}
	cachedToken, err := loadCachedAuthToken(path, origin, authFlowDevice, now)
	if err != nil || cachedToken != "replacement-token" {
		t.Fatalf("saved replacement token = %q, error = %v", cachedToken, err)
	}
}
