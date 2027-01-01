package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/gopacket/layers"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/mcpserver"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	"github.com/internetworklab/cloudping/pkg/tcping"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	tcpE2ESource    = "agent-tcp-e2e"
	tcpE2EEventType = "probe.tcp.result.v1"
)

type tcpE2EScript struct {
	target     string
	count      int
	events     []pinger.PingEvent
	continuous bool
	started    chan struct{}
	cancelled  chan struct{}
}

// tcpE2ERunner is a programmable production-backhaul ProbeRunner. It exercises
// the real agent protocol without requiring raw sockets on the test host.
type tcpE2ERunner struct {
	t        *testing.T
	scripts  map[string]*tcpE2EScript
	requests atomic.Int32
	failures atomic.Int32
}

func newTCPE2ERunner(t *testing.T, scripts ...*tcpE2EScript) *tcpE2ERunner {
	t.Helper()
	runner := &tcpE2ERunner{t: t, scripts: make(map[string]*tcpE2EScript, len(scripts))}
	for _, script := range scripts {
		runner.scripts[script.target] = script
	}
	return runner
}

func (runner *tcpE2ERunner) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	runner.requests.Add(1)
	output := make(chan pinger.PingEvent, 8)
	fail := func(message string) {
		runner.failures.Add(1)
		runner.t.Errorf("%s; request = %+v", message, request)
		close(output)
	}
	if request == nil || len(request.From) != 1 || request.From[0] != tcpE2ESource || len(request.Targets) != 1 {
		fail("invalid TCP backhaul request")
		return output
	}
	script := runner.scripts[request.Targets[0]]
	if script == nil {
		fail("unexpected TCP target")
		return output
	}
	validCount := request.TotalPkts != nil && *request.TotalPkts == script.count
	if script.continuous {
		validCount = request.TotalPkts == nil
	}
	if !validCount || request.IntvMilliseconds != 1 || request.PktTimeoutMilliseconds != 100 ||
		request.TTL == nil || request.TTL.String() != "64" ||
		request.L4PacketType == nil || *request.L4PacketType != pinger.L4ProtoTCP {
		fail("TCP backhaul request does not match its script")
		return output
	}
	for _, event := range script.events {
		output <- event
	}
	if !script.continuous {
		close(output)
		return output
	}
	close(script.started)
	go func() {
		<-ctx.Done()
		close(script.cancelled)
		close(output)
	}()
	return output
}

func (runner *tcpE2ERunner) assert(t *testing.T, wantRequests int32) {
	t.Helper()
	if got := runner.requests.Load(); got != wantRequests {
		t.Errorf("TCP agent requests = %d, want %d", got, wantRequests)
	}
	if got := runner.failures.Load(); got != 0 {
		t.Errorf("TCP agent request validation failures = %d", got)
	}
}

func newTCPE2EEnvironment(t *testing.T, ctx context.Context, runner backhaul.ProbeRunner) *testEnvironment {
	t.Helper()
	config := backhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}
	agent, offer, err := backhaul.NewAgent(ctx, config, tcpE2ESource, runner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	peer, answer, err := backhaul.NewHub(config).Answer(ctx, *offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, agent, peer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, peer, agent.AddCandidate) }()
	if err := peer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}

	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registry.OpenConnection(tcpE2ESource)
	if err := registry.Register(tcpE2ESource, nodereg.RegisterPayload{NodeName: tcpE2ESource}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes(tcpE2ESource, &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: tcpE2ESource, nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeySupportTCP: "true", nodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion,
		nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachBackhaul(tcpE2ESource, peer); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.CloseConnection(tcpE2ESource) })
	return newTestEnvironmentWithOptions(t, testEnvironmentOptions{agentRegistry: registry})
}

