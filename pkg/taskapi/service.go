package taskapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

var ErrAuthenticatedOwnerRequired = errors.New("authenticated owner required")

// OwnerFromContext returns the stable Task owner established by the public
// authentication middleware. All in-process adapters must use the same boundary
// as the HTTP Task API instead of accessing the store directly.
func OwnerFromContext(ctx context.Context) (task.Owner, error) {
	subject, _ := ctx.Value(pkgutils.CtxKeySubjectId).(string)
	if subject == "" {
		return task.Owner{}, ErrAuthenticatedOwnerRequired
	}
	return task.Owner{OwnerID: "subject:" + subject, Subject: subject}, nil
}

// CreateTaskRequest is the transport-neutral Task creation payload shared by
// the HTTP and MCP adapters.
type CreateTaskRequest struct {
	Kind   task.Kind    `json:"kind"`
	Spec   task.Spec    `json:"spec"`
	Client *task.Client `json:"client,omitempty"`
}

// CreateTask normalizes and persists a Task, starting its executor only when
// the idempotency record represents a newly created Task.
func (h *Hub) CreateTask(ctx context.Context, request CreateTaskRequest, idempotencyKey string) (task.CreateResult, error) {
	owner, err := OwnerFromContext(ctx)
	if err != nil {
		return task.CreateResult{}, err
	}
	if idempotencyKey == "" || len(idempotencyKey) > 255 {
		return task.CreateResult{}, &task.ValidationError{Field: "Idempotency-Key", Message: "must contain 1 to 255 characters"}
	}
	canonical, _ := json.Marshal(request)
	digest := sha256.Sum256(canonical)
	if normalizer, ok := h.config.Executor.(task.SpecNormalizer); ok {
		normalized, err := normalizer.NormalizeSpec(ctx, request.Kind, request.Spec)
		if err != nil {
			return task.CreateResult{}, err
		}
		request.Spec = normalized
	}
	created, err := task.NewTask(uuid.NewString(), owner, request.Kind, request.Spec, request.Client, time.Now())
	if err != nil {
		return task.CreateResult{}, err
	}
	result, err := h.store.CreateTask(ctx, created, idempotencyKey, hex.EncodeToString(digest[:]))
	if err != nil {
		return task.CreateResult{}, err
	}
	if result.Created && h.config.Executor != nil {
		h.startExecutor(result.Task)
	}
	return result, nil
}

// ListSources returns only sources visible to the authenticated owner.
func (h *Hub) ListSources(ctx context.Context) (source.Page, error) {
	if _, err := OwnerFromContext(ctx); err != nil {
		return source.Page{}, err
	}
	items := []source.Info{}
	if h.config.Sources != nil {
		var err error
		items, err = h.config.Sources.List(ctx)
		if err != nil {
			return source.Page{}, err
		}
	}
	return source.Page{Items: items}, nil
}

// GetTask enforces owner isolation before returning a Task.
func (h *Hub) GetTask(ctx context.Context, taskID string) (task.Task, error) {
	owner, err := OwnerFromContext(ctx)
	if err != nil {
		return task.Task{}, err
	}
	return h.store.GetTask(ctx, taskID, owner.OwnerID)
}

// CancelTask requests cancellation of the real executor, not merely a
// subscription or a local representation of the Task.
func (h *Hub) CancelTask(ctx context.Context, taskID string) (task.Task, error) {
	created, err := h.GetTask(ctx, taskID)
	if err != nil {
		return task.Task{}, err
	}
	if created.Status.Terminal() {
		return created, nil
	}
	updated, err := transitionTaskForCancellation(ctx, h.store, created.TaskID, task.StatusCancelling)
	if err != nil {
		return task.Task{}, err
	}
	if updated.Status.Terminal() {
		return updated, nil
	}
	h.executorMu.Lock()
	cancel := h.executorCancels[created.TaskID]
	h.executorMu.Unlock()
	if cancel != nil {
		cancel()
	} else {
		updated, err = transitionTaskForCancellation(ctx, h.store, created.TaskID, task.StatusCancelled)
		if err != nil {
			return task.Task{}, err
		}
	}
	return updated, nil
}

// ReadEventPage returns one page of committed events for an owned Task using an
// exact watermark (including zero). The response pins LatestStreamSeq to that
// snapshot so subsequent event appends cannot change this page's meaning.
func (h *Hub) ReadEventPage(ctx context.Context, taskID string, after, watermark int64, limit int) (task.EventPage, error) {
	created, err := h.GetTask(ctx, taskID)
	if err != nil {
		return task.EventPage{}, err
	}
	if after < 0 || after > created.LastEventSeq || watermark < after || watermark > created.LastEventSeq {
		return task.EventPage{}, fmt.Errorf("%w: invalid event range", task.ErrConflict)
	}
	if limit < 1 {
		return task.EventPage{}, &task.ValidationError{Field: "limit", Message: "must be positive"}
	}
	page, err := h.store.ReadEvents(ctx, task.EventQuery{TaskID: taskID, AfterStreamSeq: after, BeforeStreamSeq: watermark + 1, Limit: limit})
	if err != nil {
		return task.EventPage{}, err
	}
	page.Page.LatestStreamSeq = watermark
	return page, nil
}

// StreamEvents replays and follows the same durable event stream as HTTP
// NDJSON after checking Task ownership.
func (h *Hub) StreamEvents(ctx context.Context, taskID, subscriptionID string, after int64, follow bool, send SendMessage) error {
	created, err := h.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if after < 0 {
		return &task.ValidationError{Field: "after_stream_seq", Message: "must be a non-negative integer"}
	}
	if after > created.LastEventSeq {
		return fmt.Errorf("%w: cursor exceeds committed watermark", task.ErrConflict)
	}
	if subscriptionID == "" {
		subscriptionID = uuid.NewString()
	}
	return ServeStream(ctx, h.store, taskID, subscriptionID, after, follow, h.config.HeartbeatInterval, send)
}
