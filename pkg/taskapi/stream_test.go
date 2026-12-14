package taskapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
)

func streamFixture(t *testing.T) (task.Store, task.Task) {
	t.Helper()
	store := task.NewMemoryStore()
	created, err := task.NewTask("stream-task", task.Owner{OwnerID: "subject:owner", Subject: "owner"}, task.KindPing, task.Spec{Sources: []task.SourceSpec{{NodeName: "S1"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.CreateTask(context.Background(), created, "key", "hash")
	if err != nil {
		t.Fatal(err)
	}
	return store, result.Task
}

func appendStreamProbe(t *testing.T, store task.Store, created task.Task, sample int64) task.TaskEvent {
	t.Helper()
	cell := created.Plan.Cells[0]
	source := created.Plan.Sources[0]
	target := created.Plan.Targets[0]
	event, err := store.AppendEvent(context.Background(), task.TaskEvent{
		SchemaVersion: task.SchemaVersion, TaskID: created.TaskID, Generation: 1, Category: task.CategoryProbe,
		Type: "probe.icmp.result.v1", ReceivedAt: time.Now(), Source: &source, Target: &target,
		Cell:      &task.CellPosition{CellKey: cell.CellKey, SampleSeq: sample},
		Operation: &task.Operation{OperationID: task.OperationID(created.TaskID, cell.CellKey, sample), Final: true},
		Outcome:   &task.Outcome{Status: "ok"}, MatrixEligible: true, Payload: json.RawMessage(`{}`), Warnings: []task.Error{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func receiveMessage(t *testing.T, messages <-chan task.StreamMessage) task.StreamMessage {
	t.Helper()
	select {
	case message := <-messages:
		return message
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stream message")
		return task.StreamMessage{}
	}
}

func TestServeStreamBoundedReplayEndsAtWatermark(t *testing.T) {
	store, created := streamFixture(t)
	for i := int64(1); i <= 3; i++ {
		appendStreamProbe(t, store, created, i)
	}
	messages := make(chan task.StreamMessage, 8)
	err := ServeStream(context.Background(), store, created.TaskID, "sub", 1, false, time.Second, func(message task.StreamMessage) error {
		messages <- message
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ready := receiveMessage(t, messages)
	if ready.MessageType != "stream.ready.v1" || *ready.LatestStreamSeq != 3 || *ready.NextStreamSeq != 2 {
		t.Fatalf("ready = %+v", ready)
	}
	for want := int64(2); want <= 3; want++ {
		message := receiveMessage(t, messages)
		if message.Event == nil || message.Event.StreamSeq != want {
			t.Fatalf("event = %+v, want seq %d", message, want)
		}
	}
	end := receiveMessage(t, messages)
	if end.MessageType != "stream.end.v1" || *end.LatestStreamSeq != 3 {
		t.Fatalf("end = %+v", end)
	}
}

func TestServeStreamReplayLiveHandoff(t *testing.T) {
	store, created := streamFixture(t)
	appendStreamProbe(t, store, created, 1)
	ctx, cancel := context.WithCancel(context.Background())
	messages := make(chan task.StreamMessage, 16)
	done := make(chan error, 1)
	go func() {
		done <- ServeStream(ctx, store, created.TaskID, "sub", 0, true, time.Hour, func(message task.StreamMessage) error {
			messages <- message
			return nil
		})
	}()
	if got := receiveMessage(t, messages).MessageType; got != "stream.ready.v1" {
		t.Fatalf("first message = %s", got)
	}
	if got := receiveMessage(t, messages).Event.StreamSeq; got != 1 {
		t.Fatalf("replayed seq = %d", got)
	}
	appendStreamProbe(t, store, created, 2)
	if got := receiveMessage(t, messages).Event.StreamSeq; got != 2 {
		t.Fatalf("live seq = %d", got)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type gapRepairStore struct {
	task.Store
	created task.Task
	live    chan task.TaskEvent
}

func (s *gapRepairStore) GetTaskForIngestion(ctx context.Context, taskID string) (task.Task, error) {
	stored, err := s.Store.GetTaskForIngestion(ctx, taskID)
	if err == nil {
		stored.LastEventSeq = 1
	}
	return stored, err
}

func (s *gapRepairStore) Watch(ctx context.Context, taskID string, after int64) (<-chan task.TaskEvent, <-chan error, error) {
	return s.live, make(chan error), nil
}

func TestServeStreamRepairsOutOfOrderLiveNotificationFromDatabase(t *testing.T) {
	store, created := streamFixture(t)
	first := appendStreamProbe(t, store, created, 1)
	second := appendStreamProbe(t, store, created, 2)
	third := appendStreamProbe(t, store, created, 3)
	_ = first
	_ = second
	wrapped := &gapRepairStore{Store: store, created: created, live: make(chan task.TaskEvent, 1)}
	messages := make(chan task.StreamMessage, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ServeStream(ctx, wrapped, created.TaskID, "sub", 0, true, time.Hour, func(message task.StreamMessage) error {
			if message.MessageType == "event.v1" && message.Event.StreamSeq == 1 {
				wrapped.live <- third
			}
			messages <- message
			return nil
		})
	}()
	if got := receiveMessage(t, messages).MessageType; got != "stream.ready.v1" {
		t.Fatalf("first message = %s", got)
	}
	for want := int64(1); want <= 3; want++ {
		message := receiveMessage(t, messages)
		if message.Event == nil || message.Event.StreamSeq != want {
			t.Fatalf("message = %+v, want contiguous seq %d", message, want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSubscriptionFailureDoesNotCancelOrDeleteTask(t *testing.T) {
	store, created := streamFixture(t)
	sentinel := errors.New("consumer stopped")
	err := ServeStream(context.Background(), store, created.TaskID, "sub", 0, false, time.Second, func(message task.StreamMessage) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("send error = %v", err)
	}
	stored, err := store.GetTaskForIngestion(context.Background(), created.TaskID)
	if err != nil || stored.DeletionState != task.DeletionActive || stored.DesiredState != task.DesiredRunning {
		t.Fatalf("subscription failure mutated task: %+v, %v", stored, err)
	}
	appendStreamProbe(t, store, created, 1)
	if stored, _ := store.GetTaskForIngestion(context.Background(), created.TaskID); stored.LastEventSeq != 1 {
		t.Fatal("task stopped accepting committed events after subscription failure")
	}
}

func TestServeStreamRejectsFutureCursor(t *testing.T) {
	store, created := streamFixture(t)
	err := ServeStream(context.Background(), store, created.TaskID, "sub", 1, false, time.Second, func(task.StreamMessage) error { return nil })
	if !errors.Is(err, task.ErrConflict) {
		t.Fatalf("future cursor = %v, want conflict", err)
	}
}

func TestStreamErrorCarriesResumeCursor(t *testing.T) {
	message := streamError("task", "sub", "subscription_interrupted", 42)
	if message.ResumeFromStreamSeq == nil || *message.ResumeFromStreamSeq != 42 || message.TaskID != "task" {
		t.Fatalf("error message = %+v", message)
	}
	encoded, err := task.EncodeStreamMessage(message)
	if err != nil || len(encoded) == 0 {
		t.Fatalf("stream error does not satisfy wire contract: %v", err)
	}
}

func ExampleServeStream() {
	// Both NDJSON and DataChannel call ServeStream; only SendMessage differs.
	fmt.Println("ready -> event.v1 -> stream.end.v1")
	// Output: ready -> event.v1 -> stream.end.v1
}
