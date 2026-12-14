package tasktest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
)

type Factory func(t *testing.T) task.Store

func RunStoreContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("create_idempotency_and_owner", func(t *testing.T) { testCreateIdempotency(t, factory(t)) })
	t.Run("task_cursor_pagination", func(t *testing.T) { testTaskPagination(t, factory(t)) })
	t.Run("concurrent_sequence_and_no_holes", func(t *testing.T) { testConcurrentSequence(t, factory(t)) })
	t.Run("agent_event_deduplication", func(t *testing.T) { testAgentDeduplication(t, factory(t)) })
	t.Run("sample_sequence_survives_generation", func(t *testing.T) { testSampleSequence(t, factory(t)) })
	t.Run("event_ranges_filters_and_pagination", func(t *testing.T) { testEventPagination(t, factory(t)) })
	t.Run("state_event_atomicity", func(t *testing.T) { testStateAtomicity(t, factory(t)) })
	t.Run("generation_fencing", func(t *testing.T) { testGenerationFencing(t, factory(t)) })
	t.Run("watch_only_committed_future_events", func(t *testing.T) { testWatch(t, factory(t)) })
}

func makeTask(t *testing.T, id string) task.Task {
	t.Helper()
	created, err := task.NewTask(id, task.Owner{OwnerID: "subject:owner", Subject: "owner"}, task.KindPing, task.Spec{
		Sources: []task.SourceSpec{{NodeName: "S1"}, {NodeName: "S2"}},
		Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}, {Kind: "host", Input: "192.0.2.2"}},
	}, nil, time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func createTask(t *testing.T, store task.Store, id string) task.Task {
	t.Helper()
	created := makeTask(t, id)
	result, err := store.CreateTask(context.Background(), created, "create-"+id, "hash-"+id)
	if err != nil {
		t.Fatal(err)
	}
	return result.Task
}

func probeEvent(created task.Task, cellIndex int, sampleSeq int64, agentID string) task.TaskEvent {
	cell := created.Plan.Cells[cellIndex]
	var source task.Source
	var target task.Target
	for _, candidate := range created.Plan.Sources {
		if candidate.SourceID == cell.SourceID {
			source = candidate
		}
	}
	for _, candidate := range created.Plan.Targets {
		if candidate.TargetID == cell.TargetID {
			target = candidate
		}
	}
	var agentIDPtr *string
	if agentID != "" {
		agentIDPtr = &agentID
	}
	return task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: created.Generation,
		Category: task.CategoryProbe, Type: "probe.icmp.result.v1", ReceivedAt: time.Now().UTC(),
		AgentEventID: agentIDPtr, Source: &source, Target: &target,
		Cell:      &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sampleSeq},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sampleSeq), Final: true},
		Outcome:   &task.Outcome{Status: "ok"}, MatrixEligible: true, Payload: json.RawMessage(`{"value":1}`), Warnings: []task.Error{},
	}
}

func testCreateIdempotency(t *testing.T, store task.Store) {
	created := makeTask(t, "task-idem")
	first, err := store.CreateTask(context.Background(), created, "same-key", "hash-a")
	if err != nil || !first.Created {
		t.Fatalf("first create = %+v, %v", first, err)
	}
	second, err := store.CreateTask(context.Background(), created, "same-key", "hash-a")
	if err != nil || second.Created || second.Task.TaskID != first.Task.TaskID {
		t.Fatalf("idempotent retry = %+v, %v", second, err)
	}
	if _, err := store.CreateTask(context.Background(), created, "same-key", "hash-b"); !errors.Is(err, task.ErrConflict) {
		t.Fatalf("different request with same key = %v, want conflict", err)
	}
	if _, err := store.GetTask(context.Background(), created.TaskID, "subject:other"); !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("cross-owner get = %v, want not found", err)
	}
}

