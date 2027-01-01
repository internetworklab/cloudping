package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type fakeTaskClient struct {
	kind      task.Kind
	spec      task.Spec
	subscribe func(context.Context, taskclient.Transport, func(task.StreamMessage) error, taskclient.SubscribeProgress) (taskclient.SubscribeReport, error)
}

func (c *fakeTaskClient) Sources(context.Context) ([]source.Info, error) {
	return []source.Info{{NodeName: "S1", Capabilities: []string{"ping", "tcp", "dns"}}}, nil
}

func (c *fakeTaskClient) CreateTask(_ context.Context, kind task.Kind, spec task.Spec) (task.Task, error) {
	c.kind = kind
	c.spec = spec
	return task.NewTask("http-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, spec, nil, time.Now())
}

func (c *fakeTaskClient) CancelTask(context.Context, string) error { return nil }

func (c *fakeTaskClient) SubscribeWithProgress(ctx context.Context, _ string, transport taskclient.Transport, handle func(task.StreamMessage) error, progress taskclient.SubscribeProgress) (taskclient.SubscribeReport, error) {
	if progress.OnStart != nil {
		progress.OnStart(transport)
	}
	if progress.OnReady != nil {
		progress.OnReady(transport)
	}
	if c.subscribe != nil {
		return c.subscribe(ctx, transport, handle, progress)
	}
	return taskclient.SubscribeReport{}, nil
}

func newTestCLIHandler() (*CLIHandler, *fakeTaskClient) {
	client := &fakeTaskClient{}
	return &CLIHandler{
		Runner:              &pkgcli.TaskBatchRunner{Client: client},
		GlobalSharedContext: &pkgutils.GlobalSharedContext{BuildVersion: &pkgutils.BuildVersion{Tags: []string{"v1.2.3"}}},
		TerminalWidth:       100, TerminalHeight: 80,
	}, client
}

func TestCLIHandlerDoesNotWriteResponseUntilExecutionFinishes(t *testing.T) {
	handler, _ := newTestCLIHandler()
	started := make(chan struct{})
	release := make(chan struct{})
	handler.Runner.Client.(*fakeTaskClient).subscribe = func(ctx context.Context, _ taskclient.Transport, _ func(task.StreamMessage) error, _ taskclient.SubscribeProgress) (taskclient.SubscribeReport, error) {
		close(started)
		select {
		case <-release:
			return taskclient.SubscribeReport{}, nil
		case <-ctx.Done():
			return taskclient.SubscribeReport{}, ctx.Err()
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("ping --source=S1 --count=0 192.0.2.1"))
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(recorder, request)
		close(done)
	}()
	<-started
	if recorder.Body.Len() != 0 {
		t.Fatalf("response streamed before completion: %q", recorder.Body.String())
	}
	close(release)
	<-done
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "PING 192.0.2.1 from S1") || strings.Contains(body, "\x1b") {
		t.Fatalf("final Ping frame = %q", body)
	}
	if handler.Runner.Client.(*fakeTaskClient).spec.Count != 1 {
		t.Fatalf("continuous count was not bounded: %+v", handler.Runner.Client.(*fakeTaskClient).spec)
	}
}

func TestCLIHandlerTracerouteReturnsPlainTextDespiteHTMLAccept(t *testing.T) {
	handler, _ := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("traceroute --source=<S1> 192.0.2.1"))
	request.Header.Set("Accept", "text/html")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("status/content-type = %d %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "traceroute to 192.0.2.1 from <S1>") {
		t.Fatalf("HTML frame = %q", body)
	}
	if strings.Contains(body, "<pre>") || strings.Contains(body, "\x1b") {
		t.Fatalf("unescaped HTML or ANSI leaked: %q", body)
	}
}

