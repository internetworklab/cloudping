package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func newTestTask(t *testing.T, sources, targets int) Task {
	t.Helper()
	spec := Spec{}
	for i := 1; i <= sources; i++ {
		spec.Sources = append(spec.Sources, SourceSpec{NodeName: fmt.Sprintf("S%d", i)})
	}
	for i := 1; i <= targets; i++ {
		spec.Targets = append(spec.Targets, TargetSpec{Kind: "host", Input: fmt.Sprintf("192.0.2.%d", i)})
	}
	task, err := NewTask("019b6f70-76fa-7a58-b01d-ea7fc2320001", Owner{OwnerID: "subject:test", Subject: "test"}, KindPing, spec, nil, testNow)
	if err != nil {
		t.Fatalf("NewTask: %v", err)
	}
	return task
}

func probe(task Task, cellKey string, streamSeq, sampleSeq, observation int64, final bool, status string) TaskEvent {
	var cell Cell
	for _, candidate := range task.Plan.Cells {
		if candidate.CellKey == cellKey {
			cell = candidate
		}
	}
	if cell.CellKey == "" {
		panic("unknown test cell " + cellKey)
	}
	event := TaskEvent{
		SchemaVersion: SchemaVersion, TaskID: task.TaskID, StreamSeq: streamSeq, Generation: 1,
		Category: CategoryProbe, Type: "probe.icmp.result.v1", ReceivedAt: testNow, PersistedAt: testNow,
		Source:    &Source{SourceID: cell.SourceID, NodeName: cell.SourceID},
		Target:    &Target{TargetID: cell.TargetID, Kind: "host", Input: "192.0.2.1", CanonicalTargetKey: "host:ip:192.0.2.1"},
		Cell:      &CellPosition{CellKey: cell.CellKey, SampleSeq: sampleSeq},
		Operation: &Operation{ObservationSeq: observation, Final: final}, Outcome: &Outcome{Status: status}, MatrixEligible: true,
		Payload: json.RawMessage(`{}`), Warnings: []Error{},
	}
	event.EventID = EventID(task.TaskID, streamSeq)
	event.Operation.OperationID = OperationID(task.TaskID, cell.CellKey, sampleSeq)
	return event
}

func TestNewTaskNormalizesAndBuildsStablePlan(t *testing.T) {
	spec := Spec{
		Sources: []SourceSpec{{NodeName: " S 1/东 "}},
		Targets: []TargetSpec{
			{Kind: "host", Input: "2001:0db8:0:0::1"},
			{Kind: "host", Input: "2001:db8::1"},
			{Kind: "host", Input: "Example.COM."},
			{Kind: "host", Input: "::ffff:192.0.2.1"},
		},
	}
	task, err := NewTask("task", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, spec, nil, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Plan.Targets) != 3 {
		t.Fatalf("got %d targets, want exact canonical deduplication", len(task.Plan.Targets))
	}
	if got := task.Plan.Targets[0].CanonicalTargetKey; got != "host:ip:2001:db8::1" {
		t.Fatalf("canonical IPv6 = %q", got)
	}
	if got := task.Plan.Targets[1].CanonicalTargetKey; got != "host:name:example.com" {
		t.Fatalf("canonical hostname = %q", got)
	}
	if got := task.Plan.Targets[2].CanonicalTargetKey; got != "host:ip:192.0.2.1" {
		t.Fatalf("canonical mapped IPv4 = %q", got)
	}
	if got := task.Plan.Cells[0].CellKey; got != "S%201%2F%E4%B8%9C/T000001" {
		t.Fatalf("cell escaping = %q", got)
	}
	if task.Generation != 1 || task.Revision != 1 || task.LastEventSeq != 0 || task.Status != StatusPending || task.DesiredState != DesiredRunning {
		t.Fatalf("unexpected initial task state: %+v", task)
	}
	if task.Plan.Effective.Count != 1 || task.Plan.Effective.IntervalMS != 1000 || task.Plan.Effective.PacketTimeoutMS != 3000 {
		t.Fatalf("defaults not applied: %+v", task.Plan.Effective)
	}
}

