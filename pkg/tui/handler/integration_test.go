package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func newRealTaskAPIHandler(t *testing.T) (*CLIHandler, func()) {
	t.Helper()
	store := task.NewMemoryStore()
	hub := taskapi.New(store, taskapi.Config{
		Sources:  source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping", "traceroute", "dns"}}},
		Executor: &taskmock.Executor{Store: store}, HeartbeatInterval: time.Hour,
	})
	server := httptest.NewServer(http.StripPrefix("/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "integration"))
		hub.ServeHTTP(w, r)
	})))
	handler := &CLIHandler{
		Runner:              &pkgcli.TaskBatchRunner{Root: pkgcli.TaskCLICmd{HubURL: server.URL}},
		GlobalSharedContext: &pkgutils.GlobalSharedContext{}, TerminalWidth: 100, TerminalHeight: 100,
	}
	return handler, func() { server.Close(); hub.Close() }
}

func TestCLIHandlerWithRealTaskAPIAndNDJSON(t *testing.T) {
	for _, test := range []struct {
		name     string
		command  string
		contains []string
	}{
		{name: "Ping", command: "ping --source=mock-source --transport=ndjson --count=2 --interval=1ms --timeout=10ms 192.0.2.1", contains: []string{"64 bytes from 192.0.2.1", "2 packets transmitted, 2 received, 0.0% packet loss"}},
		{name: "Traceroute", command: "traceroute --source=mock-source --transport=ndjson --count=1 --max-hops=3 --interval=1ms --timeout=10ms 192.0.2.1", contains: []string{"traceroute to 192.0.2.1 from mock-source", "hop-2.mock.invalid", "Stats (Rx/Tx/Loss)"}},
		{name: "DNS", command: "dns --source=mock-source --transport=ndjson --count=1 --interval=1ms --timeout=10ms --resolver=1.1.1.1 example.com", contains: []string{"query=example.com type=a resolver=1.1.1.1:53 transport=udp", "answer=192.0.2.1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, cleanup := newRealTaskAPIHandler(t)
			defer cleanup()
			request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader(test.command))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			body := recorder.Body.String()
			for _, expected := range test.contains {
				if !strings.Contains(body, expected) {
					t.Fatalf("response missing %q:\n%s", expected, body)
				}
			}
			if recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" || strings.Contains(body, "\x1b") || strings.Contains(body, "<table") || strings.Contains(body, "{\"task_id\"") {
				t.Fatalf("non-plain output leaked:\n%s", body)
			}
		})
	}
}

func TestMailHandlerDNSWithRealTaskAPIAndNDJSON(t *testing.T) {
	handler, cleanup := newRealTaskAPIHandler(t)
	defer cleanup()
	mime := "From: sender@example.com\r\nTo: cli@example.com\r\nSubject: DNS\r\nContent-Type: text/plain; charset=utf-8\r\n\r\ndns --source=mock-source --transport=ndjson --count=1 --interval=1ms --timeout=10ms --query-type=txt --resolver=1.1.1.1 example.com\r\n"
	request := httptest.NewRequest(http.MethodPost, "/mail", strings.NewReader(mime))
	recorder := httptest.NewRecorder()
	emailHandler := &WithEmailHandler{Next: handler}
	emailHandler.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("DNS mail response = %d %q %s", recorder.Code, recorder.Header().Get("Content-Type"), body)
	}
	if !strings.Contains(body, "type=txt") || !strings.Contains(body, "answer=mock TXT answer") || strings.Contains(body, "\x1b") {
		t.Fatalf("DNS mail body = %q", body)
	}
}

func TestMailHandlerWithRealTaskAPIAndNDJSON(t *testing.T) {
	handler, cleanup := newRealTaskAPIHandler(t)
	defer cleanup()
	mime := "From: sender@example.com\r\nTo: cli@example.com\r\nSubject: Ping\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nping --source=mock-source --transport=ndjson --count=1 --interval=1ms --timeout=10ms 192.0.2.1\r\n"
	request := httptest.NewRequest(http.MethodPost, "/mail", strings.NewReader(mime))
	recorder := httptest.NewRecorder()
	emailHandler := &WithEmailHandler{Next: handler}
	emailHandler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("mail response = %d %q %s", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "1 packets transmitted, 1 received, 0.0% packet loss") || strings.Contains(recorder.Body.String(), "\x1b") {
		t.Fatalf("mail body = %q", recorder.Body.String())
	}
}
