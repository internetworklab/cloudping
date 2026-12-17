package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	quicGo "github.com/quic-go/quic-go"
)

func newTaskCLIClient(t *testing.T, environment *testEnvironment, httpClient *http.Client) *taskclient.Client {
	t.Helper()
	client, err := taskclient.New(environment.server.URL, "test-token", httpClient)
	if err != nil {
		t.Fatal(err)
	}
	client.WebRTCAPI = loopbackWebRTCAPI()
	client.QUICServerAddress = environment.quicAddress
	client.InsecureSkipVerify = true
	client.SignalingTimeout = 5 * time.Second
	return client
}

func configureProbe(cmd *pkgcli.TaskPingCmd, transport taskclient.Transport) {
	cmd.Probe.Source = []string{"mock-source"}
	cmd.Probe.Transport = transport
	cmd.Probe.Interval = time.Millisecond
	cmd.Probe.Timeout = 100 * time.Millisecond
	cmd.Count = 2
	cmd.Target = "192.0.2.1"
}

type cancelOnMatchWriter struct {
	bytes.Buffer
	match  []byte
	cancel context.CancelFunc
	once   sync.Once
}

func (w *cancelOnMatchWriter) Write(data []byte) (int, error) {
	n, err := w.Buffer.Write(data)
	if bytes.Contains(data, w.match) {
		w.once.Do(w.cancel)
	}
	return n, err
}