func testTaskPagination(t *testing.T, store task.Store) {
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"task-c", "task-a", "task-b", "task-d"} {
		created := makeTask(t, id)
		created.CreatedAt = base
		created.TaskID = id
		if _, err := store.CreateTask(context.Background(), created, "key-"+id, "hash-"+id); err != nil {
			t.Fatal(err)
		}
		_ = i
	}
	first, err := store.ListTasks(context.Background(), task.TaskQuery{OwnerID: "subject:owner", Limit: 2})
	if err != nil || len(first.Items) != 2 || first.NextCursor == nil {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	if first.Items[0].TaskID != "task-d" || first.Items[1].TaskID != "task-c" {
		t.Fatalf("same-time descending ID order broken: %+v", first.Items)
	}
	cursor, err := task.DecodeTaskCursor(*first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.ListTasks(context.Background(), task.TaskQuery{OwnerID: "subject:owner", Limit: 2, AfterCreatedAt: cursor.CreatedAt, AfterTaskID: cursor.TaskID})
	if err != nil || len(second.Items) != 2 || second.NextCursor != nil {
		t.Fatalf("second page = %+v, %v", second, err)
	}
	if second.Items[0].TaskID != "task-b" || second.Items[1].TaskID != "task-a" {
		t.Fatalf("second page order = %+v", second.Items)
	}
}

func testConcurrentSequence(t *testing.T, store task.Store) {
	created := createTask(t, store, "task-concurrent")
	const count = 48
	committed := make(chan task.TaskEvent, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			event := probeEvent(created, i%len(created.Plan.Cells), int64(i/len(created.Plan.Cells)+1), fmt.Sprintf("agent-%03d", i))
			result, err := store.AppendEvent(context.Background(), event)
			if err != nil {
				errs <- err
				return
			}
			committed <- result
		}(i)
	}
	wg.Wait()
	close(committed)
	close(errs)
	for err := range errs {
		t.Errorf("append: %v", err)
	}
	seen := map[int64]string{}
	for event := range committed {
		if previous, exists := seen[event.StreamSeq]; exists {
			t.Errorf("seq %d used by both %s and %s", event.StreamSeq, previous, event.EventID)
		}
		seen[event.StreamSeq] = event.EventID
		if event.EventID != task.EventID(created.TaskID, event.StreamSeq) {
			t.Errorf("bad event identity %s", event.EventID)
		}
	}
	if len(seen) != count {
		t.Fatalf("committed %d events, want %d", len(seen), count)
	}
	for seq := int64(1); seq <= count; seq++ {
		if _, ok := seen[seq]; !ok {
			t.Errorf("committed sequence has a hole at %d", seq)
		}
	}
	stored, err := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.LastEventSeq != count {
		t.Fatalf("last_event_seq = %d, err=%v", stored.LastEventSeq, err)
	}
}

func testAgentDeduplication(t *testing.T, store task.Store) {
	created := createTask(t, store, "task-dedupe")
	input := probeEvent(created, 0, 1, "agent-operation-1-observation-0")
	first, err := store.AppendEvent(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.AppendEvent(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if second.EventID != first.EventID || second.StreamSeq != 1 {
		t.Fatalf("duplicate allocated a new event: first=%s second=%s", first.EventID, second.EventID)
	}
	other := probeEvent(created, 0, 2, "")
	other.AgentEventID = nil
	if _, err := store.AppendEvent(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	stored, _ := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if stored.LastEventSeq != 2 {
		t.Fatalf("dedupe changed last_event_seq to %d", stored.LastEventSeq)
	}
}

func testSampleSequence(t *testing.T, store task.Store) {
	created := createTask(t, store, "task-samples")
	cell := created.Plan.Cells[0].CellKey
	const count = 32
	values := make(chan int64, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, err := store.AllocateSampleSeq(context.Background(), created.TaskID, cell)
			if err != nil {
				t.Errorf("allocate: %v", err)
				return
			}
			values <- value
		}()
	}
	wg.Wait()
	close(values)
	seen := map[int64]bool{}
	for value := range values {
		if seen[value] {
			t.Errorf("duplicate sample_seq %d", value)
		}
		seen[value] = true
	}
	for i := int64(1); i <= count; i++ {
		if !seen[i] {
			t.Errorf("missing sample_seq %d", i)
		}
	}
	if _, err := store.AllocateSampleSeq(context.Background(), created.TaskID, "unknown"); err == nil {
		t.Fatal("unknown cell allocated sample sequence")
	}
}

func testEventPagination(t *testing.T, store task.Store) {
	created := createTask(t, store, "task-pages")
	for i := 0; i < 7; i++ {
		if _, err := store.AppendEvent(context.Background(), probeEvent(created, i%2, int64(i/2+1), fmt.Sprintf("event-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, AfterStreamSeq: 1, BeforeStreamSeq: 7, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].StreamSeq != 2 || page.Items[1].StreamSeq != 3 || !page.Page.HasMore || page.Page.NextAfterStreamSeq != 3 || page.Page.LatestStreamSeq != 7 {
		t.Fatalf("unexpected first page: %+v", page)
	}
	second, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, AfterStreamSeq: page.Page.NextAfterStreamSeq, BeforeStreamSeq: 7, Limit: 2})
	if err != nil || len(second.Items) != 2 || second.Items[1].StreamSeq != 5 {
		t.Fatalf("unexpected second page: %+v, %v", second, err)
	}
	filtered, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, CellKey: created.Plan.Cells[0].CellKey, Limit: 10})
	if err != nil || len(filtered.Items) != 4 {
		t.Fatalf("cell filter = %+v, %v", filtered, err)
	}
	for _, event := range filtered.Items {
		if event.Cell.CellKey != created.Plan.Cells[0].CellKey {
			t.Fatalf("cell filter leaked %s", event.Cell.CellKey)
		}
	}
	if filtered.Page.NextAfterStreamSeq != 7 {
		t.Fatalf("filtered cursor = %d, want last returned global seq 7", filtered.Page.NextAfterStreamSeq)
	}
	if _, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, AfterStreamSeq: 3, BeforeStreamSeq: 3}); err == nil {
		t.Fatal("empty inverted range accepted")
	}
}

