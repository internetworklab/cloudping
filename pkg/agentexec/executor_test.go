package agentexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/backhaul"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/tcping"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

type mockAgent struct {
	requests atomic.Int32
}

type mockRunnerFunc func(request *pinger.SimplePingRequest) []pinger.PingEvent

func loopbackConfig() backhaul.Config {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return backhaul.Config{SettingEngine: settings, SignalingTimeout: 5 * time.Second}
}

func newMockAgent(t *testing.T, registry *nodereg.ConnRegistry, name string, serve mockRunnerFunc) *mockAgent {
	return newMockAgentWithKey(t, registry, name, name, serve)
}

func newMockAgentWithKey(t *testing.T, registry *nodereg.ConnRegistry, key, name string, serve mockRunnerFunc) *mockAgent {
	t.Helper()
	mock := &mockAgent{}
	runner := probeRunnerFunc(func(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
		mock.requests.Add(1)
		events := serve(request)
		output := make(chan pinger.PingEvent, len(events))
		for _, event := range events {
			output <- event
		}
		close(output)
		return output
	})
	config := loopbackConfig()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agent, offer, err := backhaul.NewAgent(ctx, config, name, runner)
	if err != nil {
		t.Fatal(err)
	}
	hub := backhaul.NewHub(config)
	peer, answer, err := hub.Answer(ctx, *offer)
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
	if err := agent.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	registry.OpenConnection(key)
	if err := registry.Register(key, nodereg.RegisterPayload{NodeName: name}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes(key, &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: name, nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeyDNSProbeCapability: "true", nodereg.AttributeKeySupportTCP: "true",
		nodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion, nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachBackhaul(key, peer); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		registry.CloseConnection(key)
		agent.Close()
	})
	return mock
}

type probeRunnerFunc func(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent

func (function probeRunnerFunc) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	return function(ctx, request)
}

func newRegistry() *nodereg.ConnRegistry {
	return nodereg.NewConnRegistry(safemap.NewSafeMap())
}

func legacyEvents(entries ...raw.ICMPTrackerEntry) []pinger.PingEvent {
	events := make([]pinger.PingEvent, 0, len(entries))
	for _, entry := range entries {
		events = append(events, pinger.PingEvent{Data: entry})
	}
	return events
}

func tcpEvents(entries ...tcping.TrackerEvent) []pinger.PingEvent {
	events := make([]pinger.PingEvent, 0, len(entries))
	for _, entry := range entries {
		events = append(events, pinger.PingEvent{Data: entry})
	}
	return events
}

func successfulEntry(seq, ttl int, peer string, lastHop bool) raw.ICMPTrackerEntry {
	now := time.Now().UTC()
	return raw.ICMPTrackerEntry{
		Seq: seq, TTL: ttl, SentAt: now, RTTNanoSecs: []int64{int64(seq) * 1000000}, ReceivedAt: []time.Time{now},
		Raw: []raw.ICMPReceiveReply{{Peer: peer, TTL: 54, Size: 64, LastHop: lastHop, ReceivedAt: now}},
	}
}

func createExecutorTask(t *testing.T, store task.Store, kind task.Kind, spec task.Spec) task.Task {
	t.Helper()
	created, err := task.NewTask(fmt.Sprintf("task-%d", time.Now().UnixNano()), task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, spec, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.CreateTask(context.Background(), created, "key-"+created.TaskID, "hash")
	if err != nil {
		t.Fatal(err)
	}
	return result.Task
}

func readExecutorEvents(t *testing.T, store task.Store, taskID string) []task.TaskEvent {
	t.Helper()
	page, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: taskID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func TestExecutorPingThroughBackhaul(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if request.From[0] != "agent-a" || request.Targets[0] != "example.com" || *request.TotalPkts != 2 || request.TTL.String() != "64" || *request.L4PacketType != pinger.L4ProtoICMP {
			t.Errorf("unexpected Ping request: %+v", request)
		}
		return legacyEvents(successfulEntry(1, 64, "192.0.2.1", true), raw.ICMPTrackerEntry{Seq: 2, TTL: 64, SentAt: time.Now()})
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}},
		Count: 2, IntervalMS: 1, PacketTimeoutMS: 100, L4PacketType: "icmp",
	})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	stored, _ := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if stored.Status != task.StatusCompleted || stored.LastEventSeq != 4 {
		t.Fatalf("stored Ping Task = %+v", stored)
	}
	events := readExecutorEvents(t, store, created.TaskID)
	if events[1].Outcome.Status != "ok" || events[1].Cell.SampleSeq != 1 || events[2].Outcome.Status != "timeout" || events[2].Cell.SampleSeq != 2 {
		t.Fatalf("Ping events = %+v", events)
	}
	if events[1].AgentEventID != nil || events[2].AgentEventID != nil || agent.requests.Load() != 1 {
		t.Fatalf("identity or request count: id=%v requests=%d", events[1].AgentEventID, agent.requests.Load())
	}
}

