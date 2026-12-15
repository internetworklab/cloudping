package agentexec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/task"
)

type mockAgent struct {
	server   *httptest.Server
	requests atomic.Int32
}

func newMockAgent(t *testing.T, registry *nodereg.ConnRegistry, name string, serve http.HandlerFunc) *mockAgent {
	t.Helper()
	agent := &mockAgent{}
	agent.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent.requests.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		serve(w, r)
	}))
	t.Cleanup(agent.server.Close)
	registry.OpenConnection(name, nil)
	if err := registry.Register(name, nodereg.RegisterPayload{NodeName: name}, nil); err != nil {
		t.Fatal(err)
	}
	attributes := nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: name, nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeyHttpEndpoint: agent.server.URL, nodereg.AttributeKeyLivenessCheck: "true",
	}
	if err := registry.SetAttributes(name, &nodereg.AttributesAnnouncementPayload{Attributes: attributes}); err != nil {
		t.Fatal(err)
	}
	return agent
}

func newRegistry() *nodereg.ConnRegistry {
	return nodereg.NewConnRegistry(safemap.NewSafeMap())
}

func writeLegacyEvent(t *testing.T, w http.ResponseWriter, entry raw.ICMPTrackerEntry) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(pinger.PingEvent{Data: entry}); err != nil {
		t.Errorf("write mock agent event: %v", err)
	}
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

func TestExecutorPingThroughHTTPAgent(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("from") != "agent-a" || query.Get("targets") != "example.com" || query.Get("count") != "2" || query.Get("ttl") != "64" || query.Get("l4PacketType") != "icmp" {
			t.Errorf("Ping query = %s", r.URL.RawQuery)
		}
		writeLegacyEvent(t, w, successfulEntry(1, 64, "192.0.2.1", true))
		writeLegacyEvent(t, w, raw.ICMPTrackerEntry{Seq: 2, TTL: 64, SentAt: time.Now()})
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
		t.Fatalf("legacy identity or request count: id=%v requests=%d", events[1].AgentEventID, agent.requests.Load())
	}
}

func TestExecutorPingIncrementalDuplicateSnapshot(t *testing.T) {
	registry := newRegistry()
	newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
		first := successfulEntry(1, 64, "192.0.2.1", true)
		writeLegacyEvent(t, w, first)
		second := successfulEntry(1, 64, "192.0.2.1", true)
		second.RTTNanoSecs = append(second.RTTNanoSecs, 2000000)
		second.Raw = append(second.Raw, first.Raw[0])
		second.Raw[1].Peer = "192.0.2.2"
		writeLegacyEvent(t, w, second)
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
	agent := newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("count") != "3" || r.URL.Query().Get("ttl") != "auto(1)" {
			t.Errorf("traceroute query = %s", r.URL.RawQuery)
		}
		writeLegacyEvent(t, w, successfulEntry(1, 1, "192.0.2.1", false))
		writeLegacyEvent(t, w, successfulEntry(2, 2, "192.0.2.2", true))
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
			t.Fatalf("route final flag %d = %+v", index, event.Operation)
		}
	}
}

func TestExecutorRunsMultipleSources(t *testing.T) {
	registry := newRegistry()
	agentA := newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
		writeLegacyEvent(t, w, successfulEntry(1, 64, "192.0.2.1", true))
	})
	agentB := newMockAgent(t, registry, "agent-b", func(w http.ResponseWriter, r *http.Request) {
		writeLegacyEvent(t, w, successfulEntry(1, 64, "192.0.2.2", true))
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
		newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
			message := "dial https://user:secret@example.invalid/private"
			_ = json.NewEncoder(w).Encode(pinger.PingEvent{Err: &message})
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
	t.Run("early stream close", func(t *testing.T) {
		registry := newRegistry()
		newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
			writeLegacyEvent(t, w, successfulEntry(1, 64, "192.0.2.1", true))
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
		newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
			writeLegacyEvent(t, w, successfulEntry(1, 64, "192.0.2.1", true))
			writeLegacyEvent(t, w, successfulEntry(3, 64, "192.0.2.3", true))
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
	agent := newMockAgent(t, registry, "agent-a", func(w http.ResponseWriter, r *http.Request) {
		t.Error("policy-denied target reached agent")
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
