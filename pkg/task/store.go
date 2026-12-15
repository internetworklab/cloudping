package task

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound      = errors.New("task not found")
	ErrConflict      = errors.New("task conflict")
	ErrGone          = errors.New("task deleted")
	ErrCursorExpired = errors.New("event cursor expired")
	ErrSubscription  = errors.New("subscription failed")
)

type CreateResult struct {
	Task    Task
	Created bool
}

type TaskQuery struct {
	OwnerID        string
	Status         Status
	AfterCreatedAt time.Time
	AfterTaskID    string
	Limit          int
}

type TaskPage struct {
	Items      []Task  `json:"items"`
	NextCursor *string `json:"next_cursor,omitempty"`
}

type EventQuery struct {
	TaskID          string
	AfterStreamSeq  int64
	BeforeStreamSeq int64
	Limit           int
	Category        EventCategory
	CellKey         string
}

type EventPageInfo struct {
	Limit              int    `json:"limit"`
	FirstStreamSeq     *int64 `json:"first_stream_seq,omitempty"`
	LastStreamSeq      *int64 `json:"last_stream_seq,omitempty"`
	LatestStreamSeq    int64  `json:"latest_stream_seq"`
	HasMore            bool   `json:"has_more"`
	NextAfterStreamSeq int64  `json:"next_after_stream_seq"`
	HistoryComplete    bool   `json:"history_complete"`
}

type EventPage struct {
	TaskID string        `json:"task_id"`
	Items  []TaskEvent   `json:"items"`
	Page   EventPageInfo `json:"page"`
}

type Executor interface {
	Execute(ctx context.Context, created Task) error
}

// SpecNormalizer is an optional executor capability applied before an immutable plan is created.
type SpecNormalizer interface {
	NormalizeSpec(ctx context.Context, kind Kind, spec Spec) (Spec, error)
}

type Store interface {
	CreateTask(ctx context.Context, task Task, idempotencyKey, requestHash string) (CreateResult, error)
	GetTask(ctx context.Context, taskID, ownerID string) (Task, error)
	GetTaskForIngestion(ctx context.Context, taskID string) (Task, error)
	ListTasks(ctx context.Context, query TaskQuery) (TaskPage, error)
	AppendEvent(ctx context.Context, event TaskEvent) (TaskEvent, error)
	ReadEvents(ctx context.Context, query EventQuery) (EventPage, error)
	AllocateSampleSeq(ctx context.Context, taskID, cellKey string) (int64, error)
	Watch(ctx context.Context, taskID string, afterStreamSeq int64) (<-chan TaskEvent, <-chan error, error)
}

type TaskCursor struct {
	CreatedAt time.Time `json:"created_at"`
	TaskID    string    `json:"task_id"`
}

func EncodeTaskCursor(createdAt time.Time, taskID string) (string, error) {
	data, err := json.Marshal(TaskCursor{CreatedAt: createdAt.UTC(), TaskID: taskID})
	if err != nil {
		return "", fmt.Errorf("marshal task cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func DecodeTaskCursor(value string) (TaskCursor, error) {
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return TaskCursor{}, invalid("cursor", "invalid encoding")
	}
	var cursor TaskCursor
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.TaskID == "" || cursor.CreatedAt.IsZero() {
		return TaskCursor{}, invalid("cursor", "invalid content")
	}
	return cursor, nil
}