func TestExecutorTCPPingThroughBackhaul(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if request.From[0] != "agent-a" || request.Targets[0] != "example.com:443" || *request.TotalPkts != 2 || request.TTL.String() != "64" || request.L4PacketType == nil || *request.L4PacketType != pinger.L4ProtoTCP {
			t.Errorf("unexpected TCP Ping request: %+v", request)
		}
		return tcpEvents(successfulTCPEvent(0), timeoutTCPEvent(1))
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}},
		Count: 2, IntervalMS: 1, PacketTimeoutMS: 100, L4PacketType: "tcp",
	})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	events := readExecutorEvents(t, store, created.TaskID)
	if len(events) != 4 || agent.requests.Load() != 1 {
		t.Fatalf("TCP events=%d requests=%d", len(events), agent.requests.Load())
	}
	for index, event := range events[1:3] {
		if event.Type != "probe.tcp.result.v1" || !event.MatrixEligible || !event.Operation.Final || event.Operation.ObservationSeq != 0 || event.Cell.SampleSeq != int64(index+1) {
			t.Fatalf("TCP event %d = %+v", index, event)
		}
	}
	if events[1].Outcome.Status != "ok" || events[2].Outcome.Status != "timeout" || events[2].Error.Code != "reply_timeout" {
		t.Fatalf("TCP outcomes = %+v, %+v", events[1].Outcome, events[2].Outcome)
	}
	var payload task.ProbePayload
	if err := json.Unmarshal(events[1].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ProtocolSeq != 1 || len(payload.Replies) != 1 || payload.Replies[0].PeerPort != 443 || payload.Replies[0].MSS == nil {
		t.Fatalf("TCP wire payload = %+v", payload)
	}
}

func TestExecutorTCPRequiresCapability(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		t.Error("TCP request reached agent without SupportTCP")
		return nil
	})
	if err := registry.SetAttributes("agent-a", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{nodereg.AttributeKeySupportTCP: "false"}}); err != nil {
		t.Fatal(err)
	}
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp",
	})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	events := readExecutorEvents(t, store, created.TaskID)
	if agent.requests.Load() != 0 || events[1].Type != "probe.tcp.result.v1" || events[1].Error.Code != "agent_unavailable" {
		t.Fatalf("TCP capability result requests=%d events=%+v", agent.requests.Load(), events)
	}
}