func TestNewTaskAllowsContinuousPingAndTraceroute(t *testing.T) {
	spec := Spec{Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: "example.com"}}, Count: -1}
	for _, kind := range []Kind{KindPing, KindTraceroute} {
		created, err := NewTask("continuous", Owner{OwnerID: "subject:1", Subject: "1"}, kind, spec, nil, testNow)
		if err != nil {
			t.Fatalf("continuous %s: %v", kind, err)
		}
		if created.Plan.Effective.Count != -1 {
			t.Fatalf("continuous %s effective count = %d", kind, created.Plan.Effective.Count)
		}
	}
}

func TestNewTaskTCPTargetContract(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		wantInput     string
		wantCanonical string
	}{
		{"hostname", "Example.COM.:0443", "example.com:443", "host:name:example.com:443"},
		{"IPv4", "192.0.2.10:80", "192.0.2.10:80", "host:ip:192.0.2.10:80"},
		{"IPv6", "[2001:0db8:0:0::1]:443", "[2001:db8::1]:443", "host:ip:[2001:db8::1]:443"},
		{"mapped IPv4", "[::ffff:192.0.2.10]:80", "192.0.2.10:80", "host:ip:192.0.2.10:80"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created, err := NewTask("tcp", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, Spec{
				Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: tt.input}}, L4PacketType: "tcp",
			}, nil, testNow)
			if err != nil {
				t.Fatal(err)
			}
			target := created.Plan.Targets[0]
			if target.Input != tt.wantInput || target.CanonicalTargetKey != tt.wantCanonical || target.Kind != "host" {
				t.Fatalf("TCP target = %+v", target)
			}
			if created.Plan.Effective.L4PacketType != "tcp" {
				t.Fatalf("effective protocol = %q", created.Plan.Effective.L4PacketType)
			}
		})
	}
}

func TestNewTaskRejectsInvalidTCPTargetsAndLegacyKind(t *testing.T) {
	invalidTargets := []string{
		"example.com", "192.0.2.1", "2001:db8::1", "[2001:db8::1]", "2001:db8::1:443",
		"[example.com]:443", "[192.0.2.1]:443",
		":443", "example.com:", "example.com:https", "example.com:+443", "example.com:-1",
		"example.com:0", "example.com:65536", "example.com:99999", "bad_host!.com:443",
	}
	for _, input := range invalidTargets {
		t.Run(input, func(t *testing.T) {
			_, err := NewTask("tcp", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, Spec{
				Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: input}}, L4PacketType: "tcp",
			}, nil, testNow)
			if err == nil {
				t.Fatalf("invalid TCP target %q was accepted", input)
			}
		})
	}
	base := Spec{Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: "tcp"}
	if _, err := NewTask("tcp", Owner{OwnerID: "subject:1", Subject: "1"}, KindTraceroute, base, nil, testNow); err == nil {
		t.Fatal("TCP traceroute was accepted")
	}
	if _, err := NewTask("tcp", Owner{OwnerID: "subject:1", Subject: "1"}, Kind("tcp_ping"), base, nil, testNow); err == nil {
		t.Fatal("legacy tcp_ping kind was accepted")
	}
	wrongKind := base
	wrongKind.Targets = []TargetSpec{{Kind: "dns", Input: "example.com:443"}}
	if _, err := NewTask("tcp", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, wrongKind, nil, testNow); err == nil {
		t.Fatal("non-host TCP target was accepted")
	}
}

func TestNewTaskRejectsPortsForNonTCPTasks(t *testing.T) {
	for _, kind := range []Kind{KindPing, KindTraceroute} {
		for _, protocol := range []string{"", "icmp", "udp"} {
			_, err := NewTask("port", Owner{OwnerID: "subject:1", Subject: "1"}, kind, Spec{
				Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: "example.com:443"}}, L4PacketType: protocol,
			}, nil, testNow)
			if err == nil || !strings.Contains(err.Error(), "only valid") {
				t.Fatalf("%s/%s accepted port target: %v", kind, protocol, err)
			}
		}
	}
	_, err := NewTask("protocol", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, Spec{
		Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: "example.com"}}, L4PacketType: "sctp",
	}, nil, testNow)
	if err == nil {
		t.Fatal("unsupported Ping protocol was accepted")
	}
}