func testStateAtomicity(t *testing.T, store task.Store) {
	created := createTask(t, store, "task-state")
	change := task.StateChangePayload{FromState: task.StatusPending, ToState: task.StatusRunning, Revision: 2}
	payload, _ := json.Marshal(change)
	event := task.TaskEvent{SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: 1, Category: task.CategoryTask, Type: "task.state_changed.v1", ReceivedAt: time.Now(), Payload: payload, Warnings: []task.Error{}}
	committed, err := store.AppendEvent(context.Background(), event)
	if err != nil || committed.StreamSeq != 1 {
		t.Fatalf("state append = %+v, %v", committed, err)
	}
	stored, err := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.Status != task.StatusRunning || stored.Revision != 2 || stored.LastEventSeq != 1 || stored.StartedAt == nil {
		t.Fatalf("state projection not committed atomically: %+v, %v", stored, err)
	}
	if _, err := store.AppendEvent(context.Background(), event); !errors.Is(err, task.ErrConflict) {
		t.Fatalf("stale state event = %v, want conflict", err)
	}
	stored, _ = store.GetTaskForIngestion(context.Background(), created.TaskID)
	if stored.LastEventSeq != 1 {
		t.Fatal("failed state transaction advanced sequence")
	}
}

func testGenerationFencing(t *testing.T, store task.Store) {
	created := makeTask(t, "task-fencing")
	created.Generation = 2
	if _, err := store.CreateTask(context.Background(), created, "fence-key", "fence-hash"); err != nil {
		t.Fatal(err)
	}
	// A late old-generation probe remains append-only history and is ranked by sample_seq.
	late := probeEvent(created, 0, 1, "late-old-generation")
	late.Generation = 1
	if _, err := store.AppendEvent(context.Background(), late); err != nil {
		t.Fatalf("late old-generation probe should be retained: %v", err)
	}
	future := probeEvent(created, 0, 2, "future-generation")
	future.Generation = 3
	if _, err := store.AppendEvent(context.Background(), future); !errors.Is(err, task.ErrConflict) {
		t.Fatalf("future generation = %v, want conflict", err)
	}
	change := task.StateChangePayload{FromState: task.StatusPending, ToState: task.StatusRunning, Revision: 2}
	payload, _ := json.Marshal(change)
	stateEvent := task.TaskEvent{SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: 1, Category: task.CategoryTask, Type: "task.state_changed.v1", ReceivedAt: time.Now(), Payload: payload, Warnings: []task.Error{}}
	if _, err := store.AppendEvent(context.Background(), stateEvent); !errors.Is(err, task.ErrConflict) {
		t.Fatalf("old-generation state change = %v, want conflict", err)
	}
	stored, _ := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if stored.Status != task.StatusPending || stored.LastEventSeq != 1 {
		t.Fatalf("fencing failure changed task projection: %+v", stored)
	}
}

func testWatch(t *testing.T, store task.Store) {
	created := createTask(t, store, "task-watch")
	if _, err := store.AppendEvent(context.Background(), probeEvent(created, 0, 1, "before-watch")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, errs, err := store.Watch(ctx, created.TaskID, 1)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := store.AppendEvent(context.Background(), probeEvent(created, 0, 2, "after-watch"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-events:
		if got.EventID != committed.EventID || got.PersistedAt.IsZero() {
			t.Fatalf("watched event = %+v", got)
		}
	case err := <-errs:
		t.Fatalf("watch error: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for committed watch event")
	}
	page, err := store.ReadEvents(context.Background(), task.EventQuery{TaskID: created.TaskID, AfterStreamSeq: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].EventID != committed.EventID {
		t.Fatalf("replay after cursor = %+v, %v", page, err)
	}
}

func SortedEventIDs(events []task.TaskEvent) []string {
	ids := make([]string, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.EventID)
	}
	sort.Strings(ids)
	return ids
}
