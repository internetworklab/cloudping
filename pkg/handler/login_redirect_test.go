package handler

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestValidateLoginReturnTo(t *testing.T) {
	for _, valid := range []string{"/", "/login/authorize?request_id=abc", "/login/device?user_code=WDJB-MJHT", "/local/%E7%99%BB%E5%BD%95?x=1"} {
		if err := validateLoginReturnTo(valid); err != nil {
			t.Errorf("valid return_to %q rejected: %v", valid, err)
		}
	}
	invalid := []string{
		"", "login/authorize", "https://evil.example/path", "http://evil.example", "//evil.example/path", "///evil.example",
		"/" + string(rune(92)) + "evil", string(rune(92)) + "evil", "/%5cevil", "/%5Cevil", "/%2f%2fevil.example", "/login/authorize#fragment",
		"/line\nbreak", "/%0d%0aLocation:%20https://evil.example", "/%00", "/" + strings.Repeat("x", maxReturnToLength),
	}
	for _, raw := range invalid {
		if err := validateLoginReturnTo(raw); err == nil {
			t.Errorf("unsafe return_to %q accepted", raw)
		}
	}
}

func TestLoginReturnToCookieLifecycle(t *testing.T) {
	const target = "/login/authorize?request_id=abc"
	start := httptest.NewRequest(http.MethodGet, "/api/login/as/acme/start?return_to="+url.QueryEscape(target), nil)
	startRecorder := httptest.NewRecorder()
	if !prepareLoginReturnTo(startRecorder, start) {
		t.Fatal("valid return_to was rejected")
	}
	var stored *http.Cookie
	for _, cookie := range startRecorder.Result().Cookies() {
		if cookie.Name == DefaultReturnToCookieKey {
			stored = cookie
		}
	}
	if stored == nil || !stored.HttpOnly || !stored.Secure || stored.SameSite != http.SameSiteLaxMode || stored.MaxAge <= 0 || stored.Expires.IsZero() {
		t.Fatalf("unsafe or non-expiring return_to cookie: %+v", stored)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(stored.Value)
	if err != nil || string(decoded) != target {
		t.Fatalf("cookie target decode = %q, %v", decoded, err)
	}
	callback := httptest.NewRequest(http.MethodGet, "/api/login/as/acme/auth?code=secret-code&state=state", nil)
	callback.AddCookie(stored)
	callbackRecorder := httptest.NewRecorder()
	redirectAfterLogin(callbackRecorder, callback, "/")
	if callbackRecorder.Code != http.StatusTemporaryRedirect || callbackRecorder.Header().Get("Location") != target {
		t.Fatalf("callback redirect = %d %q", callbackRecorder.Code, callbackRecorder.Header().Get("Location"))
	}
	if strings.Contains(callbackRecorder.Header().Get("Location"), "secret-code") {
		t.Fatal("OAuth code leaked into return_to redirect")
	}
	assertReturnToCleared(t, callbackRecorder)
}

func TestLoginReturnToRejectsInvalidAndUsesFallback(t *testing.T) {
	for _, target := range []string{"https://evil.example", "//evil.example", "/%5cevil"} {
		req := httptest.NewRequest(http.MethodGet, "/api/login/as/acme/start?return_to="+url.QueryEscape(target), nil)
		recorder := httptest.NewRecorder()
		if prepareLoginReturnTo(recorder, req) || recorder.Code != http.StatusBadRequest {
			t.Errorf("unsafe target %q did not produce 400", target)
		}
		assertReturnToCleared(t, recorder)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/login/as/acme/auth", nil)
	req.AddCookie(&http.Cookie{Name: DefaultReturnToCookieKey, Value: base64.RawURLEncoding.EncodeToString([]byte("//evil.example"))})
	recorder := httptest.NewRecorder()
	redirectAfterLogin(recorder, req, "/safe-default")
	if recorder.Header().Get("Location") != "/safe-default" {
		t.Fatalf("forged cookie bypassed fallback: %q", recorder.Header().Get("Location"))
	}
	assertReturnToCleared(t, recorder)
}

func assertReturnToCleared(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == DefaultReturnToCookieKey && cookie.MaxAge < 0 && cookie.Value == "" && cookie.HttpOnly && cookie.SameSite == http.SameSiteLaxMode {
			return
		}
	}
	t.Fatalf("return_to cookie was not securely cleared: %v", recorder.Result().Cookies())
}