func TestExecutorTCPSelectsCapabilitiesAtomicallyAcrossDuplicateNames(t *testing.T) {
	registry := newRegistry()
	pingOnly := newMockAgentWithKey(t, registry, "a-ping-only", "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		return tcpEvents(successfulTCPEvent(0))
	})
	otherOwner := newMockAgentWithKey(t, registry, "b-other-owner", "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		return tcpEvents(successfulTCPEvent(0))
	})
	capable := newMockAgentWithKey(t, registry, "c-capable", "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		return tcpEvents(successfulTCPEvent(0))
	})
	if err := registry.SetAttributes("a-ping-only", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{nodereg.AttributeKeySupportTCP: "false"}}); err != nil {
		t.Fatal(err)
	}
	for key, subject := range map[string]string{"b-other-owner": "other", "c-capable": "test"} {
		if err := registry.Register(key, nodereg.RegisterPayload{NodeName: "agent-a", Ephemeral: true}, &jwt.RegisteredClaims{Subject: subject}); err != nil {
			t.Fatal(err)
		}
	}
	const runs = 8
	for run := 0; run < runs; run++ {
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: registry}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{
			Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp",
		})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		events := readExecutorEvents(t, store, created.TaskID)
		if events[1].Outcome.Status != "ok" {
			t.Fatalf("run %d did not select the fully capable owner-visible Agent: status=%s error=%+v requests=%d/%d/%d", run, events[1].Outcome.Status, events[1].Error, pingOnly.requests.Load(), otherOwner.requests.Load(), capable.requests.Load())
		}
	}
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	otherTask, err := task.NewTask("other-owner-task", task.Owner{OwnerID: "subject:other", Subject: "other"}, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp",
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	otherResult, err := store.CreateTask(context.Background(), otherTask, "other-owner-key", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.Execute(context.Background(), otherResult.Task); err != nil {
		t.Fatal(err)
	}
	if pingOnly.requests.Load() != 0 || capable.requests.Load() != runs || otherOwner.requests.Load() != 1 {
		t.Fatalf("atomic/owner selection requests: ping-only=%d capable=%d other-owner=%d", pingOnly.requests.Load(), capable.requests.Load(), otherOwner.requests.Load())
	}
}

func TestExecutorTCPFiniteCompletenessAndDuplicate(t *testing.T) {
	t.Run("incomplete", func(t *testing.T) {
		registry := newRegistry()
		newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
			return tcpEvents(successfulTCPEvent(0))
		})
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: registry}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{
			Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp", Count: 2,
		})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		events := readExecutorEvents(t, store, created.TaskID)
		if events[len(events)-2].Error.Code != "agent_stream_incomplete" {
			t.Fatalf("incomplete TCP stream = %+v", events)
		}
	})
	t.Run("duplicate", func(t *testing.T) {
		registry := newRegistry()
		newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
			return tcpEvents(successfulTCPEvent(0), successfulTCPEvent(0))
		})
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: registry}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{
			Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp", Count: 1,
		})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		events := readExecutorEvents(t, store, created.TaskID)
		if len(events) != 4 || events[1].Cell.SampleSeq != 1 || events[2].Cell.SampleSeq != 1 || !events[1].Operation.Final || events[2].Operation.Final || events[2].Operation.ObservationSeq != 1 {
			t.Fatalf("duplicate TCP events = %+v", events)
		}
		var payload task.ProbePayload
		if err := json.Unmarshal(events[2].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if !payload.Duplicate {
			t.Fatalf("duplicate TCP payload = %+v", payload)
		}
	})
}

func TestExecutorContinuousTCPCancellation(t *testing.T) {
	registry := newRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if request.TotalPkts != nil {
			t.Errorf("continuous TCP count = %d, want nil", *request.TotalPkts)
		}
		cancel()
		return tcpEvents(successfulTCPEvent(0))
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp", Count: -1,
	})
	if err := executor.Execute(ctx, created); !errors.Is(err, context.Canceled) {
		t.Fatalf("continuous TCP exit error = %v, want context cancellation", err)
	}
}

func TestExecutorContinuousPingOmitsPacketCount(t *testing.T) {
	registry := newRegistry()
	newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if request.TotalPkts != nil {
			t.Errorf("continuous Ping count = %d, want nil", *request.TotalPkts)
		}
		return legacyEvents(successfulEntry(1, 64, "192.0.2.1", true))
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}},
		Count: -1, IntervalMS: 1, PacketTimeoutMS: 100, L4PacketType: "icmp",
	})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
}

