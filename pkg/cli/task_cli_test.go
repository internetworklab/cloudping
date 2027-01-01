package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

type fakeTaskAPIClient struct {
	created     task.Task
	kind        task.Kind
	spec        task.Spec
	sources     []source.Info
	cancelledID string
	cancelErr   error
	subscribe   func(context.Context, taskclient.Transport, func(task.StreamMessage) error) (taskclient.SubscribeReport, error)
}

func (c *fakeTaskAPIClient) Sources(context.Context) ([]source.Info, error) {
	if c.sources != nil {
		return c.sources, nil
	}
	return []source.Info{{NodeName: "S1", Capabilities: []string{"ping"}}}, nil
}

func (c *fakeTaskAPIClient) CreateTask(_ context.Context, kind task.Kind, spec task.Spec) (task.Task, error) {
	c.kind = kind
	c.spec = spec
	created, err := task.NewTask("fake-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, spec, nil, time.Now())
	c.created = created
	return created, err
}

func (c *fakeTaskAPIClient) CancelTask(_ context.Context, taskID string) error {
	c.cancelledID = taskID
	return c.cancelErr
}

func (c *fakeTaskAPIClient) SubscribeWithProgress(ctx context.Context, _ string, transport taskclient.Transport, handle func(task.StreamMessage) error, progress taskclient.SubscribeProgress) (taskclient.SubscribeReport, error) {
	if progress.OnStart != nil {
		progress.OnStart(transport)
	}
	if progress.OnReady != nil {
		progress.OnReady(transport)
	}
	if c.subscribe != nil {
		return c.subscribe(ctx, transport, handle)
	}
	return taskclient.SubscribeReport{}, nil
}

func continuousPingCommand() *TaskPingCmd {
	cmd := &TaskPingCmd{Target: "192.0.2.1"}
	cmd.Probe.Interval = time.Millisecond
	cmd.Probe.Timeout = 100 * time.Millisecond
	cmd.Probe.Transport = taskclient.TransportNDJSON
	return cmd
}

func TestKongPingDefaultsToContinuousAndAcceptsDebug(t *testing.T) {
	var root TaskCLICmd
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "--debug", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if !root.Debug || root.Ping.Count != 0 {
		t.Fatalf("debug=%v count=%d, want true and 0", root.Debug, root.Ping.Count)
	}
}

func TestSignalingTransportDefaultsToQUICAndAllowsWSS(t *testing.T) {
	t.Setenv("CLOUDPING_JWT_TOKEN", "test-static-token")
	var root TaskCLICmd
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if root.SignalingTransport != taskclient.SignalingTransportQUIC {
		t.Fatalf("default signaling transport = %q", root.SignalingTransport)
	}
	client, err := (&TaskCLICmd{HubURL: "https://hub.example/api"}).newClient()
	if err != nil {
		t.Fatal(err)
	}
	if client.SignalingTransport != taskclient.SignalingTransportQUIC || client.WebSocketSignalingURL != "" {
		t.Fatalf("default client signaling = %q, WSS URL = %q", client.SignalingTransport, client.WebSocketSignalingURL)
	}

	root = TaskCLICmd{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "--signaling-transport=wss", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if root.SignalingTransport != taskclient.SignalingTransportWSS {
		t.Fatalf("explicit signaling transport = %q", root.SignalingTransport)
	}
	root.HubURL = "https://hub.example/api"
	client, err = root.newClient()
	if err != nil {
		t.Fatal(err)
	}
	if client.WebSocketSignalingURL != "wss://hub.example/api/ws" {
		t.Fatalf("derived WSS signaling URL = %q", client.WebSocketSignalingURL)
	}
}

func TestInsecureAllowsSelfSignedHubAndParsesFlag(t *testing.T) {
	t.Setenv("CLOUDPING_JWT_TOKEN", "test-static-token")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sources" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer server.Close()
	secureClient, err := (&TaskCLICmd{HubURL: server.URL}).newClient()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secureClient.Sources(context.Background()); err == nil {
		t.Fatal("system CA verification unexpectedly trusted a self-signed hub")
	}
	insecureRoot := &TaskCLICmd{HubURL: server.URL, Insecure: true}
	insecureClient, err := insecureRoot.newClient()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := insecureClient.Sources(context.Background()); err != nil {
		t.Fatalf("explicit insecure test mode failed: %v", err)
	}
	var parsed TaskCLICmd
	parser, err := kong.New(&parsed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "--insecure", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if !parsed.Insecure {
		t.Fatal("--insecure was not parsed")
	}
}

func TestTaskCLIAuthFlagsDefaultEnvironmentAndExplicitValues(t *testing.T) {
	t.Setenv("CLOUDPING_AUTH_FLOW", "")
	t.Setenv("CLOUDPING_ORIGIN_DOMAIN", "")
	var root TaskCLICmd
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if root.resolvedAuthFlow() != "pkce" || root.resolvedOriginDomain() != "https://ping2.sh" || root.AuthTimeout != 5*time.Minute {
		t.Fatalf("auth defaults: flow=%q origin=%q timeout=%s", root.resolvedAuthFlow(), root.resolvedOriginDomain(), root.AuthTimeout)
	}

	t.Setenv("CLOUDPING_AUTH_FLOW", "device")
	t.Setenv("CLOUDPING_ORIGIN_DOMAIN", "http://localhost:8082")
	root = TaskCLICmd{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if root.AuthFlow != "device" || root.OriginDomain != "http://localhost:8082" {
		t.Fatalf("auth environment: flow=%q origin=%q", root.AuthFlow, root.OriginDomain)
	}

	root = TaskCLICmd{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"ping", "--auth-flow=pkce", "--origin-domain=https://hub.example", "--auth-timeout=45s", "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if root.AuthFlow != "pkce" || root.OriginDomain != "https://hub.example" || root.AuthTimeout != 45*time.Second {
		t.Fatalf("explicit auth flags: flow=%q origin=%q timeout=%s", root.AuthFlow, root.OriginDomain, root.AuthTimeout)
	}
}

func TestTaskCLIStaticTokenBypassesInteractiveAuthAndCache(t *testing.T) {
	configHome := t.TempDir() + "/config"
	t.Setenv("HOME", configHome)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("CLOUDPING_JWT_TOKEN", "static-test-token")
	var requests atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.URL.Path != "/api/v1/sources" {
			t.Errorf("static token unexpectedly reached %s", request.URL.Path)
			http.NotFound(w, request)
			return
		}
		if request.Header.Get("Authorization") != "Bearer static-test-token" {
			t.Errorf("Authorization header = %q", request.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer hub.Close()
	root := &TaskCLICmd{
		HubURL: hub.URL, OriginDomain: "://not-an-origin", AuthFlow: "invalid-but-unused", AuthTimeout: -time.Second,
		configureAuthResolver: func(*authFlowResolver) { t.Error("static token constructed an interactive resolver") },
	}
	client, err := root.newClientWithContext(context.Background(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Sources(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d", requests.Load())
	}
	entries, err := os.ReadDir(configHome)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("static token touched credential cache: %v", entries)
	}
}

func TestTaskCLIEmptyTokenUsesExplicitDeviceFlow(t *testing.T) {
	t.Setenv("CLOUDPING_JWT_TOKEN", "")
	var deviceRequests atomic.Int32
	var pkceRequests atomic.Int32
	authorizationHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/oauth/device_authorization":
			deviceRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"device_code":"cli-device-code","user_code":"CLI-CODE","verification_uri":"https://hub.example/verify","expires_in":60}`))
		case "/api/oauth/token":
			deviceRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"interactive-device-token","token_type":"Bearer","expires_in":120,"scope":"cloudping"}`))
		case "/api/oauth/authorize":
			pkceRequests.Add(1)
			http.Error(w, "unexpected PKCE", http.StatusBadRequest)
		default:
			http.NotFound(w, request)
		}
	}))
	defer authorizationHub.Close()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer interactive-device-token" {
			t.Errorf("Authorization header = %q", request.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer hub.Close()
	var output bytes.Buffer
	root := &TaskCLICmd{HubURL: hub.URL, OriginDomain: authorizationHub.URL, AuthFlow: "device", AuthTimeout: time.Second}
	root.configureAuthResolver = func(resolver *authFlowResolver) {
		resolver.disableCache = true
		resolver.openBrowser = func(context.Context, string) error { return nil }
	}
	client, err := root.newClientWithContext(context.Background(), &output)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Sources(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deviceRequests.Load() != 2 || pkceRequests.Load() != 0 {
		t.Fatalf("device requests = %d, PKCE requests = %d", deviceRequests.Load(), pkceRequests.Load())
	}
	if !strings.Contains(output.String(), "CLI-CODE") || strings.Contains(output.String(), "cli-device-code") {
		t.Fatalf("device output = %q", output.String())
	}
}

func TestTaskBatchRunnerEmptyTokenSkipsInteractiveAuth(t *testing.T) {
	t.Setenv("CLOUDPING_JWT_TOKEN", "")
	var requests atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.URL.Path != "/api/v1/sources" {
			t.Errorf("batch request path = %q", request.URL.Path)
			http.NotFound(w, request)
			return
		}
		if authorization := request.Header.Get("Authorization"); authorization != "" {
			t.Errorf("batch Authorization header = %q, want empty", authorization)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer hub.Close()
	root := TaskCLICmd{HubURL: hub.URL}
	root.configureAuthResolver = func(resolver *authFlowResolver) {
		t.Error("batch runner constructed an interactive resolver")
		resolver.disableCache = true
		resolver.random = strings.NewReader("")
	}
	runner := &TaskBatchRunner{Root: root}
	if err := runner.Run(context.Background(), BatchCommandSources, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("batch Hub requests = %d", requests.Load())
	}
	if root.disableInteractiveAuth {
		t.Fatal("batch runner mutated the caller's root configuration")
	}
}

func TestPingCountZeroCreatesContinuousTask(t *testing.T) {
	client := &fakeTaskAPIClient{}
	var output bytes.Buffer
	if err := continuousPingCommand().RunWithClient(context.Background(), client, &output); err != nil {
		t.Fatal(err)
	}
	if client.spec.Count != -1 || client.created.Plan.Effective.Count != -1 {
		t.Fatalf("spec count=%d effective=%d, want -1", client.spec.Count, client.created.Plan.Effective.Count)
	}
	if client.cancelledID != "" {
		t.Fatalf("normally completed subscription unexpectedly cancelled %q", client.cancelledID)
	}
}

func TestKongRouteAliasesUseTracerouteDefaults(t *testing.T) {
	for _, command := range []string{"traceroute", "trace", "mtr"} {
		t.Run(command, func(t *testing.T) {
			var root TaskCLICmd
			parser, err := kong.New(&root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parser.Parse([]string{command, "192.0.2.1"}); err != nil {
				t.Fatal(err)
			}
			if got := root.Trace.Count; got != 1 {
				t.Fatalf("count = %d, want traceroute default 1", got)
			}
		})
	}
}

func TestProbeCommandsMapZeroToContinuousTask(t *testing.T) {
	probe := probeFlags{Transport: taskclient.TransportNDJSON, Interval: time.Millisecond, Timeout: 100 * time.Millisecond}
	tests := []struct {
		name string
		run  func(context.Context, TaskAPIClient) error
	}{
		{name: "ping", run: func(ctx context.Context, client TaskAPIClient) error {
			return (&TaskPingCmd{Probe: probe, Count: 0, Target: "192.0.2.1"}).RunWithClient(ctx, client, &bytes.Buffer{})
		}},
		{name: "traceroute", run: func(ctx context.Context, client TaskAPIClient) error {
			return (&TaskTraceCmd{Probe: probe, Count: 0, Target: "192.0.2.1"}).RunWithClient(ctx, client, &bytes.Buffer{})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeTaskAPIClient{}
			if err := test.run(context.Background(), client); err != nil {
				t.Fatal(err)
			}
			if client.spec.Count != -1 || client.created.Plan.Effective.Count != -1 {
				t.Fatalf("spec count=%d effective=%d, want -1", client.spec.Count, client.created.Plan.Effective.Count)
			}
		})
	}
}

func TestProbeCommandsRejectNegativeCLICount(t *testing.T) {
	probe := probeFlags{Transport: taskclient.TransportNDJSON, Interval: time.Millisecond, Timeout: 100 * time.Millisecond}
	tests := []struct {
		name string
		run  func(context.Context, TaskAPIClient) error
	}{
		{name: "ping", run: func(ctx context.Context, client TaskAPIClient) error {
			return (&TaskPingCmd{Probe: probe, Count: -1, Target: "192.0.2.1"}).RunWithClient(ctx, client, &bytes.Buffer{})
		}},
		{name: "traceroute", run: func(ctx context.Context, client TaskAPIClient) error {
			return (&TaskTraceCmd{Probe: probe, Count: -1, Target: "192.0.2.1"}).RunWithClient(ctx, client, &bytes.Buffer{})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := test.run(context.Background(), &fakeTaskAPIClient{}); err == nil || !strings.Contains(err.Error(), "non-negative") {
				t.Fatalf("negative count error = %v", err)
			}
		})
	}
}

func TestInterruptedPingCancelsTaskAndPrintsStatistics(t *testing.T) {
	client := &fakeTaskAPIClient{}
	ctx, cancel := context.WithCancel(context.Background())
	client.subscribe = func(ctx context.Context, _ taskclient.Transport, handle func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
		if err := handle(rendererProbe(t, client.created, "probe.icmp.result.v1", 1, 1, 0, "ok", 1250000)); err != nil {
			return taskclient.SubscribeReport{}, err
		}
		payload, err := json.Marshal(task.StateChangePayload{FromState: task.StatusRunning, ToState: task.StatusCancelled, Revision: 3})
		if err != nil {
			return taskclient.SubscribeReport{}, err
		}
		event := task.TaskEvent{TaskID: client.created.TaskID, Category: task.CategoryTask, Type: "task.state_changed.v1", Payload: payload}
		if err := handle(task.StreamMessage{TaskID: client.created.TaskID, Event: &event}); err != nil {
			return taskclient.SubscribeReport{}, err
		}
		cancel()
		<-ctx.Done()
		return taskclient.SubscribeReport{}, nil
	}
	var output bytes.Buffer
	if err := continuousPingCommand().RunWithClient(ctx, client, &output); err != nil {
		t.Fatal(err)
	}
	if client.cancelledID != client.created.TaskID {
		t.Fatalf("cancelled task=%q, want %q", client.cancelledID, client.created.TaskID)
	}
	text := output.String()
	if !strings.Contains(text, "1 packets transmitted, 1 received, 0.0% packet loss") || strings.Contains(text, "task cancelled") {
		t.Fatalf("interrupted output = %s", text)
	}
}
