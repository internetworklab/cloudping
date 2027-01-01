package agentexec

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/internetworklab/cloudping/pkg/dnsprobe"
	"github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func dnsExecutorSpec(sources ...string) task.Spec {
	if len(sources) == 0 {
		sources = []string{"agent-a"}
	}
	spec := task.Spec{
		Targets: []task.TargetSpec{{Kind: "dns", Input: "example.com"}}, Count: 1, IntervalMS: 1, PacketTimeoutMS: 100,
		DNS: &task.DNSSpec{Resolvers: []task.DNSResolverSpec{{Address: "1.1.1.1"}}},
	}
	for _, source := range sources {
		spec.Sources = append(spec.Sources, task.SourceSpec{NodeName: source})
	}
	return spec
}

func successfulDNSEvent() []pinger.PingEvent {
	return []pinger.PingEvent{{Data: &dnsprobe.QueryResult{
		Rcode: "NOERROR", AnswerStrings: []string{"192.0.2.1"}, StartedAt: time.Now().UTC(), Elapsed: 2 * time.Millisecond,
	}}}
}

func dnsProbeEvents(events []task.TaskEvent) []task.TaskEvent {
	result := make([]task.TaskEvent, 0)
	for _, event := range events {
		if event.Category == task.CategoryProbe {
			result = append(result, event)
		}
	}
	return result
}

func requireDNSCellError(t *testing.T, events []task.TaskEvent, code string) {
	t.Helper()
	probes := dnsProbeEvents(events)
	if len(probes) != 1 {
		t.Fatalf("DNS probe events = %d, want 1", len(probes))
	}
	event := probes[0]
	if event.Type != "probe.dns.result.v1" || !event.Operation.Final || !event.MatrixEligible || event.Error == nil || event.Error.Code != code || event.Outcome.Status != "error" {
		t.Fatalf("DNS cell error event = %+v", event)
	}
	var payload task.DNSResultPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Resolver != "1.1.1.1:53" || payload.Query != "example.com" || payload.QueryType != "a" || payload.Answers == nil {
		t.Fatalf("DNS cell error payload = %+v", payload)
	}
}

func TestExecutorDNSMultiRoundAndUniqueCorrelation(t *testing.T) {
	registry := newRegistry()
	type capturedRequest struct{ from, correlation string }
	var mu sync.Mutex
	captured := make([]capturedRequest, 0, 4)
	serve := func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		if request.L7PacketType == nil || *request.L7PacketType != pinger.L7ProtoDNS || len(request.DNSTargets) != 1 {
			t.Errorf("not a DNS request: %+v", request)
		}
		target := request.DNSTargets[0]
		if target.AddrPort != "1.1.1.1:53" || target.Target != "example.com" || target.QueryType != dnsprobe.DNSQueryTypeA || *target.Transport != dnsprobe.TransportUDP || *target.TimeoutMs != 100 {
			t.Errorf("unexpected DNS target: %+v", target)
		}
		mu.Lock()
		captured = append(captured, capturedRequest{from: request.From[0], correlation: target.CorrelationID})
		mu.Unlock()
		return successfulDNSEvent()
	}
	agentA := newMockAgent(t, registry, "agent-a", serve)
	agentB := newMockAgent(t, registry, "agent-b", serve)
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	spec := dnsExecutorSpec("agent-a", "agent-b")
	spec.Count = 2
	created := createExecutorTask(t, store, task.KindDNS, spec)
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	if agentA.requests.Load() != 2 || agentB.requests.Load() != 2 {
		t.Fatalf("round requests = %d, %d", agentA.requests.Load(), agentB.requests.Load())
	}
	expected := make(map[string]string)
	for _, source := range []string{"agent-a", "agent-b"} {
		for sample := int64(1); sample <= 2; sample++ {
			expected[task.OperationID(created.TaskID, task.MakeCellKey(source, "T000001"), sample)] = source
		}
	}
	mu.Lock()
	for _, request := range captured {
		source, ok := expected[request.correlation]
		if !ok || source != request.from {
			t.Errorf("wrong correlation %q for source %q", request.correlation, request.from)
		}
		delete(expected, request.correlation)
	}
	mu.Unlock()
	if len(expected) != 0 {
		t.Fatalf("missing correlations = %+v", expected)
	}
	probes := dnsProbeEvents(readExecutorEvents(t, store, created.TaskID))
	if len(probes) != 4 {
		t.Fatalf("DNS final events = %d, want 4", len(probes))
	}
	operations := make(map[string]bool)
	samples := make(map[string]bool)
	for _, event := range probes {
		if event.Type != "probe.dns.result.v1" || !event.Operation.Final || !event.MatrixEligible || event.Outcome.Status != "ok" || event.Error != nil {
			t.Fatalf("DNS final event = %+v", event)
		}
		if operations[event.Operation.OperationID] {
			t.Fatalf("duplicate operation ID %q", event.Operation.OperationID)
		}
		operations[event.Operation.OperationID] = true
		samples[fmt.Sprintf("%s/%d", event.Source.SourceID, event.Cell.SampleSeq)] = true
		var payload task.DNSResultPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.Rcode != "NOERROR" || len(payload.Answers) != 1 || payload.ElapsedNS != int64(2*time.Millisecond) {
			t.Fatalf("DNS payload = %+v, %v", payload, err)
		}
	}
	if len(samples) != 4 {
		t.Fatalf("sample identities = %+v", samples)
	}
	stored, err := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.Status != task.StatusCompleted {
		t.Fatalf("DNS Task status = %s, %v", stored.Status, err)
	}
}