func tcpE2EReceipt(t *testing.T, target string, sequence int) *tcping.TCPSYNSentReceipt {
	t.Helper()
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return &tcping.TCPSYNSentReceipt{
		Seq: sequence - 1, SrcIP: net.ParseIP("198.51.100.2"), SrcPort: 12000 + sequence,
		Request: &tcping.TCPSYNRequest{DstIP: net.ParseIP(host), DstPort: port, Timeout: 100 * time.Millisecond},
		SentAt:  time.Date(2027, 1, 1, 0, 0, sequence, 0, time.UTC), SentTTL: 64,
	}
}

func tcpE2EReceivedEvent(t *testing.T, target string, sequence int, rtt time.Duration) pinger.PingEvent {
	t.Helper()
	details := tcpE2EReceipt(t, target, sequence)
	details.ReceivedAt = details.SentAt.Add(rtt)
	details.RTT = rtt
	mss, headerLen := 1460, 24
	details.ReceivedPkt = &tcping.PacketInfo{
		SrcIP: details.Request.DstIP, DstIP: details.SrcIP, TTL: 57, Size: 60,
		TCP: &layers.TCP{
			SrcPort: layers.TCPPort(details.Request.DstPort), DstPort: layers.TCPPort(details.SrcPort),
			SYN: true, ACK: true, RST: false,
		},
		MSS: &mss, TCPHeaderLen: &headerLen, PeerRDNS: []string{"tcp-e2e.example"},
	}
	return pinger.PingEvent{Data: tcping.TrackerEvent{Type: tcping.TrackerEVReceived, Details: details}}
}

func tcpE2ETimeoutEvent(t *testing.T, target string, sequence int) pinger.PingEvent {
	t.Helper()
	return pinger.PingEvent{Data: tcping.TrackerEvent{Type: tcping.TrackerEVTimeout, Details: tcpE2EReceipt(t, target, sequence)}}
}

