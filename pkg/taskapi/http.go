package taskapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/pion/webrtc/v4"
)

type Config struct {
	// ICEServers is server-side only; ClientICEServers is filtered by Origin.
	ICEServers                  []webrtc.ICEServer
	ClientICEServers            []hubconfig.ICEServer
	ICETransportPolicy          webrtc.ICETransportPolicy
	SignalingTimeout            time.Duration
	HeartbeatInterval           time.Duration
	BufferedAmountHighWatermark uint64
	BufferedAmountLowWatermark  uint64
	WebRTCAPI                   *webrtc.API
	Sources                     source.Provider
	Executor                    task.Executor
}

type Hub struct {
	store           task.Store
	config          Config
	webrtcAPI       *webrtc.API
	mux             *http.ServeMux
	sessions        map[string]*rtcSession
	sessionMu       sync.Mutex
	closeOnce       sync.Once
	ctx             context.Context
	cancel          context.CancelFunc
	executors       sync.WaitGroup
	executorMu      sync.Mutex
	executorCancels map[string]context.CancelFunc
	executorClosing bool
}

func New(store task.Store, config Config) *Hub {
	if config.SignalingTimeout <= 0 {
		config.SignalingTimeout = 15 * time.Second
	}
	if config.HeartbeatInterval <= 0 {
		config.HeartbeatInterval = 15 * time.Second
	}
	if config.BufferedAmountHighWatermark == 0 {
		config.BufferedAmountHighWatermark = 4 * 1024 * 1024
	}
	if config.BufferedAmountLowWatermark == 0 || config.BufferedAmountLowWatermark >= config.BufferedAmountHighWatermark {
		config.BufferedAmountLowWatermark = config.BufferedAmountHighWatermark / 4
	}
	api := config.WebRTCAPI
	if api == nil {
		api = webrtc.NewAPI()
	}
	ctx, cancel := context.WithCancel(context.Background())
	hub := &Hub{store: store, config: config, webrtcAPI: api, sessions: make(map[string]*rtcSession), mux: http.NewServeMux(), ctx: ctx, cancel: cancel, executorCancels: make(map[string]context.CancelFunc)}
	hub.routes()
	return hub
}

func (h *Hub) routes() {
	h.mux.Handle("POST /v1/tasks", http.HandlerFunc(h.createTask))
	h.mux.Handle("GET /v1/tasks", http.HandlerFunc(h.listTasks))
	h.mux.Handle("GET /v1/sources", http.HandlerFunc(h.listSources))
	h.mux.Handle("GET /v1/tasks/{taskID}", http.HandlerFunc(h.getTask))
	h.mux.Handle("POST /v1/tasks/{taskID}/cancel", http.HandlerFunc(h.cancelTask))
	h.mux.Handle("GET /v1/tasks/{taskID}/events", http.HandlerFunc(h.getEvents))
	h.mux.Handle("GET /v1/tasks/{taskID}/events/stream", http.HandlerFunc(h.getEventStream))
	h.mux.Handle("GET /v1/tasks/{taskID}/keyframe", http.HandlerFunc(h.getKeyframe))
	h.mux.Handle("GET /v1/rtc/ice-servers", http.HandlerFunc(h.getICEServers))
	h.mux.Handle("POST /v1/tasks/{taskID}/rtc-sessions", http.HandlerFunc(h.createRTCSession))
	h.mux.Handle("DELETE /v1/rtc-sessions/{sessionID}", http.HandlerFunc(h.deleteRTCSession))
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

type problem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
	Code     string `json:"code"`
}

func writeProblem(w http.ResponseWriter, r *http.Request, err error) {
	status, code, title, detail := http.StatusInternalServerError, "internal_error", "Internal Server Error", "an internal operation failed"
	var validation *task.ValidationError
	switch {
	case errors.As(err, &validation):
		status, code, title, detail = http.StatusUnprocessableEntity, "invalid_argument", "Unprocessable Entity", validation.Error()
	case errors.Is(err, task.ErrNotFound):
		status, code, title, detail = http.StatusNotFound, "task_not_found", "Not Found", "task or session not found"
	case errors.Is(err, task.ErrGone):
		status, code, title, detail = http.StatusGone, "task_deleted", "Gone", "task has been deleted"
	case errors.Is(err, task.ErrConflict):
		status, code, title, detail = http.StatusConflict, "conflict", "Conflict", "request conflicts with current task state, idempotency record or event cursor"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		status, code, title, detail = http.StatusServiceUnavailable, "temporary_unavailable", "Service Unavailable", "operation did not complete in time"
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problem{Type: "about:blank", Title: title, Status: status, Detail: detail, Instance: r.URL.Path, Code: code})
}

