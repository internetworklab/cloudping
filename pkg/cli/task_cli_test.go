package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

type fakeTaskAPIClient struct {
	created     task.Task
	spec        task.Spec
	cancelledID string
	subscribe   func(context.Context, taskclient.Transport, func(task.StreamMessage) error) (taskclient.SubscribeReport, error)
}

func (c *fakeTaskAPIClient) Sources(context.Context) ([]source.Info, error) {
	return []source.Info{{NodeName: "S1", Capabilities: []string{"ping"}}}, nil
}

func (c *fakeTaskAPIClient) CreateTask(_ context.Context, kind task.Kind, spec task.Spec) (task.Task, error) {
	c.spec = spec
	created, err := task.NewTask("fake-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, spec, nil, time.Now())
	c.created = created
	return created, err
}

func (c *fakeTaskAPIClient) CancelTask(_ context.Context, taskID string) error {
	c.cancelledID = taskID
	return nil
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
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sources" {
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

func TestKongRouteCommandsUseSharedContinuousCountConvention(t *testing.T) {
	for _, test := range []struct {
		name      string
		args      []string
		wantCount func(TaskCLICmd) int
	}{
		{name: "traceroute finite default", args: []string{"traceroute", "192.0.2.1"}, wantCount: func(cmd TaskCLICmd) int { return cmd.Trace.Count }},
		{name: "mtr continuous default", args: []string{"mtr", "192.0.2.1"}, wantCount: func(cmd TaskCLICmd) int { return cmd.MTR.Count }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var root TaskCLICmd
			parser, err := kong.New(&root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parser.Parse(test.args); err != nil {
				t.Fatal(err)
			}
			want := 1
			if test.name == "mtr continuous default" {
				want = 0
			}
			if got := test.wantCount(root); got != want {
				t.Fatalf("count = %d, want %d", got, want)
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
		{name: "mtr", run: func(ctx context.Context, client TaskAPIClient) error {
			return (&TaskMTRCmd{Probe: probe, Count: 0, Target: "192.0.2.1"}).RunWithClient(ctx, client, &bytes.Buffer{})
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
		{name: "mtr", run: func(ctx context.Context, client TaskAPIClient) error {
			return (&TaskMTRCmd{Probe: probe, Count: -1, Target: "192.0.2.1"}).RunWithClient(ctx, client, &bytes.Buffer{})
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