func createTCPE2ETask(t *testing.T, ctx context.Context, environment *testEnvironment, target string, count int) task.Task {
	t.Helper()
	body, err := json.Marshal(taskapi.CreateTaskRequest{
		Kind: task.KindPing,
		Spec: task.Spec{
			Sources: []task.SourceSpec{{NodeName: tcpE2ESource}}, Targets: []task.TargetSpec{{Kind: "host", Input: target}},
			L4PacketType: "tcp", Count: count, IntervalMS: 1, PacketTimeoutMS: 100,
		},
		Client: &task.Client{Name: "tcp-e2e-http"},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, environment.server.URL+"/api/v1/tasks", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", fmt.Sprintf("tcp-e2e-%d", time.Now().UnixNano()))
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		var problem map[string]any
		_ = json.NewDecoder(response.Body).Decode(&problem)
		t.Fatalf("create TCP Task = %d: %+v", response.StatusCode, problem)
	}
	var created task.Task
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	return created
}

func waitTCPE2ETask(t *testing.T, ctx context.Context, environment *testEnvironment, taskID string, ready func(task.Task) bool) task.Task {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	var stored task.Task
	for {
		var err error
		stored, err = environment.store.GetTask(ctx, taskID, "subject:owner")
		if err != nil {
			t.Fatal(err)
		}
		if ready(stored) {
			return stored
		}
		select {
		case <-ctx.Done():
			t.Fatalf("TCP Task did not reach the expected state: %+v; %v", stored, ctx.Err())
		case <-ticker.C:
		}
	}
}

func readTCPE2EEvents(t *testing.T, ctx context.Context, environment *testEnvironment, taskID string) []task.TaskEvent {
	t.Helper()
	page, err := environment.store.ReadEvents(ctx, task.EventQuery{TaskID: taskID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func assertTCPE2EEventLog(t *testing.T, stored task.Task, events []task.TaskEvent) {
	t.Helper()
	if int64(len(events)) != stored.LastEventSeq {
		t.Fatalf("TCP Task events = %d, watermark = %d", len(events), stored.LastEventSeq)
	}
	for index, event := range events {
		wantSeq := int64(index + 1)
		if event.StreamSeq != wantSeq || event.EventID != task.EventID(stored.TaskID, wantSeq) {
			t.Fatalf("non-contiguous TCP event at %d: %+v", index, event)
		}
	}
}

func tcpE2EHostPort(t *testing.T, target string) (string, int) {
	t.Helper()
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func assertTCPE2EProbes(t *testing.T, events []task.TaskEvent, target string, outcomes []string) {
	t.Helper()
	probes := make([]task.TaskEvent, 0, len(events))
	for _, event := range events {
		if event.Category == task.CategoryProbe {
			probes = append(probes, event)
		}
	}
	if len(probes) != len(outcomes) {
		t.Fatalf("TCP probe events = %d, want %d: %+v", len(probes), len(outcomes), probes)
	}
	host, port := tcpE2EHostPort(t, target)
	for index, event := range probes {
		if event.Type != tcpE2EEventType || !event.MatrixEligible || event.Source == nil || event.Source.SourceID != tcpE2ESource ||
			event.Target == nil || event.Target.Input != target || event.Cell == nil || event.Cell.SampleSeq != int64(index+1) ||
			event.Operation == nil || !event.Operation.Final || event.Operation.ObservationSeq != 0 || event.Outcome == nil {
			t.Fatalf("TCP probe %d has invalid Task semantics: %+v", index, event)
		}
		var payload task.ProbePayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ProtocolSeq != int64(index+1) || payload.ResolvedIP != host || payload.SentTTL != 64 || payload.Duplicate {
			t.Fatalf("TCP probe %d payload = %+v", index, payload)
		}
		if event.Outcome.Status != outcomes[index] {
			t.Fatalf("TCP probe %d outcome = %q, want %q", index, event.Outcome.Status, outcomes[index])
		}
		if outcomes[index] == "timeout" {
			if event.Outcome.RTTMS != nil || event.Error == nil || event.Error.Code != "reply_timeout" ||
				len(payload.RTTNS) != 0 || len(payload.Replies) != 0 {
				t.Fatalf("TCP timeout %d lost its semantics: event=%+v payload=%+v", index, event, payload)
			}
			continue
		}
		if event.Outcome.RTTMS == nil || len(payload.RTTNS) != 1 || payload.RTTNS[0] <= 0 ||
			*event.Outcome.RTTMS != float64(payload.RTTNS[0])/1e6 || len(payload.Replies) != 1 {
			t.Fatalf("TCP success %d lost RTT/reply evidence: event=%+v payload=%+v", index, event, payload)
		}
		reply := payload.Replies[0]
		if reply.Peer != host || reply.PeerPort != port || reply.MSS == nil || *reply.MSS != 1460 ||
			reply.TCPHeaderLen == nil || *reply.TCPHeaderLen != 24 || !reply.TCPSYN || !reply.TCPACK || reply.TCPRST ||
			reply.IPProto != 6 || !reply.LastHop || reply.ReceivedTTL != 57 || reply.Size != 60 {
			t.Fatalf("TCP reply %d = %+v", index, reply)
		}
	}
}

func assertTCPE2ENDJSON(t *testing.T, ctx context.Context, environment *testEnvironment, stored task.Task) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		environment.server.URL+"/api/v1/tasks/"+stored.TaskID+"/events/stream?follow=false", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("TCP NDJSON status = %d", response.StatusCode)
	}
	var messages []task.StreamMessage
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		message, err := task.DecodeStreamMessage(scanner.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(messages) != int(stored.LastEventSeq)+2 || messages[0].MessageType != "stream.ready.v1" ||
		messages[len(messages)-1].MessageType != "stream.end.v1" {
		t.Fatalf("finite TCP NDJSON framing = %+v", messages)
	}
	ready := messages[0]
	if ready.NextStreamSeq == nil || *ready.NextStreamSeq != 1 || ready.LatestStreamSeq == nil || *ready.LatestStreamSeq != stored.LastEventSeq {
		t.Fatalf("TCP NDJSON ready = %+v", ready)
	}
	for index := 0; index < int(stored.LastEventSeq); index++ {
		message := messages[index+1]
		if message.MessageType != "event.v1" || message.Event == nil || message.Event.StreamSeq != int64(index+1) {
			t.Fatalf("TCP NDJSON event %d = %+v", index, message)
		}
	}
}

func assertTCPE2EKeyframe(t *testing.T, ctx context.Context, environment *testEnvironment, stored task.Task, wantSample int64) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		environment.server.URL+"/api/v1/tasks/"+stored.TaskID+"/keyframe?as_of_stream_seq="+strconv.FormatInt(stored.LastEventSeq, 10), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("TCP Keyframe status = %d", response.StatusCode)
	}
	var frame task.Keyframe
	if err := json.NewDecoder(response.Body).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if frame.TaskID != stored.TaskID || frame.AsOfStreamSeq != stored.LastEventSeq || !frame.HistoryComplete ||
		!frame.Coverage.Complete || frame.Coverage.ExpectedCells != 1 || frame.Coverage.PresentCells != 1 || len(frame.Cells) != 1 {
		t.Fatalf("TCP matrix Keyframe = %+v", frame)
	}
	event := frame.Cells[0].Event
	if event.Type != tcpE2EEventType || !event.MatrixEligible || event.Cell == nil || event.Cell.SampleSeq != wantSample ||
		event.Outcome == nil || event.Outcome.Status != "ok" {
		t.Fatalf("TCP matrix Keyframe cell = %+v", frame.Cells[0])
	}
}

func assertTCPE2ECapabilities(t *testing.T, ctx context.Context, environment *testEnvironment) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, environment.server.URL+"/api/v1/sources", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("TCP Sources status = %d", response.StatusCode)
	}
	var page source.Page
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].NodeName != tcpE2ESource ||
		!slices.Contains(page.Items[0].Capabilities, "ping") || !slices.Contains(page.Items[0].Capabilities, "tcp") {
		t.Fatalf("TCP Source capabilities = %+v", page.Items)
	}
}