func assertPersistedCLIResults(t *testing.T, environment *testEnvironment, wantTasks int) {
	t.Helper()
	page, err := environment.store.ListTasks(context.Background(), task.TaskQuery{OwnerID: "subject:owner", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != wantTasks {
		t.Fatalf("persisted Tasks = %d, want %d", len(page.Items), wantTasks)
	}
	for _, stored := range page.Items {
		if stored.Status != task.StatusCompleted || stored.LastEventSeq < 3 {
			t.Fatalf("CLI Task did not complete with events: %+v", stored)
		}
		events, err := environment.store.ReadEvents(context.Background(), task.EventQuery{TaskID: stored.TaskID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(events.Items)) != stored.LastEventSeq {
			t.Fatalf("Task %s events=%d watermark=%d", stored.TaskID, len(events.Items), stored.LastEventSeq)
		}
		for index, event := range events.Items {
			if event.StreamSeq != int64(index+1) || event.EventID != task.EventID(stored.TaskID, int64(index+1)) {
				t.Fatalf("Task %s non-contiguous event %+v", stored.TaskID, event)
			}
		}
	}
}

func TestTaskCLIOverWebRTCAndNDJSONWithMongoDB(t *testing.T) {
	for _, transport := range []taskclient.Transport{taskclient.TransportWebRTC, taskclient.TransportNDJSON} {
		t.Run(string(transport), func(t *testing.T) {
			environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{mockTasks: true})
			client := newTaskCLIClient(t, environment, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var sourcesOutput bytes.Buffer
			if err := (&pkgcli.SourcesListCmd{}).RunWithClient(ctx, client, &sourcesOutput); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(sourcesOutput.String(), "mock-source") || !strings.Contains(sourcesOutput.String(), "ping,udp") {
				t.Fatalf("sources output = %s", sourcesOutput.String())
			}
			var pingOutput bytes.Buffer
			ping := &pkgcli.TaskPingCmd{}
			configureProbe(ping, transport)
			if err := ping.RunWithClient(ctx, client, &pingOutput); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(pingOutput.String(), "2 packets transmitted, 2 received, 0.0% packet loss") || !strings.Contains(pingOutput.String(), "round-trip min/avg/max/stddev") {
				t.Fatalf("Ping output = %s", pingOutput.String())
			}
			var traceOutput bytes.Buffer
			trace := &pkgcli.TaskTraceCmd{Count: 1, FirstTTL: 1, MaxHops: 3, Target: "192.0.2.1"}
			trace.Probe.Source = []string{"mock-source"}
			trace.Probe.Transport = transport
			trace.Probe.Interval = time.Millisecond
			trace.Probe.Timeout = 100 * time.Millisecond
			if err := trace.RunWithClient(ctx, client, &traceOutput); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(traceOutput.String(), "traceroute to 192.0.2.1 from mock-source, 3 hops max") || !strings.Contains(traceOutput.String(), "hop-1.mock.invalid") {
				t.Fatalf("traceroute output = %s", traceOutput.String())
			}
			var repeatedTraceOutput bytes.Buffer
			repeatedTrace := &pkgcli.TaskTraceCmd{Count: 2, FirstTTL: 1, MaxHops: 3, Target: "192.0.2.1"}
			repeatedTrace.Probe.Source = []string{"mock-source"}
			repeatedTrace.Probe.Transport = transport
			repeatedTrace.Probe.Interval = time.Millisecond
			repeatedTrace.Probe.Timeout = 100 * time.Millisecond
			if err := repeatedTrace.RunWithClient(ctx, client, &repeatedTraceOutput); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(repeatedTraceOutput.String(), "traceroute to 192.0.2.1 from mock-source") || !strings.Contains(repeatedTraceOutput.String(), "Stats (Rx/Tx/Loss)") {
				t.Fatalf("repeated traceroute output = %s", repeatedTraceOutput.String())
			}
			assertPersistedCLIResults(t, environment, 3)
		})
	}
}

func TestTaskCLIWebRTCOverWSSSignaling(t *testing.T) {
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{mockTasks: true})
	client := newTaskCLIClient(t, environment, nil)
	client.SignalingTransport = taskclient.SignalingTransportWSS
	client.WebSocketSignalingURL = environment.webSocketURL
	client.QUICDial = func(context.Context, string, *tls.Config) (*quicGo.Conn, error) {
		t.Fatal("WSS signaling unexpectedly dialed QUIC")
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var output bytes.Buffer
	ping := &pkgcli.TaskPingCmd{}
	configureProbe(ping, taskclient.TransportWebRTC)
	ping.Count = 1
	if err := ping.RunWithClient(ctx, client, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "1 packets transmitted, 1 received, 0.0% packet loss") {
		t.Fatalf("WSS signaling output = %s", output.String())
	}
	assertPersistedCLIResults(t, environment, 1)
}

func TestTaskCLIContinuousPingCanBeInterrupted(t *testing.T) {
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{mockTasks: true})
	client := newTaskCLIClient(t, environment, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	output := &cancelOnMatchWriter{match: []byte("bytes from"), cancel: cancel}
	ping := &pkgcli.TaskPingCmd{}
	configureProbe(ping, taskclient.TransportNDJSON)
	ping.Count = 0
	if err := ping.RunWithClient(ctx, client, output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "ping statistics") || !strings.Contains(output.String(), "packet loss") || strings.Contains(output.String(), "task cancelled") {
		t.Fatalf("interrupted continuous Ping output = %s", output.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		page, err := environment.store.ListTasks(context.Background(), task.TaskQuery{OwnerID: "subject:owner", Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) == 1 && page.Items[0].Status == task.StatusCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("continuous tasks after interruption = %+v", page.Items)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTaskCLIContinuousTraceCanBeInterrupted(t *testing.T) {
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{mockTasks: true})
	client := newTaskCLIClient(t, environment, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)
	var output bytes.Buffer
	trace := &pkgcli.TaskTraceCmd{Count: 0, FirstTTL: 1, MaxHops: 3, Target: "192.0.2.1"}
	trace.Probe.Source = []string{"mock-source"}
	trace.Probe.Transport = taskclient.TransportNDJSON
	trace.Probe.Interval = time.Millisecond
	trace.Probe.Timeout = 100 * time.Millisecond
	if err := trace.RunWithClient(ctx, client, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "traceroute to 192.0.2.1 from mock-source") || !strings.Contains(output.String(), "Stats (Rx/Tx/Loss)") {
		t.Fatalf("interrupted continuous traceroute output = %s", output.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		page, err := environment.store.ListTasks(context.Background(), task.TaskQuery{OwnerID: "subject:owner", Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) == 1 && page.Items[0].Status == task.StatusCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("continuous traceroute after interruption = %+v", page.Items)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type failRTCDialer struct {
	requests atomic.Int32
}

func (dialer *failRTCDialer) dial(_ context.Context, _ string, _ *tls.Config) (*quicGo.Conn, error) {
	dialer.requests.Add(1)
	return nil, context.DeadlineExceeded
}

func TestTaskCLIAutoFallsBackWithoutRecreatingMongoTask(t *testing.T) {
	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{mockTasks: true})
	dialer := &failRTCDialer{}
	client := newTaskCLIClient(t, environment, nil)
	client.QUICDial = dialer.dial
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var output bytes.Buffer
	ping := &pkgcli.TaskPingCmd{}
	configureProbe(ping, taskclient.TransportAuto)
	ping.Count = 1
	if err := ping.RunWithClient(ctx, client, &output); err != nil {
		t.Fatal(err)
	}
	if dialer.requests.Load() != 1 {
		t.Fatalf("RTC attempts = %d", dialer.requests.Load())
	}
	if !strings.Contains(output.String(), "1 packets transmitted, 1 received, 0.0% packet loss") {
		t.Fatalf("fallback output = %s", output.String())
	}
	assertPersistedCLIResults(t, environment, 1)
}