func TestExecutorPingIncrementalDuplicateSnapshot(t *testing.T) {
	registry := newRegistry()
	newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		first := successfulEntry(1, 64, "192.0.2.1", true)
		second := successfulEntry(1, 64, "192.0.2.1", true)
		second.RTTNanoSecs = append(second.RTTNanoSecs, 2000000)
		second.Raw = append(second.Raw, first.Raw[0])
		second.Raw[1].Peer = "192.0.2.2"
		return legacyEvents(first, second)
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, Count: 1})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	events := readExecutorEvents(t, store, created.TaskID)
	if len(events) != 4 || !events[1].Operation.Final || events[2].Operation.Final || events[2].Operation.ObservationSeq != 1 {
		t.Fatalf("duplicate operation events = %+v", events)
	}
	var payload task.ProbePayload
	if err := json.Unmarshal(events[2].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Duplicate || len(payload.Replies) != 1 || payload.Replies[0].Peer != "192.0.2.2" {
		t.Fatalf("duplicate payload = %+v", payload)
	}
}

func TestExecutorTracerouteAllocatesOneSamplePerRound(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if *request.TotalPkts != 3 || request.TTL.String() != "auto(1)" {
			t.Errorf("unexpected traceroute request: %+v", request)
		}
		return legacyEvents(successfulEntry(1, 1, "192.0.2.1", false), successfulEntry(2, 2, "192.0.2.2", true))
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindTraceroute, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}},
		Count: 2, IntervalMS: 1, FirstTTL: 1, MaxHops: 3,
	})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	events := readExecutorEvents(t, store, created.TaskID)
	if agent.requests.Load() != 2 || len(events) != 6 {
		t.Fatalf("traceroute requests=%d events=%d", agent.requests.Load(), len(events))
	}
	for index, event := range events[1:5] {
		wantSample := int64(index/2 + 1)
		if event.Cell.SampleSeq != wantSample || event.Type != "probe.traceroute.hop.v1" {
			t.Fatalf("route event %d = %+v", index, event)
		}
		if event.Operation.Final != (index%2 == 1) {
			t.Fatalf("route final flag %d = %+v", index, event)
		}
	}
}

func TestExecutorContinuousTracerouteRunsUntilCancellation(t *testing.T) {
	registry := newRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var rounds atomic.Int32
	newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if *request.TotalPkts != 3 || request.TTL.String() != "auto(1)" {
			t.Errorf("unexpected traceroute request: %+v", request)
		}
		if rounds.Add(1) == 3 {
			cancel()
		}
		return legacyEvents(successfulEntry(1, 1, "192.0.2.1", false), successfulEntry(2, 2, "192.0.2.2", true))
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindTraceroute, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}},
		Count: -1, IntervalMS: 1, FirstTTL: 1, MaxHops: 3,
	})
	if err := executor.Execute(ctx, created); !errors.Is(err, context.Canceled) {
		t.Fatalf("continuous traceroute exit error = %v, want context cancellation", err)
	}
	if rounds.Load() != 3 {
		t.Fatalf("continuous traceroute requests = %d, want 3", rounds.Load())
	}
}

func TestExecutorRunsMultipleSources(t *testing.T) {
	registry := newRegistry()
	agentA := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		return legacyEvents(successfulEntry(1, 64, "192.0.2.1", true))
	})
	agentB := newMockAgent(t, registry, "agent-b", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		return legacyEvents(successfulEntry(1, 64, "192.0.2.2", true))
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}, {NodeName: "agent-b"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, Count: 1,
	})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	if agentA.requests.Load() != 1 || agentB.requests.Load() != 1 {
		t.Fatalf("source requests = %d, %d", agentA.requests.Load(), agentB.requests.Load())
	}
	events := readExecutorEvents(t, store, created.TaskID)
	cells := map[string]bool{}
	for _, event := range events {
		if event.Cell != nil {
			cells[event.Cell.CellKey] = true
		}
	}
	if len(cells) != 2 {
		t.Fatalf("executed cells = %v", cells)
	}
}