func ownerFromRequest(r *http.Request) (task.Owner, error) {
	subject, _ := r.Context().Value(pkgutils.CtxKeySubjectId).(string)
	if subject == "" {
		return task.Owner{}, fmt.Errorf("authenticated owner required")
	}
	return task.Owner{OwnerID: "subject:" + subject, Subject: subject}, nil
}

func requireOwner(w http.ResponseWriter, r *http.Request) (task.Owner, bool) {
	owner, err := ownerFromRequest(r)
	if err != nil {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(problem{Type: "about:blank", Title: "Unauthorized", Status: http.StatusUnauthorized, Detail: "a stable authenticated subject is required", Instance: r.URL.Path, Code: "authenticated_owner_required"})
		return task.Owner{}, false
	}
	return owner, true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return &task.ValidationError{Field: "body", Message: "invalid or oversized JSON request: " + err.Error()}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return &task.ValidationError{Field: "body", Message: "exactly one JSON value is required"}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type createTaskRequest struct {
	Kind   task.Kind    `json:"kind"`
	Spec   task.Spec    `json:"spec"`
	Client *task.Client `json:"client,omitempty"`
}

func (h *Hub) createTask(w http.ResponseWriter, r *http.Request) {
	owner, ok := requireOwner(w, r)
	if !ok {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 255 {
		writeProblem(w, r, &task.ValidationError{Field: "Idempotency-Key", Message: "must contain 1 to 255 characters"})
		return
	}
	var request createTaskRequest
	if err := decodeJSON(w, r, &request, 1024*1024); err != nil {
		writeProblem(w, r, err)
		return
	}
	canonical, _ := json.Marshal(request)
	digest := sha256.Sum256(canonical)
	if normalizer, ok := h.config.Executor.(task.SpecNormalizer); ok {
		normalized, err := normalizer.NormalizeSpec(r.Context(), request.Kind, request.Spec)
		if err != nil {
			writeProblem(w, r, err)
			return
		}
		request.Spec = normalized
	}
	created, err := task.NewTask(uuid.NewString(), owner, request.Kind, request.Spec, request.Client, time.Now())
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	result, err := h.store.CreateTask(r.Context(), created, key, hex.EncodeToString(digest[:]))
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	if result.Created && h.config.Executor != nil {
		h.startExecutor(result.Task)
	}
	status := http.StatusOK
	if result.Created {
		status = http.StatusCreated
	}
	w.Header().Set("Location", "/v1/tasks/"+result.Task.TaskID)
	w.Header().Set("ETag", taskETag(result.Task))
	writeJSON(w, status, result.Task)
}

func taskETag(created task.Task) string {
	return `"` + created.TaskID + ":" + strconv.FormatInt(created.Revision, 10) + `"`
}

func (h *Hub) listSources(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireOwner(w, r); !ok {
		return
	}
	items := []source.Info{}
	if h.config.Sources != nil {
		var err error
		items, err = h.config.Sources.List(r.Context())
		if err != nil {
			writeProblem(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, source.Page{Items: items})
}

func (h *Hub) listTasks(w http.ResponseWriter, r *http.Request) {
	owner, ok := requireOwner(w, r)
	if !ok {
		return
	}
	query := task.TaskQuery{OwnerID: owner.OwnerID, Status: task.Status(r.URL.Query().Get("status"))}
	var err error
	if value := r.URL.Query().Get("limit"); value != "" {
		query.Limit, err = strconv.Atoi(value)
		if err != nil || query.Limit < 1 || query.Limit > 200 {
			writeProblem(w, r, &task.ValidationError{Field: "limit", Message: "must be between 1 and 200"})
			return
		}
	}
	if value := r.URL.Query().Get("cursor"); value != "" {
		cursor, decodeErr := task.DecodeTaskCursor(value)
		if decodeErr != nil {
			writeProblem(w, r, decodeErr)
			return
		}
		query.AfterCreatedAt, query.AfterTaskID = cursor.CreatedAt, cursor.TaskID
	}
	page, err := h.store.ListTasks(r.Context(), query)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Hub) ownedTask(w http.ResponseWriter, r *http.Request) (task.Task, bool) {
	owner, ok := requireOwner(w, r)
	if !ok {
		return task.Task{}, false
	}
	created, err := h.store.GetTask(r.Context(), r.PathValue("taskID"), owner.OwnerID)
	if err != nil {
		writeProblem(w, r, err)
		return task.Task{}, false
	}
	return created, true
}

func (h *Hub) getTask(w http.ResponseWriter, r *http.Request) {
	created, ok := h.ownedTask(w, r)
	if !ok {
		return
	}
	w.Header().Set("ETag", taskETag(created))
	writeJSON(w, http.StatusOK, created)
}

const cancelTransitionAttempts = 5

// Cancellation is idempotent: a concurrent event append or state change may
// conflict without making the requested cancellation invalid.
func transitionTaskForCancellation(ctx context.Context, store task.Store, taskID string, to task.Status) (task.Task, error) {
	var lastErr error
	for attempt := 0; attempt < cancelTransitionAttempts; attempt++ {
		updated, err := task.TransitionTask(ctx, store, taskID, to, nil)
		if err == nil {
			return updated, nil
		}
		if !errors.Is(err, task.ErrConflict) {
			return task.Task{}, err
		}
		lastErr = err
		current, getErr := store.GetTaskForIngestion(ctx, taskID)
		if getErr != nil {
			return task.Task{}, getErr
		}
		if current.Status == to || current.Status.Terminal() {
			return current, nil
		}
	}
	return task.Task{}, lastErr
}

func (h *Hub) cancelTask(w http.ResponseWriter, r *http.Request) {
	created, ok := h.ownedTask(w, r)
	if !ok {
		return
	}
	if created.Status.Terminal() {
		writeJSON(w, http.StatusOK, created)
		return
	}
	updated, err := transitionTaskForCancellation(r.Context(), h.store, created.TaskID, task.StatusCancelling)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	if updated.Status.Terminal() {
		w.Header().Set("ETag", taskETag(updated))
		writeJSON(w, http.StatusOK, updated)
		return
	}
	h.executorMu.Lock()
	cancel := h.executorCancels[created.TaskID]
	h.executorMu.Unlock()
	if cancel != nil {
		cancel()
	} else {
		updated, err = transitionTaskForCancellation(r.Context(), h.store, created.TaskID, task.StatusCancelled)
		if err != nil {
			writeProblem(w, r, err)
			return
		}
	}
	w.Header().Set("ETag", taskETag(updated))
	writeJSON(w, http.StatusOK, updated)
}

func queryNonNegative(r *http.Request, name string) (int64, error) {
	value := r.URL.Query().Get(name)
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 0 {
		return 0, &task.ValidationError{Field: name, Message: "must be a non-negative integer"}
	}
	return parsed, nil
}

func (h *Hub) getEvents(w http.ResponseWriter, r *http.Request) {
	created, ok := h.ownedTask(w, r)
	if !ok {
		return
	}
	after, err := queryNonNegative(r, "after_stream_seq")
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	before, err := queryNonNegative(r, "before_stream_seq")
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	if after > created.LastEventSeq || (before > 0 && before <= after) {
		writeProblem(w, r, fmt.Errorf("%w: invalid event range", task.ErrConflict))
		return
	}
	limit := 0
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil {
			writeProblem(w, r, &task.ValidationError{Field: "limit", Message: "must be an integer"})
			return
		}
	}
	page, err := h.store.ReadEvents(r.Context(), task.EventQuery{TaskID: created.TaskID, AfterStreamSeq: after, BeforeStreamSeq: before, Limit: limit, Category: task.EventCategory(r.URL.Query().Get("category")), CellKey: r.URL.Query().Get("cell_key")})
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Hub) readProbeEvents(ctx context.Context, taskID string, watermark int64) ([]task.TaskEvent, error) {
	var events []task.TaskEvent
	for after := int64(0); after < watermark; {
		page, err := h.store.ReadEvents(ctx, task.EventQuery{TaskID: taskID, AfterStreamSeq: after, BeforeStreamSeq: watermark + 1, Category: task.CategoryProbe, Limit: task.DefaultEventPageLimit})
		if err != nil {
			return nil, err
		}
		if len(page.Items) == 0 {
			break
		}
		events = append(events, page.Items...)
		after = page.Page.NextAfterStreamSeq
		if !page.Page.HasMore {
			break
		}
	}
	return events, nil
}

func (h *Hub) getKeyframe(w http.ResponseWriter, r *http.Request) {
	created, ok := h.ownedTask(w, r)
	if !ok {
		return
	}
	watermark := created.LastEventSeq
	var err error
	if r.URL.Query().Has("as_of_stream_seq") {
		watermark, err = queryNonNegative(r, "as_of_stream_seq")
		if err == nil && watermark > created.LastEventSeq {
			err = fmt.Errorf("%w: invalid event watermark", task.ErrConflict)
		}
		if err != nil {
			writeProblem(w, r, err)
			return
		}
	}
	events, err := h.readProbeEvents(r.Context(), created.TaskID, watermark)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	frame, err := task.BuildKeyframe(created, events, watermark, time.Now())
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, frame)
}

func (h *Hub) getEventStream(w http.ResponseWriter, r *http.Request) {
	created, ok := h.ownedTask(w, r)
	if !ok {
		return
	}
	after, err := queryNonNegative(r, "after_stream_seq")
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	follow := true
	if value := r.URL.Query().Get("follow"); value != "" {
		follow, err = strconv.ParseBool(value)
		if err != nil {
			writeProblem(w, r, &task.ValidationError{Field: "follow", Message: "must be true or false"})
			return
		}
	}
	if after > created.LastEventSeq {
		writeProblem(w, r, fmt.Errorf("%w: cursor exceeds committed watermark", task.ErrConflict))
		return
	}
	subscriptionID := uuid.NewString()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	wrote := false
	encoder := json.NewEncoder(w)
	err = ServeStream(r.Context(), h.store, created.TaskID, subscriptionID, after, follow, h.config.HeartbeatInterval, func(message task.StreamMessage) error {
		if !wrote {
			w.WriteHeader(http.StatusOK)
			wrote = true
		}
		if err := encoder.Encode(message); err != nil {
			return err
		}
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		return nil
	})
	if err != nil && r.Context().Err() == nil {
		if !wrote {
			writeProblem(w, r, err)
			return
		}
		_ = encoder.Encode(streamError(created.TaskID, subscriptionID, "subscription_interrupted", after))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}
}

func (h *Hub) getICEServers(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireOwner(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Origin")
	originValues := r.Header.Values("Origin")
	if len(originValues) > 1 {
		writeOriginProblem(w, r, "multiple Origin headers are not allowed")
		return
	}
	var origin *hubconfig.Origin
	if len(originValues) == 1 && originValues[0] != "" && originValues[0] != "null" {
		parsed, err := hubconfig.ParseOrigin(originValues[0])
		if err != nil {
			writeOriginProblem(w, r, "Origin must be one valid http(s) scheme/host/port origin")
			return
		}
		origin = &parsed
	}
	filtered, err := hubconfig.FilterClientICEServers(h.config.ClientICEServers, origin)
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	public := make([]hubconfig.PublicICEServer, 0, len(filtered))
	for _, server := range filtered {
		public = append(public, server.Public())
	}
	writeJSON(w, http.StatusOK, map[string]any{"ice_servers": public})
}

func writeOriginProblem(w http.ResponseWriter, r *http.Request, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(problem{Type: "about:blank", Title: "Bad Request", Status: http.StatusBadRequest, Detail: detail, Instance: r.URL.Path, Code: "invalid_origin"})
}