func TestCLIHandlerTCPPingUsesSharedBoundedRunner(t *testing.T) {
	handler, client := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("ping --tcp --count=0 --source=S1 [2001:db8::1]:443"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if client.spec.L4PacketType != "tcp" || client.spec.Count != 1 || len(client.spec.Targets) != 1 || client.spec.Targets[0].Input != "[2001:db8::1]:443" {
		t.Fatalf("HTTP TCP spec = %+v", client.spec)
	}
	if !strings.Contains(recorder.Body.String(), "TCP PING [2001:db8::1]:443 from S1") {
		t.Fatalf("HTTP TCP frame = %q", recorder.Body.String())
	}
}

func TestBatchCommandDNSAndHTTPBoundary(t *testing.T) {
	command, args, err := batchCommand([]string{"dns", "--resolver=1.1.1.1", "example.com"})
	if err != nil || command != pkgcli.BatchCommandDNS || len(args) != 2 {
		t.Fatalf("DNS batch command = %q, args = %v, error = %v", command, args, err)
	}
	handler, client := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("http example.com"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || client.kind != "" || !strings.Contains(recorder.Body.String(), "unsupported command") || !strings.Contains(recorder.Body.String(), "dns") {
		t.Fatalf("HTTP command response = %d %q, created kind = %q", recorder.Code, recorder.Body.String(), client.kind)
	}
}

func TestCLIHandlerDNSUsesSharedBoundedRunner(t *testing.T) {
	handler, client := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("dns --count=0 --query-type=txt --source=S1 --resolver=1.1.1.1 example.com"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if client.kind != task.KindDNS || client.spec.Count != 1 || len(client.spec.Targets) != 1 || client.spec.Targets[0].Input != "example.com" {
		t.Fatalf("DNS kind/spec = %q %+v", client.kind, client.spec)
	}
	if client.spec.DNS == nil || client.spec.DNS.QueryType != task.DNSQueryTypeTXT || client.spec.DNS.Transport != task.DNSTransportUDP || len(client.spec.DNS.Resolvers) != 1 || client.spec.DNS.Resolvers[0].Address != "1.1.1.1" {
		t.Fatalf("DNS parameters = %+v", client.spec.DNS)
	}
}

func TestCLIHandlerDNSRejectsMultipleQueryNames(t *testing.T) {
	handler, client := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("dns --resolver=1.1.1.1 one.example two.example"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || client.kind != "" || !strings.Contains(recorder.Body.String(), "exactly one query name") {
		t.Fatalf("DNS error response = %d %q, created kind = %q", recorder.Code, recorder.Body.String(), client.kind)
	}
}

func TestCLIHandlerRejectsRootFlagsBeforeCreatingTask(t *testing.T) {
	handler, client := newTestCLIHandler()
	request := httptest.NewRequest(http.MethodPost, "/cli", strings.NewReader("ping --hub-url=http://127.0.0.1:8082 192.0.2.1"))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || client.spec.Targets != nil {
		t.Fatalf("status/spec = %d %+v", recorder.Code, client.spec)
	}
	if recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" || !strings.Contains(recorder.Body.String(), "unknown flag") {
		t.Fatalf("error response = %q", recorder.Body.String())
	}
}

func TestMailAdapterUsesSameFinalFrame(t *testing.T) {
	handler, _ := newTestCLIHandler()
	mime := "From: sender@example.com\r\nTo: cli@example.com\r\nSubject: Ping\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nping --source=S1 192.0.2.1\r\n"
	request := httptest.NewRequest(http.MethodPost, "/mail", strings.NewReader(mime))
	recorder := httptest.NewRecorder()
	emailHandler := &WithEmailHandler{Next: handler}
	emailHandler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "PING 192.0.2.1 from S1") {
		t.Fatalf("mail response = %d %q", recorder.Code, recorder.Body.String())
	}
}

func TestVersionAlwaysReturnsPlainText(t *testing.T) {
	for _, test := range []struct {
		accept   string
		contains string
	}{
		{accept: "application/json", contains: "v1.2.3"},
		{accept: "text/html", contains: "v1.2.3"},
		{accept: "text/plain", contains: "v1.2.3"},
	} {
		t.Run(test.accept, func(t *testing.T) {
			handler, _ := newTestCLIHandler()
			request := httptest.NewRequest(http.MethodPost, "/cli", bytes.NewBufferString("version"))
			request.Header.Set("Accept", test.accept)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" || !strings.Contains(recorder.Body.String(), test.contains) {
				t.Fatalf("version response content-type=%q body=%q", recorder.Header().Get("Content-Type"), recorder.Body.String())
			}
		})
	}
}
