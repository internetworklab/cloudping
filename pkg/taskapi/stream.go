package taskapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
)

type SendMessage func(task.StreamMessage) error

// ServeStream replays the durable log and then follows committed notifications.
// The watch is registered before the replay watermark is read so the replay/live
// handoff has no timing hole. Out-of-order notifications trigger database repair.
func ServeStream(ctx context.Context, store task.Store, taskID, subscriptionID string, after int64, follow bool, heartbeat time.Duration, send SendMessage) error {
	if after < 0 {
		return fmt.Errorf("after_stream_seq must be non-negative")
	}
	var live <-chan task.TaskEvent
	var watchErrs <-chan error
	if follow {
		var err error
		live, watchErrs, err = store.Watch(ctx, taskID, after)
		if err != nil {
			return fmt.Errorf("start committed event watch: %w", err)
		}
	}
	stored, err := store.GetTaskForIngestion(ctx, taskID)
	if err != nil {
		return err
	}
	if after > stored.LastEventSeq {
		return fmt.Errorf("%w: after_stream_seq exceeds committed watermark", task.ErrConflict)
	}
	watermark := stored.LastEventSeq
	next := after + 1
	latest := watermark
	historyComplete := true
	ready := task.StreamMessage{
		ProtocolVersion: task.SchemaVersion, MessageType: "stream.ready.v1", TaskID: taskID, SubscriptionID: subscriptionID,
		RequestedAfterStreamSeq: int64Pointer(after), NextStreamSeq: int64Pointer(next), LatestStreamSeq: &latest,
		HistoryComplete: &historyComplete,
		KeyframeURL:     "/api/v1/tasks/" + taskID + "/keyframe?as_of_stream_seq=" + strconv.FormatInt(after, 10),
	}
	if err := send(ready); err != nil {
		return err
	}

	terminalSeq := int64(0)
	deliver := func(event task.TaskEvent) error {
		if event.TaskID != taskID || event.StreamSeq != next {
			return fmt.Errorf("non-contiguous committed stream: got seq %d, want %d", event.StreamSeq, next)
		}
		copyEvent := event
		if err := send(task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "event.v1", TaskID: taskID, SubscriptionID: subscriptionID, Event: &copyEvent}); err != nil {
			return err
		}
		next++
		if isTerminalStateEvent(event) {
			terminalSeq = event.StreamSeq
		}
		return nil
	}
	replayThrough := func(target int64) error {
		for next <= target {
			page, err := store.ReadEvents(ctx, task.EventQuery{TaskID: taskID, AfterStreamSeq: next - 1, BeforeStreamSeq: target + 1, Limit: task.DefaultEventPageLimit})
			if err != nil {
				return fmt.Errorf("replay committed events: %w", err)
			}
			if len(page.Items) == 0 {
				return fmt.Errorf("committed event gap at seq %d", next)
			}
			for _, event := range page.Items {
				if event.StreamSeq > target {
					break
				}
				if err := deliver(event); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := replayThrough(watermark); err != nil {
		return err
	}
	sendEnd := func() error {
		latest := next - 1
		return send(task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.end.v1", TaskID: taskID, SubscriptionID: subscriptionID, LatestStreamSeq: &latest})
	}
	if stored.Status.Terminal() || terminalSeq > 0 {
		return sendEnd()
	}
	if !follow {
		return sendEnd()
	}
	if heartbeat <= 0 {
		heartbeat = 15 * time.Second
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err, ok := <-watchErrs:
			if !ok {
				watchErrs = nil
				continue
			}
			if err != nil {
				return err
			}
		case event, ok := <-live:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("committed event watch closed; resubscribe from seq %d", next-1)
			}
			if event.StreamSeq < next {
				continue
			}
			if event.StreamSeq > next {
				if err := replayThrough(event.StreamSeq - 1); err != nil {
					return err
				}
			}
			if event.StreamSeq == next {
				if err := deliver(event); err != nil {
					return err
				}
				if terminalSeq > 0 {
					return sendEnd()
				}
			}
		case now := <-ticker.C:
			stored, err := store.GetTaskForIngestion(ctx, taskID)
			if err != nil {
				return err
			}
			now = now.UTC()
			latest = stored.LastEventSeq
			if latest >= next {
				if err := replayThrough(latest); err != nil {
					return err
				}
			}
			if stored.Status.Terminal() {
				return sendEnd()
			}
			if err := send(task.StreamMessage{ProtocolVersion: task.SchemaVersion, MessageType: "stream.heartbeat.v1", TaskID: taskID, SubscriptionID: subscriptionID, ServerTime: &now, LatestStreamSeq: &latest}); err != nil {
				return err
			}
		}
	}
}

func int64Pointer(value int64) *int64 { return &value }

func isTerminalStateEvent(event task.TaskEvent) bool {
	if event.Category != task.CategoryTask || event.Type != "task.state_changed.v1" {
		return false
	}
	var change task.StateChangePayload
	return json.Unmarshal(event.Payload, &change) == nil && change.ToState.Terminal()
}

func streamError(taskID, subscriptionID, code string, resumeFrom int64) task.StreamMessage {
	return task.StreamMessage{
		ProtocolVersion: task.SchemaVersion, MessageType: "stream.error.v1", TaskID: taskID, SubscriptionID: subscriptionID,
		Code: code, Message: "subscription ended; reconnect from resume_from_stream_seq", ResumeFromStreamSeq: int64Pointer(resumeFrom),
	}
}
