package task

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type idempotencyRecord struct {
	RequestHash string
	TaskID      string
}

type memoryWatcher struct {
	events chan TaskEvent
	errs   chan error
	after  int64
}

// MemoryStore is a deterministic test and local-development implementation of Store.
// It provides the same sequence and idempotency semantics without external services.
type MemoryStore struct {
	mu          sync.Mutex
	tasks       map[string]Task
	events      map[string][]TaskEvent
	nextSamples map[string]int64
	idempotency map[string]idempotencyRecord
	watchers    map[string]map[int]*memoryWatcher
	nextWatcher int
	clock       func() time.Time
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		tasks: make(map[string]Task), events: make(map[string][]TaskEvent), nextSamples: make(map[string]int64),
		idempotency: make(map[string]idempotencyRecord), watchers: make(map[string]map[int]*memoryWatcher),
		clock: time.Now,
	}
}

func (s *MemoryStore) SetClock(clock func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock = clock
}

func cloneJSON[T any](value T) T {
	data, _ := json.Marshal(value)
	var clone T
	_ = json.Unmarshal(data, &clone)
	return clone
}

func idempotencyKey(ownerID, key string) string { return ownerID + "\x00" + key }

func (s *MemoryStore) CreateTask(ctx context.Context, task Task, key, requestHash string) (CreateResult, error) {
	if err := ctx.Err(); err != nil {
		return CreateResult{}, err
	}
	if key == "" || len(key) > 255 || requestHash == "" {
		return CreateResult{}, invalid("idempotency", "key and request hash are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idemID := idempotencyKey(task.Owner.OwnerID, key)
	if record, ok := s.idempotency[idemID]; ok {
		if record.RequestHash != requestHash {
			return CreateResult{}, fmt.Errorf("%w: idempotency key was used for another request", ErrConflict)
		}
		return CreateResult{Task: cloneJSON(s.tasks[record.TaskID]), Created: false}, nil
	}
	if _, ok := s.tasks[task.TaskID]; ok {
		return CreateResult{}, fmt.Errorf("%w: task ID already exists", ErrConflict)
	}
	s.tasks[task.TaskID] = cloneJSON(task)
	s.idempotency[idemID] = idempotencyRecord{RequestHash: requestHash, TaskID: task.TaskID}
	for _, cell := range task.Plan.Cells {
		s.nextSamples[task.TaskID+"\x00"+cell.CellKey] = 1
	}
	return CreateResult{Task: cloneJSON(task), Created: true}, nil
}

func (s *MemoryStore) GetTask(ctx context.Context, taskID, ownerID string) (Task, error) {
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok || task.Owner.OwnerID != ownerID || task.DeletionState != DeletionActive {
		return Task{}, ErrNotFound
	}
	return cloneJSON(task), nil
}

func (s *MemoryStore) GetTaskForIngestion(ctx context.Context, taskID string) (Task, error) {
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok || task.DeletionState != DeletionActive {
		return Task{}, ErrNotFound
	}
	return cloneJSON(task), nil
}

func (s *MemoryStore) ListTasks(ctx context.Context, query TaskQuery) (TaskPage, error) {
	if err := ctx.Err(); err != nil {
		return TaskPage{}, err
	}
	limit := normalizeTaskLimit(query.Limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]Task, 0)
	for _, task := range s.tasks {
		if task.Owner.OwnerID != query.OwnerID || task.DeletionState != DeletionActive || (query.Status != "" && task.Status != query.Status) {
			continue
		}
		if !query.AfterCreatedAt.IsZero() {
			if task.CreatedAt.After(query.AfterCreatedAt) || (task.CreatedAt.Equal(query.AfterCreatedAt) && task.TaskID >= query.AfterTaskID) {
				continue
			}
		}
		items = append(items, cloneJSON(task))
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].TaskID > items[j].TaskID
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	page := TaskPage{Items: make([]Task, 0, min(limit, len(items)))}
	if len(items) > limit {
		items = items[:limit]
		cursor, _ := EncodeTaskCursor(items[len(items)-1].CreatedAt, items[len(items)-1].TaskID)
		page.NextCursor = &cursor
	}
	page.Items = append(page.Items, items...)
	return page, nil
}

func normalizeTaskLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	return min(limit, 200)
}

