package handler

import (
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithLogDoesNotWriteRequestQuery(t *testing.T) {
	var output strings.Builder
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	handler := WithLog(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/login/as/acme/auth?code=secret-code&state=secret-state", nil))
	if strings.Contains(output.String(), "secret-code") || strings.Contains(output.String(), "secret-state") {
		t.Fatalf("request query was written to the log: %s", output.String())
	}
	if !strings.Contains(output.String(), "/api/login/as/acme/auth") {
		t.Fatalf("request path missing from log: %s", output.String())
	}
}