func TestNewTaskRejectsInvalidPlans(t *testing.T) {
	valid := Spec{Sources: []SourceSpec{{NodeName: "S1"}}, Targets: []TargetSpec{{Kind: "host", Input: "example.com"}}}
	tests := []struct {
		name   string
		mutate func(*Spec)
		field  string
	}{
		{"no sources", func(s *Spec) { s.Sources = nil }, "spec.sources"},
		{"no targets", func(s *Spec) { s.Targets = nil }, "spec.targets"},
		{"duplicate source", func(s *Spec) { s.Sources = append(s.Sources, s.Sources[0]) }, "duplicate"},
		{"blank source", func(s *Spec) { s.Sources[0].NodeName = " " }, "node_name"},
		{"bad host", func(s *Spec) { s.Targets[0].Input = "https://example.com" }, "hostname"},
		{"bad target kind", func(s *Spec) { s.Targets[0].Kind = "file" }, "unsupported"},
		{"HTTP userinfo", func(s *Spec) { s.Targets[0] = TargetSpec{Kind: "http", Input: "https://user:secret@example.com"} }, "userinfo"},
		{"count negative", func(s *Spec) { s.Count = -2 }, "spec.count"},
		{"count too large", func(s *Spec) { s.Count = 1001 }, "spec.count"},
		{"interval negative", func(s *Spec) { s.IntervalMS = -1 }, "spec.interval_ms"},
		{"timeout too large", func(s *Spec) { s.PacketTimeoutMS = 600001 }, "spec.pkt_timeout_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := valid
			spec.Sources = append([]SourceSpec(nil), valid.Sources...)
			spec.Targets = append([]TargetSpec(nil), valid.Targets...)
			tt.mutate(&spec)
			_, err := NewTask("task", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, spec, nil, testNow)
			if err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("error = %v, want field containing %q", err, tt.field)
			}
			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("error type = %T, want ValidationError", err)
			}
		})
	}
}

func TestNewTaskRejectsCellFanoutBeforeAllocation(t *testing.T) {
	spec := Spec{Targets: []TargetSpec{{Kind: "host", Input: "example.com"}}}
	for i := 0; i < MaxTaskCells+1; i++ {
		spec.Sources = append(spec.Sources, SourceSpec{NodeName: fmt.Sprintf("S%d", i)})
	}
	_, err := NewTask("task", Owner{OwnerID: "subject:1", Subject: "1"}, KindPing, spec, nil, testNow)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected fanout limit, got %v", err)
	}
}

func TestTaskLifecycleTransitions(t *testing.T) {
	task := newTestTask(t, 1, 1)
	mustTransition := func(to Status) {
		t.Helper()
		if err := task.Transition(to, nil, testNow); err != nil {
			t.Fatalf("transition %s: %v", to, err)
		}
	}
	mustTransition(StatusRunning)
	if task.StartedAt == nil {
		t.Fatal("running must record started_at")
	}
	mustTransition(StatusPausing)
	mustTransition(StatusPaused)
	oldGeneration := task.Generation
	if err := task.ApplyDesiredState(DesiredRunning, testNow.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if task.Status != StatusPending || task.Generation != oldGeneration+1 {
		t.Fatalf("resume did not fence a new generation: %+v", task)
	}
	mustTransition(StatusRunning)
	mustTransition(StatusCompleted)
	if task.FinishedAt == nil {
		t.Fatal("terminal transition must record finished_at")
	}
	if err := task.ApplyDesiredState(DesiredRunning, testNow); !errors.Is(err, ErrConflict) {
		t.Fatalf("terminal resume = %v, want conflict", err)
	}
	if task.DeletionState != DeletionActive {
		t.Fatal("completion must not delete task")
	}
}

func TestPauseAndCancelMatrix(t *testing.T) {
	tests := []struct {
		name       string
		start      Status
		desired    DesiredState
		wantStatus Status
		wantErr    error
	}{
		{"pending pause", StatusPending, DesiredPaused, StatusPausing, nil},
		{"running pause", StatusRunning, DesiredPaused, StatusPausing, nil},
		{"paused pause idempotent", StatusPaused, DesiredPaused, StatusPaused, nil},
		{"pending cancel", StatusPending, DesiredCancelled, StatusCancelling, nil},
		{"paused cancel direct", StatusPaused, DesiredCancelled, StatusCancelled, nil},
		{"cancelled cancel idempotent", StatusCancelled, DesiredCancelled, StatusCancelled, nil},
		{"completed pause", StatusCompleted, DesiredPaused, StatusCompleted, ErrConflict},
		{"failed resume", StatusFailed, DesiredRunning, StatusFailed, ErrConflict},
		{"completed cancel", StatusCompleted, DesiredCancelled, StatusCompleted, ErrConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := newTestTask(t, 1, 1)
			task.Status = tt.start
			err := task.ApplyDesiredState(tt.desired, testNow)
			if !errors.Is(err, tt.wantErr) || task.Status != tt.wantStatus {
				t.Fatalf("status=%s err=%v, want status=%s err=%v", task.Status, err, tt.wantStatus, tt.wantErr)
			}
			if !tt.wantStatus.Terminal() && task.DeletionState != DeletionActive {
				t.Fatal("nonterminal transition changed deletion state")
			}
		})
	}
}