func TestTCPPingHTTPEventsAndKeyframe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target := "192.0.2.10:443"
	runner := newTCPE2ERunner(t, &tcpE2EScript{target: target, count: 3, events: []pinger.PingEvent{
		tcpE2EReceivedEvent(t, target, 1, 1250*time.Microsecond),
		tcpE2ETimeoutEvent(t, target, 2),
		tcpE2EReceivedEvent(t, target, 3, 2500*time.Microsecond),
	}})
	environment := newTCPE2EEnvironment(t, ctx, runner)
	assertTCPE2ECapabilities(t, ctx, environment)
	created := createTCPE2ETask(t, ctx, environment, target, 3)
	if created.Kind != task.KindPing || created.Spec.L4PacketType != "tcp" || created.Plan.Effective.L4PacketType != "tcp" ||
		len(created.Spec.Targets) != 1 || created.Spec.Targets[0].Kind != "host" || created.Spec.Targets[0].Input != target {
		t.Fatalf("created unified TCP Ping = %+v", created)
	}
	stored := waitTCPE2ETask(t, ctx, environment, created.TaskID, func(current task.Task) bool { return current.Status.Terminal() })
	if stored.Status != task.StatusCompleted || stored.LastEventSeq != 5 {
		t.Fatalf("finite TCP Task = %+v", stored)
	}
	events := readTCPE2EEvents(t, ctx, environment, stored.TaskID)
	assertTCPE2EEventLog(t, stored, events)
	assertTCPE2EProbes(t, events, target, []string{"ok", "timeout", "ok"})
	assertTCPE2ENDJSON(t, ctx, environment, stored)
	assertTCPE2EKeyframe(t, ctx, environment, stored, 3)
	runner.assert(t, 1)
}

