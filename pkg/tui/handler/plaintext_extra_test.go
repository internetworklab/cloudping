package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLIHandlerHelpAndErrorsStayReadablePlainText(t *testing.T) {
	for _, command := range []string{"--help", "sources --help", "version --help"} {
		t.Run(command, func(t *testing.T) {
			handler, _ := newTestCLIHandler()
			request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader(command))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Usage:") {
				t.Fatalf("help response = %d %q", recorder.Code, recorder.Body.String())
			}
		})
	}
	handler, _ := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("ping --bad\x1b[31m 192.0.2.1"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if strings.Contains(recorder.Body.String(), "\x1b") || recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("ANSI escaped into error response: %q", recorder.Body.String())
	}
}

func TestCLIHandlerHelpIncludesDNSButNotHTTP(t *testing.T) {
	handler, _ := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("help"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || !strings.Contains(body, "dns [flags] --resolver RESOLVER TARGET") || strings.Contains(body, "http") {
		t.Fatalf("help response = %d %q", recorder.Code, body)
	}
}
