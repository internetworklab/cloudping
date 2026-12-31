package command

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCloudflareAuthenticationErrorsArePlainText(t *testing.T) {
	t.Setenv("TEST_CF_AUDIENCE", "expected-audience")
	cmd := &TUICmd{Authentication: "cloudflare", CloudflareAUDEnv: "TEST_CF_AUDIENCE"}
	handler := cmd.authenticationHandler(http.NotFoundHandler())
	request := httptest.NewRequest(http.MethodPost, "/mail", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("authentication response = %d %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	if strings.Contains(recorder.Body.String(), "{") || !strings.Contains(recorder.Body.String(), "No token") {
		t.Fatalf("authentication body = %q", recorder.Body.String())
	}
}