func TestExecutorDNSCapabilityMissingUsesDNSResultSchema(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent { return successfulDNSEvent() })
	if err := registry.SetAttributes("agent-a", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{nodereg.AttributeKeyDNSProbeCapability: "false"}}); err != nil {
		t.Fatal(err)
	}
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindDNS, dnsExecutorSpec())
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	if agent.requests.Load() != 0 {
		t.Fatal("request reached an agent without DNS capability")
	}
	requireDNSCellError(t, readExecutorEvents(t, store, created.TaskID), "agent_unavailable")
}

func TestExecutorDNSPolicyDenyUsesDNSResultSchema(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent { return successfulDNSEvent() })
	if err := registry.SetAttributes("agent-a", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{nodereg.AttributeKeyRespondRange: "203.0.113.0/24"}}); err != nil {
		t.Fatal(err)
	}
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry, OutOfRespondRangePolicy: handler.ORPolicyDeny}
	created := createExecutorTask(t, store, task.KindDNS, dnsExecutorSpec())
	if err := executor.Execute(context.Background(), created); err != nil {
		t.Fatal(err)
	}
	if agent.requests.Load() != 0 {
		t.Fatal("request reached an agent outside its resolver policy")
	}
	requireDNSCellError(t, readExecutorEvents(t, store, created.TaskID), "target_policy_denied")
}

func TestDNSObservationOutcomeMapping(t *testing.T) {
	created, err := task.NewTask("mapping", task.Owner{OwnerID: "subject:test", Subject: "test"}, task.KindDNS, dnsExecutorSpec(), nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	target := created.Plan.Targets[0]
	tests := []struct {
		name, outcome, code string
		result              dnsprobe.QueryResult
	}{
		{name: "success", outcome: "ok", result: dnsprobe.QueryResult{Rcode: "NOERROR"}},
		{name: "NXDOMAIN", outcome: "nxdomain", result: dnsprobe.QueryResult{Rcode: "NXDOMAIN", NoSuchHost: true}},
		{name: "SERVFAIL", outcome: "servfail", code: "dns_servfail", result: dnsprobe.QueryResult{Rcode: "SERVFAIL"}},
		{name: "REFUSED", outcome: "refused", code: "dns_refused", result: dnsprobe.QueryResult{Rcode: "REFUSED"}},
		{name: "other RCODE", outcome: "protocol_error", code: "dns_rcode_error", result: dnsprobe.QueryResult{Rcode: "FORMERR"}},
		{name: "timeout", outcome: "timeout", code: "dns_reply_timeout", result: dnsprobe.QueryResult{IOTimeout: true}},
		{name: "legacy no such host", outcome: "name_not_resolved", code: "dns_name_not_resolved", result: dnsprobe.QueryResult{NoSuchHost: true}},
		{name: "legacy error", outcome: "error", code: "dns_probe_error", result: dnsprobe.QueryResult{ErrString: "query failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, outcome, probeErr := dnsObservation(target, tt.result, time.Now())
			if outcome.Status != tt.outcome {
				t.Fatalf("outcome = %q, want %q", outcome.Status, tt.outcome)
			}
			if tt.code == "" && probeErr != nil {
				t.Fatalf("unexpected error = %+v", probeErr)
			}
			if tt.code != "" && (probeErr == nil || probeErr.Code != tt.code || probeErr.Scope != "observation") {
				t.Fatalf("error = %+v, want %q", probeErr, tt.code)
			}
		})
	}
}

func TestExecutorDNSAnswersAreBounded(t *testing.T) {
	many := make([]string, 300)
	for i := range many {
		many[i] = "a"
	}
	tests := []struct {
		name      string
		answers   []string
		wantCount int
	}{
		{name: "count", answers: many, wantCount: maxDNSAnswers},
		{name: "serialized size and UTF8", answers: []string{strings.Repeat("界", 40000)}, wantCount: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := newRegistry()
			newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
				return []pinger.PingEvent{{Data: &dnsprobe.QueryResult{Rcode: "NOERROR", AnswerStrings: tt.answers, StartedAt: time.Now(), Elapsed: time.Millisecond}}}
			})
			store := task.NewMemoryStore()
			executor := &Executor{Store: store, ConnRegistry: registry}
			created := createExecutorTask(t, store, task.KindDNS, dnsExecutorSpec())
			if err := executor.Execute(context.Background(), created); err != nil {
				t.Fatal(err)
			}
			probes := dnsProbeEvents(readExecutorEvents(t, store, created.TaskID))
			if len(probes) != 1 || len(probes[0].Payload) > task.DefaultMaxEventPayload {
				t.Fatalf("bounded event count/size = %d/%d", len(probes), len(probes[0].Payload))
			}
			if err := probes[0].ValidateCommitted(); err != nil {
				t.Fatal(err)
			}
			var payload task.DNSResultPayload
			if err := json.Unmarshal(probes[0].Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if !payload.AnswersTruncated || len(payload.Answers) != tt.wantCount {
				t.Fatalf("truncated answers = %d/%v, want %d", len(payload.Answers), payload.AnswersTruncated, tt.wantCount)
			}
			for _, answer := range payload.Answers {
				if !utf8.ValidString(answer) {
					t.Fatal("truncation produced invalid UTF-8")
				}
			}
			stored, err := store.GetTaskForIngestion(context.Background(), created.TaskID)
			if err != nil || stored.Status != task.StatusCompleted {
				t.Fatalf("large answers made Task fail: %s, %v", stored.Status, err)
			}
		})
	}
}