func (s *MemoryStore) AppendEvent(ctx context.Context, event TaskEvent) (TaskEvent, error) {
	if err := event.ValidateForAppend(); err != nil {
		return TaskEvent{}, err
	}
	if err := ctx.Err(); err != nil {
		return TaskEvent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[event.TaskID]
	if !ok {
		return TaskEvent{}, ErrNotFound
	}
	if task.DeletionState != DeletionActive {
		return TaskEvent{}, ErrGone
	}
	if event.Generation > task.Generation {
		return TaskEvent{}, fmt.Errorf("%w: event generation exceeds current task generation", ErrConflict)
	}
	if event.AgentEventID != nil && *event.AgentEventID != "" && event.Category == CategoryProbe {
		for _, existing := range s.events[event.TaskID] {
			if existing.AgentEventID != nil && *existing.AgentEventID == *event.AgentEventID && existing.Generation == event.Generation && existing.Source != nil && event.Source != nil && existing.Source.SourceID == event.Source.SourceID {
				return cloneJSON(existing), nil
			}
		}
	}
	if event.Category == CategoryProbe && !planHasCell(task.Plan, event.Cell.CellKey) {
		return TaskEvent{}, invalid("event.cell.cell_key", "cell is not present in the immutable plan")
	}
	if event.Type == "task.state_changed.v1" {
		if event.Generation != task.Generation {
			return TaskEvent{}, fmt.Errorf("%w: stale generation cannot change task state", ErrConflict)
		}
		if event.Category != CategoryTask {
			return TaskEvent{}, invalid("event.category", "state changes must be task events")
		}
		var change StateChangePayload
		if err := json.Unmarshal(event.Payload, &change); err != nil {
			return TaskEvent{}, invalid("event.payload", "invalid state change payload")
		}
		if change.FromState != task.Status || change.Revision != task.Revision+1 {
			return TaskEvent{}, fmt.Errorf("%w: stale state change", ErrConflict)
		}
		if err := task.Transition(change.ToState, change.Reason, s.clock()); err != nil {
			return TaskEvent{}, err
		}
	}
	event.StreamSeq = task.LastEventSeq + 1
	event.EventID = EventID(task.TaskID, event.StreamSeq)
	event.PersistedAt = s.clock().UTC()
	if err := event.ValidateCommitted(); err != nil {
		return TaskEvent{}, err
	}
	task.LastEventSeq = event.StreamSeq
	task.LastEventAt = &event.PersistedAt
	s.tasks[task.TaskID] = task
	s.events[task.TaskID] = append(s.events[task.TaskID], cloneJSON(event))
	for id, watcher := range s.watchers[task.TaskID] {
		if event.StreamSeq <= watcher.after {
			continue
		}
		select {
		case watcher.events <- cloneJSON(event):
		default:
			select {
			case watcher.errs <- fmt.Errorf("%w: memory watcher buffer exhausted", ErrSubscription):
			default:
			}
			close(watcher.events)
			close(watcher.errs)
			delete(s.watchers[task.TaskID], id)
		}
	}
	return cloneJSON(event), nil
}

func planHasCell(plan Plan, cellKey string) bool {
	for _, cell := range plan.Cells {
		if cell.CellKey == cellKey {
			return true
		}
	}
	return false
}

func (s *MemoryStore) ReadEvents(ctx context.Context, query EventQuery) (EventPage, error) {
	if err := validateEventQuery(&query); err != nil {
		return EventPage{}, err
	}
	if err := ctx.Err(); err != nil {
		return EventPage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[query.TaskID]
	if !ok {
		return EventPage{}, ErrNotFound
	}
	page := EventPage{TaskID: query.TaskID, Items: make([]TaskEvent, 0), Page: EventPageInfo{Limit: query.Limit, LatestStreamSeq: task.LastEventSeq, NextAfterStreamSeq: query.AfterStreamSeq, HistoryComplete: true}}
	for _, event := range s.events[query.TaskID] {
		if event.StreamSeq <= query.AfterStreamSeq || (query.BeforeStreamSeq > 0 && event.StreamSeq >= query.BeforeStreamSeq) || (query.Category != "" && event.Category != query.Category) || (query.CellKey != "" && (event.Cell == nil || event.Cell.CellKey != query.CellKey)) {
			continue
		}
		if len(page.Items) == query.Limit {
			page.Page.HasMore = true
			break
		}
		page.Items = append(page.Items, cloneJSON(event))
	}
	if len(page.Items) > 0 {
		first := page.Items[0].StreamSeq
		last := page.Items[len(page.Items)-1].StreamSeq
		page.Page.FirstStreamSeq = &first
		page.Page.LastStreamSeq = &last
		page.Page.NextAfterStreamSeq = last
	}
	return page, nil
}

func validateEventQuery(query *EventQuery) error {
	if query.TaskID == "" || query.AfterStreamSeq < 0 || query.BeforeStreamSeq < 0 || (query.BeforeStreamSeq > 0 && query.BeforeStreamSeq <= query.AfterStreamSeq) {
		return invalid("event query", "task ID and an increasing non-negative sequence range are required")
	}
	if query.Limit == 0 {
		query.Limit = DefaultEventPageLimit
	}
	if query.Limit < 0 || query.Limit > MaxEventPageLimit {
		return invalid("limit", "must be between 1 and 1000")
	}
	return nil
}

func (s *MemoryStore) AllocateSampleSeq(ctx context.Context, taskID, cellKey string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[taskID]; !ok {
		return 0, ErrNotFound
	}
	key := taskID + "\x00" + cellKey
	next, ok := s.nextSamples[key]
	if !ok {
		return 0, invalid("cell_key", "unknown plan cell")
	}
	s.nextSamples[key] = next + 1
	return next, nil
}

func (s *MemoryStore) Watch(ctx context.Context, taskID string, after int64) (<-chan TaskEvent, <-chan error, error) {
	if after < 0 {
		return nil, nil, invalid("after_stream_seq", "must be non-negative")
	}
	s.mu.Lock()
	if _, ok := s.tasks[taskID]; !ok {
		s.mu.Unlock()
		return nil, nil, ErrNotFound
	}
	watcher := &memoryWatcher{events: make(chan TaskEvent, 256), errs: make(chan error, 1), after: after}
	s.nextWatcher++
	id := s.nextWatcher
	if s.watchers[taskID] == nil {
		s.watchers[taskID] = make(map[int]*memoryWatcher)
	}
	s.watchers[taskID][id] = watcher
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		if current, ok := s.watchers[taskID][id]; ok && current == watcher {
			delete(s.watchers[taskID], id)
			close(watcher.events)
			close(watcher.errs)
		}
	}()
	return watcher.events, watcher.errs, nil
}

func (s *MemoryStore) TaskCellNextSampleForTest(taskID, cellKey string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nextSamples[strings.Join([]string{taskID, cellKey}, "\x00")]
}