func TestExecutorConvertsSchedulingAndStreamErrorsWithoutRawSecrets(t *testing.T) {
	t.Run("source unavailable", func(t *testing.T) {
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: newRegistry()}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "missing"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, Count: 1})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		stored, _ := store.GetTaskForIngestion(context.Background(), created.TaskID)
		events := readExecutorEvents(t, store, created.TaskID)
		if stored.Status != task.StatusCompleted || events[1].Error.Code != "agent_unavailable" {
			t.Fatalf("unavailable result = %+v %+v", stored, events[1])
		}
	})
	t.Run("agent error is sanitized", func(t *testing.T) {
		registry := newRegistry()
		newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
			message := "dial https://user:secret@example.invalid/private"
			return []pinger.PingEvent{{Err: &message}}
		})
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: registry}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, Count: 1})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		events := readExecutorEvents(t, store, created.TaskID)
		encoded, _ := json.Marshal(events[1])
		if events[1].Error.Code != "agent_probe_error" || strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "example.invalid") {
			t.Fatalf("agent error leaked raw content: %s", encoded)
		}
	})
	t.Run("early end", func(t *testing.T) {
		registry := newRegistry()
		newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
			return legacyEvents(successfulEntry(1, 64, "192.0.2.1", true))
		})
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: registry}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, Count: 2})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		events := readExecutorEvents(t, store, created.TaskID)
		if events[len(events)-2].Error.Code != "agent_stream_incomplete" {
			t.Fatalf("incomplete stream events = %+v", events)
		}
	})
	t.Run("skipped protocol sequence", func(t *testing.T) {
		registry := newRegistry()
		newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
			return legacyEvents(successfulEntry(1, 64, "192.0.2.1", true), successfulEntry(3, 64, "192.0.2.3", true))
		})
		store := task.NewMemoryStore()
		executor := &Executor{Store: store, ConnRegistry: registry}
		created := createExecutorTask(t, store, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, Count: 2})
		if err := executor.Execute(context.Background(), created); err != nil {
			t.Fatal(err)
		}
		events := readExecutorEvents(t, store, created.TaskID)
		if events[len(events)-2].Error.Code != "agent_stream_incomplete" {
			t.Fatalf("skipped protocol seq was accepted: %+v", events)
		}
	})
}

func TestExecutorRespondRangePolicySkipsAgent(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		t.Error("policy-denied target reached agent")
		return nil
	})
	if err := registry.SetAttributes("agent-a", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{nodereg.AttributeKeyRespondRange: "203.0.113.0/24"}}); err != nil {
		t.Fatal(err)
	}
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry, OutOfRespondRangePolicy: handler.ORPolicyDeny}
	created := createExecutorTask(t, store, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}, Count: 1})
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	events := readExecutorEvents(t, store, created.TaskID)
	if agent.requests.Load() != 0 || events[1].Error.Code != "target_policy_denied" {
		t.Fatalf("policy result requests=%d events=%+v", agent.requests.Load(), events)
	}
}

func TestNormalizeSpecAppliesHubClampAndAgentLimit(t *testing.T) {
	minimum, maximum, countClamp := 2*time.Second, time.Second, 2
	executor := &Executor{MinPktInterval: &minimum, MaxPktTimeout: &maximum, PktCountClamp: &countClamp}
	spec, err := executor.NormalizeSpec(context.Background(), task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}},
		Count: 5, IntervalMS: 1, PacketTimeoutMS: 5000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Count != 2 || spec.IntervalMS != 2000 || spec.PacketTimeoutMS != 1000 || spec.L4PacketType != "icmp" {
		t.Fatalf("normalized spec = %+v", spec)
	}
	_, err = executor.NormalizeSpec(context.Background(), task.KindTraceroute, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com"}}, MaxHops: 65,
	})
	if err == nil || !strings.Contains(err.Error(), "64") {
		t.Fatalf("max hops normalization = %v", err)
	}
}

func TestNormalizeSpecUnifiedTCPContract(t *testing.T) {
	executor := &Executor{}
	spec, err := executor.NormalizeSpec(context.Background(), task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp",
	})
	if err != nil || spec.L4PacketType != "tcp" {
		t.Fatalf("normalized TCP spec = %+v, %v", spec, err)
	}
	_, err = executor.NormalizeSpec(context.Background(), task.KindTraceroute, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp",
	})
	if err == nil || !strings.Contains(err.Error(), "not support TCP") {
		t.Fatalf("TCP traceroute normalization = %v", err)
	}
}
