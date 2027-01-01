package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	authFlowPKCE   = "pkce"
	authFlowDevice = "device"

	defaultAuthOrigin  = "https://ping2.sh"
	defaultAuthTimeout = 5 * time.Minute
	oauthClientID      = "cloudping-cli"
	oauthScope         = "cloudping"

	authCacheVersion     = 1
	authCacheExpirySkew  = 30 * time.Second
	maxOAuthResponseSize = 1 << 20
	maxOAuthErrorText    = 4 << 10
)

type oauthToken struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	Scope       string `json:"scope"`
}

type cachedAuthToken struct {
	Version     int       `json:"version"`
	Origin      string    `json:"origin"`
	Flow        string    `json:"flow"`
	AccessToken string    `json:"access_token"`
	TokenType   string    `json:"token_type"`
	Scope       string    `json:"scope"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type authFlowResolver struct {
	originDomain string
	flow         string
	timeout      time.Duration
	httpClient   *http.Client
	out          io.Writer

	// cachePath is a complete test-injectable filename. cacheDir instead
	// selects the directory containing origin-specific cache files.
	cachePath    string
	cacheDir     string
	disableCache bool

	openBrowser func(context.Context, string) error
	random      io.Reader
	now         func() time.Time
	sleep       func(context.Context, time.Duration) error
}

func (r *authFlowResolver) resolve(ctx context.Context) (string, error) {
	flow := strings.ToLower(strings.TrimSpace(r.flow))
	if flow == "" {
		flow = authFlowPKCE
	}
	if flow != authFlowPKCE && flow != authFlowDevice {
		return "", fmt.Errorf("invalid auth flow %q: must be pkce or device", flow)
	}
	origin, err := normalizeAuthOrigin(r.originDomain)
	if err != nil {
		return "", err
	}
	timeout := r.timeout
	if timeout == 0 {
		timeout = defaultAuthTimeout
	}
	if timeout < 0 {
		return "", fmt.Errorf("auth timeout must be positive")
	}

	cachePath := ""
	if !r.disableCache {
		cachePath, err = r.credentialsPath(origin)
		if err != nil {
			return "", err
		}
		token, err := loadCachedAuthToken(cachePath, origin, flow, r.currentTime())
		if err != nil {
			return "", err
		}
		if token != "" {
			return token, nil
		}
	}

	authCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var token oauthToken
	switch flow {
	case authFlowPKCE:
		token, err = r.authorizePKCE(authCtx, origin)
	case authFlowDevice:
		token, err = r.authorizeDevice(authCtx, origin)
	}
	if err != nil {
		return "", fmt.Errorf("%s authorization failed: %w", flow, err)
	}
	if err := validateOAuthToken(token); err != nil {
		return "", fmt.Errorf("invalid OAuth token response: %w", err)
	}
	if cachePath != "" {
		if err := r.saveCachedAuthToken(cachePath, origin, flow, token); err != nil {
			return "", err
		}
	}
	return token.AccessToken, nil
}

func normalizeAuthOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = defaultAuthOrigin
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" || parsed.Opaque != "" {
		return "", fmt.Errorf("origin domain must be an absolute http(s) origin")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return "", fmt.Errorf("origin domain must use https, or http for localhost debugging")
	}
	if (parsed.Scheme == "https" && parsed.Port() == "443") || (parsed.Scheme == "http" && parsed.Port() == "80") {
		parsed.Host = strings.TrimSuffix(parsed.Host, ":"+parsed.Port())
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", fmt.Errorf("origin domain cannot contain userinfo, query or fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("origin domain cannot contain a path")
	}
	if parsed.Scheme == "http" {
		hostname := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
		ip := net.ParseIP(hostname)
		if hostname != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("plain HTTP origin domain is allowed only for localhost or a loopback address")
		}
	}
	parsed.Path = ""
	parsed.RawPath = ""
	return parsed.String(), nil
}

func (r *authFlowResolver) credentialsPath(origin string) (string, error) {
	if r.cachePath != "" {
		return r.cachePath, nil
	}
	dir := r.cacheDir
	if dir == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("locate user config directory: %w", err)
		}
		dir = filepath.Join(configDir, "cloudping")
	}
	digest := sha256.Sum256([]byte(origin))
	return filepath.Join(dir, "credentials-"+hex.EncodeToString(digest[:])+".json"), nil
}

func loadCachedAuthToken(path, origin, flow string, now time.Time) (string, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read OAuth credentials cache: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("stat OAuth credentials cache: %w", err)
	}
	// Never consume a non-regular or group/world-readable credential file.
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > maxOAuthResponseSize {
		return "", nil
	}
	var cached cachedAuthToken
	if err := json.NewDecoder(io.LimitReader(file, maxOAuthResponseSize)).Decode(&cached); err != nil {
		return "", nil
	}
	if cached.Version != authCacheVersion || cached.Origin != origin || cached.AccessToken == "" ||
		(cached.Flow != authFlowPKCE && cached.Flow != authFlowDevice) || cached.Flow != flow ||
		!strings.EqualFold(cached.TokenType, "Bearer") || cached.Scope != oauthScope {
		return "", nil
	}
	if !now.Add(authCacheExpirySkew).Before(cached.ExpiresAt) {
		return "", nil
	}
	return cached.AccessToken, nil
}

func (r *authFlowResolver) saveCachedAuthToken(path, origin, flow string, token oauthToken) error {
	lifetime, err := oauthSeconds(token.ExpiresIn)
	if err != nil {
		return fmt.Errorf("invalid OAuth token lifetime: %w", err)
	}
	cached := cachedAuthToken{
		Version: authCacheVersion, Origin: origin, Flow: flow, AccessToken: token.AccessToken,
		TokenType: token.TokenType, Scope: token.Scope, ExpiresAt: r.currentTime().Add(lifetime),
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create OAuth credentials directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("secure OAuth credentials directory: %w", err)
	}
	file, err := os.CreateTemp(dir, ".credentials-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary OAuth credentials: %w", err)
	}
	temporaryPath := file.Name()
	defer os.Remove(temporaryPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return fmt.Errorf("secure temporary OAuth credentials: %w", err)
	}
	if err := json.NewEncoder(file).Encode(cached); err != nil {
		file.Close()
		return fmt.Errorf("encode OAuth credentials: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("sync OAuth credentials: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close OAuth credentials: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("atomically replace OAuth credentials: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("secure OAuth credentials cache: %w", err)
	}
	return nil
}

func (r *authFlowResolver) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *authFlowResolver) randomSource() io.Reader {
	if r.random != nil {
		return r.random
	}
	return rand.Reader
}

func (r *authFlowResolver) writer() io.Writer {
	if r.out != nil {
		return r.out
	}
	return os.Stdout
}

func (r *authFlowResolver) client() *http.Client {
	if r.httpClient != nil {
		return r.httpClient
	}
	return http.DefaultClient
}

func (r *authFlowResolver) wait(ctx context.Context, duration time.Duration) error {
	if r.sleep != nil {
		return r.sleep(ctx, duration)
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *authFlowResolver) randomToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := io.ReadFull(r.randomSource(), buffer); err != nil {
		return "", fmt.Errorf("generate OAuth random value: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func pkceS256(verifier string) string {
	digest := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

type pkceCallbackResult struct {
	code string
	err  error
}

func writePKCECallbackHTML(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<!doctype html><html><body><p>%s</p></body></html>", html.EscapeString(message))
}

func (r *authFlowResolver) authorizePKCE(ctx context.Context, origin string) (oauthToken, error) {
	state, err := r.randomToken()
	if err != nil {
		return oauthToken{}, err
	}
	verifier, err := r.randomToken()
	if err != nil {
		return oauthToken{}, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return oauthToken{}, fmt.Errorf("listen for PKCE callback: %w", err)
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		listener.Close()
		return oauthToken{}, fmt.Errorf("determine PKCE callback address: %w", err)
	}
	redirectURI := "http://127.0.0.1:" + port + "/callback"
	callbackResults := make(chan pkceCallbackResult, 1)
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/callback" {
			http.NotFound(w, request)
			return
		}
		if request.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writePKCECallbackHTML(w, http.StatusMethodNotAllowed, "Method not allowed.")
			return
		}
		query := request.URL.Query()
		result := pkceCallbackResult{}
		status := http.StatusOK
		message := "Authorization complete. Return to your terminal."
		switch {
		case subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(state)) != 1:
			result.err = fmt.Errorf("PKCE callback state mismatch")
			status = http.StatusBadRequest
			message = "Authorization state validation failed. Return to your terminal."
		case query.Get("error") != "":
			code := boundedOAuthText(query.Get("error"))
			description := boundedOAuthText(query.Get("error_description"))
			result.err = fmt.Errorf("authorization endpoint returned %s", code)
			if description != "" {
				result.err = fmt.Errorf("authorization endpoint returned %s: %s", code, description)
			}
			status = http.StatusBadRequest
			message = "Authorization failed. Return to your terminal for details."
		case query.Get("code") == "":
			result.err = fmt.Errorf("PKCE callback did not include an authorization code")
			status = http.StatusBadRequest
			message = "Authorization code was missing. Return to your terminal."
		default:
			result.code = query.Get("code")
		}
		writePKCECallbackHTML(w, status, message)
		select {
		case callbackResults <- result:
		default:
		}
	})
	serveErrors := make(chan error, 1)
	go func() {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
		serveErrors <- err
	}()
	defer func() {
		_ = server.Close()
		_ = listener.Close()
	}()

	challenge := pkceS256(verifier)
	authorizationURL := origin + "/api/oauth/authorize?" + url.Values{
		"response_type":         {"code"},
		"client_id":             {oauthClientID},
		"redirect_uri":          {redirectURI},
		"state":                 {state},
		"scope":                 {oauthScope},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}.Encode()
	fmt.Fprintln(r.writer(), "Opening a browser for CloudPing CLI authorization.")
	opener := r.openBrowser
	if opener == nil {
		opener = openPlatformBrowser
	}
	if err := opener(ctx, authorizationURL); err != nil {
		fmt.Fprintf(r.writer(), "Could not open the browser: %v\nOpen this URL manually:\n%s\n", err, authorizationURL)
	}

	var callbackResult pkceCallbackResult
	select {
	case result := <-callbackResults:
		if result.err != nil {
			return oauthToken{}, result.err
		}
		callbackResult = result
	case err := <-serveErrors:
		if err == nil {
			err = fmt.Errorf("callback listener stopped")
		}
		return oauthToken{}, fmt.Errorf("PKCE callback server: %w", err)
	case <-ctx.Done():
		return oauthToken{}, fmt.Errorf("wait for PKCE callback: %w", ctx.Err())
	}

	status, body, err := r.postOAuthForm(ctx, origin+"/api/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {oauthClientID},
		"code":          {callbackResult.code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	})
	if err != nil {
		return oauthToken{}, err
	}
	if status < 200 || status >= 300 {
		return oauthToken{}, oauthHTTPError("PKCE token exchange", status, body, callbackResult.code, verifier)
	}
	var token oauthToken
	if err := json.Unmarshal(body, &token); err != nil {
		return oauthToken{}, fmt.Errorf("decode PKCE token response: %w", err)
	}
	return token, nil
}

func openPlatformBrowser(ctx context.Context, target string) error {
	name, args := platformBrowserCommand(runtime.GOOS, target)
	if err := exec.CommandContext(ctx, name, args...).Run(); err != nil {
		return fmt.Errorf("launch %s: %w", name, err)
	}
	return nil
}

func platformBrowserCommand(goos, target string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{target}
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", target}
	default:
		return "xdg-open", []string{target}
	}
}

type deviceAuthorization struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int64  `json:"expires_in"`
	Interval                int64  `json:"interval"`
}

type oauthProtocolError struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	Interval         int64  `json:"interval"`
}

func (r *authFlowResolver) authorizeDevice(ctx context.Context, origin string) (oauthToken, error) {
	status, body, err := r.postOAuthForm(ctx, origin+"/api/oauth/device_authorization", url.Values{
		"client_id": {oauthClientID},
		"scope":     {oauthScope},
	})
	if err != nil {
		return oauthToken{}, err
	}
	if status < 200 || status >= 300 {
		return oauthToken{}, oauthHTTPError("device authorization", status, body)
	}
	var device deviceAuthorization
	if err := json.Unmarshal(body, &device); err != nil {
		return oauthToken{}, fmt.Errorf("decode device authorization response: %w", err)
	}
	if device.DeviceCode == "" || device.UserCode == "" || device.VerificationURI == "" {
		return oauthToken{}, fmt.Errorf("device authorization response is missing device_code, user_code or verification_uri")
	}
	lifetime, err := oauthSeconds(device.ExpiresIn)
	if err != nil {
		return oauthToken{}, fmt.Errorf("invalid device authorization lifetime: %w", err)
	}
	deadline := r.currentTime().Add(lifetime)
	if device.Interval < 0 {
		return oauthToken{}, fmt.Errorf("device authorization interval cannot be negative")
	}
	interval := 5 * time.Second
	if device.Interval > 0 {
		interval, err = oauthSeconds(device.Interval)
		if err != nil {
			return oauthToken{}, fmt.Errorf("invalid device polling interval: %w", err)
		}
	}

	fmt.Fprintf(r.writer(), "To authorize CloudPing CLI, visit: %s\nEnter code: %s\n", device.VerificationURI, device.UserCode)
	browserURL := device.VerificationURIComplete
	if browserURL == "" {
		browserURL = device.VerificationURI
	}
	opener := r.openBrowser
	if opener == nil {
		opener = openPlatformBrowser
	}
	if err := opener(ctx, browserURL); err != nil {
		fmt.Fprintf(r.writer(), "Could not open the browser: %v\nOpen this URL manually: %s\n", err, browserURL)
	}

	for {
		if !r.currentTime().Before(deadline) {
			return oauthToken{}, fmt.Errorf("device authorization expired")
		}
		status, body, err := r.postOAuthForm(ctx, origin+"/api/oauth/token", url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {oauthClientID},
			"device_code": {device.DeviceCode},
		})
		if err != nil {
			interval, err = increaseDevicePollingInterval(interval)
			if err != nil {
				return oauthToken{}, fmt.Errorf("network polling backoff: %w", err)
			}
		} else if status >= 200 && status < 300 {
			var token oauthToken
			if err := json.Unmarshal(body, &token); err != nil {
				return oauthToken{}, fmt.Errorf("decode device token response: %w", err)
			}
			return token, nil
		} else {
			var protocolErr oauthProtocolError
			if err := json.Unmarshal(body, &protocolErr); err != nil || protocolErr.Error == "" {
				return oauthToken{}, oauthHTTPError("device token polling", status, body, device.DeviceCode)
			}
			switch protocolErr.Error {
			case "authorization_pending":
			case "slow_down":
				interval, err = increaseDevicePollingInterval(interval)
				if err != nil {
					return oauthToken{}, fmt.Errorf("slow_down polling backoff: %w", err)
				}
				if protocolErr.Interval > 0 {
					advertised, advertisedErr := oauthSeconds(protocolErr.Interval)
					if advertisedErr != nil {
						return oauthToken{}, fmt.Errorf("invalid slow_down polling interval: %w", advertisedErr)
					}
					if advertised > interval {
						interval = advertised
					}
				}
			case "access_denied":
				return oauthToken{}, fmt.Errorf("device authorization was denied%s", oauthErrorDescription(protocolErr.ErrorDescription, device.DeviceCode))
			case "expired_token":
				return oauthToken{}, fmt.Errorf("device authorization expired%s", oauthErrorDescription(protocolErr.ErrorDescription, device.DeviceCode))
			default:
				return oauthToken{}, oauthHTTPError("device token polling", status, body, device.DeviceCode)
			}
		}
		remaining := deadline.Sub(r.currentTime())
		if remaining <= 0 {
			return oauthToken{}, fmt.Errorf("device authorization expired")
		}
		waitDuration := interval
		if waitDuration > remaining {
			waitDuration = remaining
		}
		if err := r.wait(ctx, waitDuration); err != nil {
			if !r.currentTime().Before(deadline) {
				return oauthToken{}, fmt.Errorf("device authorization expired")
			}
			return oauthToken{}, fmt.Errorf("wait to poll device authorization: %w", err)
		}
	}
}

func increaseDevicePollingInterval(current time.Duration) (time.Duration, error) {
	const maxDuration = time.Duration(1<<63 - 1)
	if current > maxDuration-5*time.Second {
		return 0, fmt.Errorf("polling interval is too large")
	}
	return current + 5*time.Second, nil
}

func (r *authFlowResolver) postOAuthForm(ctx context.Context, endpoint string, form url.Values) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, fmt.Errorf("create OAuth request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response, err := r.client().Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("OAuth request failed: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxOAuthResponseSize+1))
	if err != nil {
		return 0, nil, fmt.Errorf("read OAuth response: %w", err)
	}
	if len(body) > maxOAuthResponseSize {
		return 0, nil, fmt.Errorf("OAuth response exceeds %d bytes", maxOAuthResponseSize)
	}
	return response.StatusCode, body, nil
}

func oauthSeconds(seconds int64) (time.Duration, error) {
	if seconds <= 0 {
		return 0, fmt.Errorf("seconds must be positive")
	}
	const maxDuration = time.Duration(1<<63 - 1)
	if seconds > int64(maxDuration/time.Second) {
		return 0, fmt.Errorf("seconds value is too large")
	}
	return time.Duration(seconds) * time.Second, nil
}

func validateOAuthToken(token oauthToken) error {
	if token.AccessToken == "" {
		return fmt.Errorf("access_token is empty")
	}
	if !strings.EqualFold(token.TokenType, "Bearer") {
		return fmt.Errorf("token_type must be Bearer")
	}
	if _, err := oauthSeconds(token.ExpiresIn); err != nil {
		return fmt.Errorf("expires_in is invalid: %w", err)
	}
	if token.Scope != oauthScope {
		return fmt.Errorf("scope must be %s", oauthScope)
	}
	return nil
}

func boundedOAuthText(text string, secrets ...string) string {
	text = strings.TrimSpace(strings.ToValidUTF8(text, ""))
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	if len(text) > maxOAuthErrorText {
		text = strings.ToValidUTF8(text[:maxOAuthErrorText], "") + "..."
	}
	return text
}

func oauthErrorDescription(description string, secrets ...string) string {
	description = boundedOAuthText(description, secrets...)
	if description == "" {
		return ""
	}
	return ": " + description
}

func oauthHTTPError(operation string, status int, body []byte, secrets ...string) error {
	var sensitiveFields struct {
		AccessToken  string `json:"access_token"`
		DeviceCode   string `json:"device_code"`
		Code         string `json:"code"`
		CodeVerifier string `json:"code_verifier"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(body, &sensitiveFields) == nil {
		secrets = append(secrets, sensitiveFields.AccessToken, sensitiveFields.DeviceCode, sensitiveFields.Code, sensitiveFields.CodeVerifier, sensitiveFields.RefreshToken)
	}
	text := boundedOAuthText(string(body), secrets...)
	if text == "" {
		return fmt.Errorf("%s returned HTTP %d", operation, status)
	}
	return fmt.Errorf("%s returned HTTP %d: %s", operation, status, text)
}