func TestTaskAPICancelDNSWinsOverLegacyTimeout(t *testing.T) {
	registry := newRegistry()
	started := make(chan struct{})
	var once sync.Once
	newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent {
		once.Do(func() { close(started) })
		time.Sleep(200 * time.Millisecond)
		return []pinger.PingEvent{{Data: &dnsprobe.QueryResult{IOTimeout: true, StartedAt: time.Now()}}}
	})
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	hub := taskapi.New(store, taskapi.Config{Executor: executor})
	t.Cleanup(func() { hub.Close() })
	ctx := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "test")
	created, err := hub.CreateTask(ctx, taskapi.CreateTaskRequest{Kind: task.KindDNS, Spec: dnsExecutorSpec()}, "cancel-dns")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("DNS request did not start")
	}
	if _, err := hub.CancelTask(ctx, created.Task.TaskID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		stored, err := store.GetTaskForIngestion(context.Background(), created.Task.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status == task.StatusCancelled {
			break
		}
		if stored.Status == task.StatusFailed || time.Now().After(deadline) {
			t.Fatalf("cancelled DNS status = %s", stored.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, event := range dnsProbeEvents(readExecutorEvents(t, store, created.Task.TaskID)) {
		if event.Outcome.Status == "timeout" || (event.Error != nil && event.Error.Code == "dns_reply_timeout") {
			t.Fatalf("explicit cancellation became DNS timeout: %+v", event)
		}
	}
}

func TestNormalizeSpecDNSDefaultsAndClamp(t *testing.T) {
	minimum, maximum, countClamp := 2*time.Second, time.Second, 2
	executor := &Executor{MinPktInterval: &minimum, MaxPktTimeout: &maximum, PktCountClamp: &countClamp}
	spec := dnsExecutorSpec()
	spec.Count = 5
	spec.PacketTimeoutMS = 5000
	normalized, err := executor.NormalizeSpec(context.Background(), task.KindDNS, spec)
	if err != nil {
		t.Fatal(err)
	}
	if normalized.Count != 2 || normalized.IntervalMS != 2000 || normalized.PacketTimeoutMS != 1000 || normalized.DNS.QueryType != "a" || normalized.DNS.Transport != "udp" || normalized.DNS.Resolvers[0].Address != "1.1.1.1:53" {
		t.Fatalf("normalized DNS spec = %+v", normalized)
	}
}

func TestExecutorHTTPRemainsUnsupported(t *testing.T) {
	registry := newRegistry()
	agent := newMockAgent(t, registry, "agent-a", func(request *pinger.SimplePingRequest) []pinger.PingEvent { return nil })
	store := task.NewMemoryStore()
	executor := &Executor{Store: store, ConnRegistry: registry}
	created := createExecutorTask(t, store, task.KindHTTP, task.Spec{Sources: []task.SourceSpec{{NodeName: "agent-a"}}, Targets: []task.TargetSpec{{Kind: "http", Input: "https://example.com"}}})
	err := executor.Execute(context.Background(), created)
	if err == nil || !strings.Contains(err.Error(), "does not support task kind") || agent.requests.Load() != 0 {
		t.Fatalf("HTTP execution = %v, requests=%d", err, agent.requests.Load())
	}
}
