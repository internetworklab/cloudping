package task

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// TransitionTask persists a state projection and its state_changed event atomically.
// Store implementations enforce the expected revision and generation at commit time.
func TransitionTask(ctx context.Context, store Store, taskID string, to Status, reason *Error) (Task, error) {
	current, err := store.GetTaskForIngestion(ctx, taskID)
	if err != nil {
		return Task{}, err
	}
	now := time.Now().UTC()
	updated := current
	if err := updated.Transition(to, reason, now); err != nil {
		return Task{}, err
	}
	if updated.Revision == current.Revision {
		return current, nil
	}
	payload, err := json.Marshal(StateChangePayload{FromState: current.Status, ToState: to, Reason: reason, Revision: updated.Revision})
	if err != nil {
		return Task{}, fmt.Errorf("marshal task state change: %w", err)
	}
	if _, err := store.AppendEvent(ctx, TaskEvent{
		SchemaVersion: SchemaVersion, TaskID: taskID, Generation: current.Generation, Category: CategoryTask,
		Type: "task.state_changed.v1", OccurredAt: &now, ReceivedAt: now, Payload: payload, Warnings: []Error{},
	}); err != nil {
		return Task{}, fmt.Errorf("persist task state change: %w", err)
	}
	return store.GetTaskForIngestion(ctx, taskID)
}