func TestTCPPingCLIOverWebRTCAndNDJSON(t *testing.T) {
	for _, transport := range []taskclient.Transport{taskclient.TransportWebRTC, taskclient.TransportNDJSON} {
		t.Run(string(transport), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			target := "192.0.2.20:8443"
			runner := newTCPE2ERunner(t, &tcpE2EScript{target: target, count: 2, events: []pinger.PingEvent{
				tcpE2EReceivedEvent(t, target, 1, 1250*time.Microsecond), tcpE2ETimeoutEvent(t, target, 2),
			}})
			environment := newTCPE2EEnvironment(t, ctx, runner)
			client := newTaskCLIClient(t, environment, nil)
			ping := &pkgcli.TaskPingCmd{TCP: true}
			configureProbe(ping, transport)
			ping.Target = target
			ping.Probe.Source = []string{tcpE2ESource}
			var output bytes.Buffer
			if err := ping.RunWithClient(ctx, client, &output); err != nil {
				t.Fatal(err)
			}
			text := output.String()
			for _, expected := range []string{
				"TCP PING " + target + " from " + tcpE2ESource,
				"tcp_seq=1", "port=8443", "mss=1460", "tcp_header_len=24", "time=1.250 ms",
				"Request timeout for tcp_seq=2", "2 packets transmitted, 1 received, 50.0% packet loss",
				"round-trip min/avg/max/stddev = 1.250/1.250/1.250/0.000 ms",
			} {
				if !strings.Contains(text, expected) {
					t.Errorf("%s TCP CLI output missing %q:\n%s", transport, expected, text)
				}
			}
			if strings.Contains(text, "icmp_seq") {
				t.Errorf("TCP CLI used ICMP sequence labels:\n%s", text)
			}
			assertPersistedCLIResults(t, environment, 1)
			page, err := environment.store.ListTasks(ctx, task.TaskQuery{OwnerID: "subject:owner", Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			stored := page.Items[0]
			if stored.Kind != task.KindPing || stored.Spec.L4PacketType != "tcp" || stored.Plan.Effective.L4PacketType != "tcp" {
				t.Fatalf("CLI created non-TCP Task = %+v", stored)
			}
			events := readTCPE2EEvents(t, ctx, environment, stored.TaskID)
			assertTCPE2EEventLog(t, stored, events)
			assertTCPE2EProbes(t, events, target, []string{"ok", "timeout"})
			runner.assert(t, 1)
		})
	}
}

func TestTCPPingMCPReturnsAndPersistsCompleteTask(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target := "192.0.2.30:9443"
	runner := newTCPE2ERunner(t, &tcpE2EScript{target: target, count: 2, events: []pinger.PingEvent{
		tcpE2EReceivedEvent(t, target, 1, 1250*time.Microsecond), tcpE2ETimeoutEvent(t, target, 2),
	}})
	environment := newTCPE2EEnvironment(t, ctx, runner)
	ipRegistry := ipinfobackhaul.NewRegistry()
	t.Cleanup(ipRegistry.Shutdown)
	handler, err := mcpserver.NewHandler(mcpserver.Config{Tasks: environment.hub, IPInfo: ipRegistry, Version: "tcp-e2e"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/mcp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Subject") == "owner" {
			r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "owner"))
		}
		handler.ServeHTTP(w, r)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "tcp-e2e-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: server.URL + "/api/mcp", HTTPClient: &http.Client{Transport: mcpTestSubjectTransport{}},
	}, &mcp.ClientSessionOptions{ProtocolVersion: mcpserver.ProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	response := callMCPAcceptanceTool(t, ctx, session, "ping", mcpserver.PingArgs{
		Destinations: []string{target}, From: []string{tcpE2ESource}, Count: 2,
		IntervalMS: 1, PacketTimeoutMS: 100, L4PacketType: "tcp",
	})
	result := decodeMCPAcceptanceMeasurement(t, response)
	if result.Task.Kind != task.KindPing || result.Task.Spec.L4PacketType != "tcp" || result.Task.Plan.Effective.L4PacketType != "tcp" ||
		result.Task.Status != task.StatusCompleted || !result.Terminal || result.Task.Owner.OwnerID != "subject:owner" ||
		result.Task.Client == nil || result.Task.Client.Name != "mcp" || result.HasMore ||
		result.NextStreamSeq != result.Task.LastEventSeq+1 || int64(len(result.Events)) != result.Task.LastEventSeq {
		t.Fatalf("MCP TCP Ping result = %+v", result)
	}
	assertTCPE2EProbes(t, result.Events, target, []string{"ok", "timeout"})
	stored, err := environment.store.GetTask(ctx, result.Task.TaskID, "subject:owner")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != task.StatusCompleted || stored.LastEventSeq != result.Task.LastEventSeq {
		t.Fatalf("persisted MCP TCP Task = %+v", stored)
	}
	persisted := readTCPE2EEvents(t, ctx, environment, stored.TaskID)
	assertTCPE2EEventLog(t, stored, persisted)
	if len(persisted) != len(result.Events) {
		t.Fatalf("persisted MCP TCP events = %d, returned = %d", len(persisted), len(result.Events))
	}
	for index := range persisted {
		if persisted[index].EventID != result.Events[index].EventID || persisted[index].StreamSeq != result.Events[index].StreamSeq {
			t.Fatalf("persisted/MCP TCP event mismatch = %+v / %+v", persisted[index], result.Events[index])
		}
	}
	assertTCPE2EProbes(t, persisted, target, []string{"ok", "timeout"})
	runner.assert(t, 1)
}

func TestTCPPingContinuousExplicitCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target := "192.0.2.40:10443"
	script := &tcpE2EScript{
		target: target, continuous: true, started: make(chan struct{}), cancelled: make(chan struct{}),
		events: []pinger.PingEvent{tcpE2EReceivedEvent(t, target, 1, 1250*time.Microsecond)},
	}
	runner := newTCPE2ERunner(t, script)
	environment := newTCPE2EEnvironment(t, ctx, runner)
	created := createTCPE2ETask(t, ctx, environment, target, -1)
	if created.Kind != task.KindPing || created.Spec.L4PacketType != "tcp" || created.Plan.Effective.Count != -1 {
		t.Fatalf("continuous TCP Task = %+v", created)
	}
	select {
	case <-script.started:
	case <-ctx.Done():
		t.Fatal("continuous TCP Ping did not reach the agent")
	}
	waitTCPE2ETask(t, ctx, environment, created.TaskID, func(current task.Task) bool { return current.LastEventSeq >= 2 })

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, environment.server.URL+"/api/v1/tasks/"+created.TaskID+"/cancel", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Subject", "owner")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cancel continuous TCP Task = %d", response.StatusCode)
	}
	var acknowledged task.Task
	if err := json.NewDecoder(response.Body).Decode(&acknowledged); err != nil {
		t.Fatal(err)
	}
	if acknowledged.Status != task.StatusCancelling && acknowledged.Status != task.StatusCancelled {
		t.Fatalf("continuous TCP cancellation acknowledgement = %+v", acknowledged)
	}
	select {
	case <-script.cancelled:
	case <-ctx.Done():
		t.Fatal("explicit Task cancellation did not reach the TCP ProbeRunner")
	}
	stored := waitTCPE2ETask(t, ctx, environment, created.TaskID, func(current task.Task) bool { return current.Status == task.StatusCancelled })
	if stored.Status != task.StatusCancelled || stored.FinishedAt == nil {
		t.Fatalf("cancelled continuous TCP Task = %+v", stored)
	}
	events := readTCPE2EEvents(t, ctx, environment, stored.TaskID)
	assertTCPE2EEventLog(t, stored, events)
	assertTCPE2EProbes(t, events, target, []string{"ok"})
	runner.assert(t, 1)
}