func TestErrorValidationDoesNotInventAttribution(t *testing.T) {
	valid := Error{Code: "reply_timeout", Message: "no reply", Source: "agent", Attribution: "unknown", Confidence: "unattributed", Stage: "receive", Scope: "observation", Terminal: true, RetryHint: "unknown"}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	invalid := valid
	invalid.Confidence = "confirmed"
	if err := invalid.Validate(); err == nil {
		t.Fatal("unknown attribution with confirmed confidence must fail")
	}
	warning := valid
	warning.Terminal = true
	event := probe(newTestTask(t, 1, 1), "S1/T000001", 1, 1, 0, true, "ok")
	event.Warnings = []Error{warning}
	if err := event.ValidateCommitted(); err == nil || !strings.Contains(err.Error(), "non-terminal") {
		t.Fatalf("terminal warning accepted: %v", err)
	}
}

func TestCommittedEventIdentityAndCellValidation(t *testing.T) {
	task := newTestTask(t, 1, 1)
	tests := []struct {
		name   string
		mutate func(*TaskEvent)
	}{
		{"wrong event ID", func(e *TaskEvent) { e.EventID = "other:1" }},
		{"zero stream sequence", func(e *TaskEvent) { e.StreamSeq = 0 }},
		{"missing persistence time", func(e *TaskEvent) { e.PersistedAt = time.Time{} }},
		{"unversioned type", func(e *TaskEvent) { e.Type = "probe.icmp.result" }},
		{"bad operation ID", func(e *TaskEvent) { e.Operation.OperationID = "wrong" }},
		{"wrong cell key", func(e *TaskEvent) { e.Cell.CellKey = "other/T000001" }},
		{"zero sample", func(e *TaskEvent) {
			e.Cell.SampleSeq = 0
			e.Operation.OperationID = OperationID(e.TaskID, e.Cell.CellKey, 0)
		}},
		{"negative observation", func(e *TaskEvent) { e.Operation.ObservationSeq = -1 }},
		{"null payload", func(e *TaskEvent) { e.Payload = json.RawMessage(`null`) }},
		{"array payload", func(e *TaskEvent) { e.Payload = json.RawMessage(`[]`) }},
		{"invalid JSON", func(e *TaskEvent) { e.Payload = json.RawMessage(`{`) }},
		{"blank agent event ID", func(e *TaskEvent) { id := " "; e.AgentEventID = &id }},
		{"bad outcome", func(e *TaskEvent) { e.Outcome.Status = "success" }},
		{"probe fields on task event", func(e *TaskEvent) { e.Category = CategoryTask; e.Type = "task.state_changed.v1" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			event := probe(task, "S1/T000001", 1, 1, 0, true, "ok")
			tt.mutate(&event)
			if err := event.ValidateCommitted(); err == nil {
				t.Fatal("invalid committed event was accepted")
			}
		})
	}
}

func TestBuildKeyframeTwoByThreeDesignExample(t *testing.T) {
	task := newTestTask(t, 2, 3)
	task.LastEventSeq = 10
	events := []TaskEvent{
		probe(task, "S1/T000001", 2, 1, 0, true, "ok"),
		probe(task, "S1/T000002", 4, 2, 0, true, "timeout"),
		probe(task, "S1/T000001", 8, 3, 0, true, "ok"),
		probe(task, "S2/T000001", 6, 4, 0, true, "ok"),
		probe(task, "S2/T000001", 9, 2, 0, true, "timeout"),
		probe(task, "S2/T000002", 3, 1, 0, false, "pending"),
		probe(task, "S2/T000002", 7, 1, 0, true, "refused"),
		probe(task, "S2/T000003", 10, 5, 0, false, "pending"),
	}
	// Deliberately shuffle arrival to prove result does not depend on input order.
	ordered := []TaskEvent{events[4], events[0], events[7], events[2], events[5], events[1], events[6], events[3]}
	frame, err := BuildKeyframe(task, ordered, 10, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Coverage != (KeyframeCoverage{ExpectedCells: 6, PresentCells: 5, Complete: false}) {
		t.Fatalf("coverage = %+v", frame.Coverage)
	}
	wantSeq := map[string]int64{"S1/T000001": 8, "S1/T000002": 4, "S2/T000001": 6, "S2/T000002": 7, "S2/T000003": 10}
	if len(frame.Cells) != len(wantSeq) {
		t.Fatalf("got %d cells", len(frame.Cells))
	}
	for i, cell := range frame.Cells {
		if cell.Event.StreamSeq != wantSeq[cell.CellKey] {
			t.Errorf("cell %s selected seq %d, want %d", cell.CellKey, cell.Event.StreamSeq, wantSeq[cell.CellKey])
		}
		if cell.CellKey != task.Plan.Cells[i].CellKey && i > 0 {
			// Missing S1/T000003 means indexes no longer align; explicit order check below is authoritative.
			continue
		}
	}
	gotOrder := make([]string, 0, len(frame.Cells))
	for _, cell := range frame.Cells {
		gotOrder = append(gotOrder, cell.CellKey)
	}
	wantOrder := []string{"S1/T000001", "S1/T000002", "S2/T000001", "S2/T000002", "S2/T000003"}
	if fmt.Sprint(gotOrder) != fmt.Sprint(wantOrder) {
		t.Fatalf("cell order = %v, want %v", gotOrder, wantOrder)
	}
}

func TestKeyframeRankTieBreakersAndHistoricalWatermark(t *testing.T) {
	task := newTestTask(t, 1, 1)
	task.LastEventSeq = 12
	cell := "S1/T000001"
	newerPending := probe(task, cell, 20, 3, 0, false, "pending")
	oldFinal := probe(task, cell, 30, 2, 100, true, "ok")
	sameSampleFinal := probe(task, cell, 10, 3, 0, true, "timeout")
	higherObservation := probe(task, cell, 11, 3, 2, true, "ok")
	laterCommit := probe(task, cell, 12, 3, 2, true, "ok")
	events := []TaskEvent{oldFinal, newerPending, sameSampleFinal, higherObservation, laterCommit}
	frame, err := BuildKeyframe(task, events, 12, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := frame.Cells[0].Event.StreamSeq; got != 12 {
		t.Fatalf("selected seq %d, want final/observation/stream tie-break winner 12", got)
	}
	historical, err := BuildKeyframe(task, events, 10, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := historical.Cells[0].Event.StreamSeq; got != 10 {
		t.Fatalf("historical frame selected %d, want 10", got)
	}
	excluded := laterCommit
	excluded.MatrixEligible = false
	frame, err = BuildKeyframe(task, []TaskEvent{excluded}, 12, testNow)
	if err != nil || len(frame.Cells) != 0 {
		t.Fatalf("non-eligible event produced cell: %+v, %v", frame, err)
	}
	task.LastEventSeq = 12
	if _, err := BuildKeyframe(task, events, 13, testNow); !errors.Is(err, ErrConflict) {
		t.Fatalf("future watermark = %v, want conflict", err)
	}
}

func TestCompareRankRejectsCrossCellAndCrossTask(t *testing.T) {
	task := newTestTask(t, 2, 2)
	a := probe(task, "S1/T000001", 1, 1, 0, true, "ok")
	b := probe(task, "S1/T000002", 2, 1, 0, true, "ok")
	if _, err := CompareRank(a, b); err == nil {
		t.Fatal("cross-cell comparison accepted")
	}
	b.Cell.CellKey = a.Cell.CellKey
	b.TaskID = "another"
	if _, err := CompareRank(a, b); err == nil {
		t.Fatal("cross-task comparison accepted")
	}
}

func TestDisplayedCellPermutationsConverge(t *testing.T) {
	task := newTestTask(t, 1, 1)
	snapshot := probe(task, "S1/T000001", 5, 2, 0, true, "ok")
	liveOld := probe(task, "S1/T000001", 8, 1, 0, true, "timeout")
	liveNew := probe(task, "S1/T000001", 7, 3, 0, false, "pending")
	for _, tt := range []struct {
		name     string
		snapshot *TaskEvent
		live     *TaskEvent
		wantSeq  int64
	}{
		{"old live cannot replace snapshot", &snapshot, &liveOld, 5},
		{"old snapshot cannot replace new live", &liveOld, &liveNew, 7},
		{"new pending supersedes old final", &snapshot, &liveNew, 7},
		{"same event is idempotent", &snapshot, &snapshot, 5},
		{"only live", nil, &liveNew, 7},
		{"only snapshot", &snapshot, nil, 5},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DisplayedCell(tt.snapshot, tt.live)
			if err != nil || got == nil || got.StreamSeq != tt.wantSeq {
				t.Fatalf("got %+v, err=%v, want seq %d", got, err, tt.wantSeq)
			}
		})
	}
}

func TestStreamMessageRoundTripAndStrictDecode(t *testing.T) {
	event := probe(newTestTask(t, 1, 1), "S1/T000001", 1, 1, 0, true, "ok")
	message := StreamMessage{ProtocolVersion: SchemaVersion, MessageType: "event.v1", TaskID: event.TaskID, SubscriptionID: "sub", Event: &event}
	encoded, err := EncodeStreamMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeStreamMessage(encoded)
	if err != nil || decoded.Event.EventID != event.EventID {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}
	for _, malformed := range []string{
		`{"protocol_version":"1.0","message_type":"stream.ack.v1","task_id":"t","subscription_id":"s","unknown":1}`,
		`{"protocol_version":"1.0","message_type":"stream.ack.v1","task_id":"t","subscription_id":"s"} {}`,
		`{"protocol_version":"1.0","message_type":"event.v1","task_id":"t","subscription_id":"s"}`,
	} {
		if _, err := DecodeStreamMessage([]byte(malformed)); err == nil {
			t.Errorf("malformed message accepted: %s", malformed)
		}
	}
}

func TestControlMessageRequiredFields(t *testing.T) {
	base := StreamMessage{ProtocolVersion: SchemaVersion, TaskID: "task", SubscriptionID: "sub"}
	for _, messageType := range []string{"stream.ready.v1", "stream.ack.v1", "stream.heartbeat.v1", "stream.error.v1", "stream.end.v1"} {
		message := base
		message.MessageType = messageType
		if err := message.Validate(); err == nil {
			t.Errorf("%s without required fields was accepted", messageType)
		}
	}
	ack := base
	ack.MessageType = "stream.ack.v1"
	ack.AckedStreamSeq = int64PointerForTest(0)
	if err := ack.Validate(); err != nil {
		t.Fatalf("valid ack rejected: %v", err)
	}
}

func int64PointerForTest(value int64) *int64 { return &value }

func TestStreamMessageSizeLimit(t *testing.T) {
	event := probe(newTestTask(t, 1, 1), "S1/T000001", 1, 1, 0, true, "ok")
	event.Payload = json.RawMessage(`{"data":"` + strings.Repeat("x", MaxStreamMessageBytes) + `"}`)
	message := StreamMessage{ProtocolVersion: SchemaVersion, MessageType: "event.v1", TaskID: event.TaskID, SubscriptionID: "sub", Event: &event}
	if _, err := EncodeStreamMessage(message); err == nil {
		t.Fatal("oversized event message accepted")
	}
	if _, err := DecodeStreamMessage(make([]byte, MaxStreamMessageBytes+1)); err == nil {
		t.Fatal("oversized wire message accepted")
	}
}
