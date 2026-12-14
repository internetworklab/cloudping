package taskmongo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

type Store struct {
	client      *mongo.Client
	database    *mongo.Database
	tasks       *mongo.Collection
	events      *mongo.Collection
	cells       *mongo.Collection
	idempotency *mongo.Collection
	clock       func() time.Time
}

type eventDocument struct {
	ID             string `bson:"_id"`
	task.TaskEvent `bson:",inline"`
}

type cellDocument struct {
	ID            string `bson:"_id"`
	TaskID        string `bson:"task_id"`
	CellKey       string `bson:"cell_key"`
	NextSampleSeq int64  `bson:"next_sample_seq"`
}

type idempotencyDocument struct {
	ID             string `bson:"_id"`
	OwnerID        string `bson:"owner_id"`
	IdempotencyKey string `bson:"idempotency_key"`
	RequestHash    string `bson:"request_hash"`
	TaskID         string `bson:"task_id"`
}

func Open(ctx context.Context, uri, database string) (*Store, error) {
	if uri == "" || database == "" {
		return nil, fmt.Errorf("MongoDB URI and database are required")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("connect MongoDB: %w", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("ping MongoDB: %w", err)
	}
	return NewStore(client, database), nil
}

func NewStore(client *mongo.Client, database string) *Store {
	db := client.Database(database)
	return &Store{
		client: client, database: db, tasks: db.Collection("tasks"), events: db.Collection("events"),
		cells: db.Collection("task_cells"), idempotency: db.Collection("task_idempotency"), clock: time.Now,
	}
}

func (s *Store) Client() *mongo.Client {
	return s.client
}

func (s *Store) Close(ctx context.Context) error {
	return s.client.Disconnect(ctx)
}

func (s *Store) EnsureIndexes(ctx context.Context) error {
	models := []struct {
		collection *mongo.Collection
		indexes    []mongo.IndexModel
	}{
		{s.tasks, []mongo.IndexModel{
			{Keys: bson.D{{Key: "owner.owner_id", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}, Options: options.Index().SetName("owner_created_task").SetUnique(false)},
			{Keys: bson.D{{Key: "status", Value: 1}, {Key: "lease.expires_at", Value: 1}}, Options: options.Index().SetName("status_lease")},
			{Keys: bson.D{{Key: "owner.owner_id", Value: 1}, {Key: "status", Value: 1}, {Key: "updated_at", Value: -1}}, Options: options.Index().SetName("owner_status_updated")},
		}},
		{s.events, []mongo.IndexModel{
			{Keys: bson.D{{Key: "task_id", Value: 1}, {Key: "stream_seq", Value: 1}}, Options: options.Index().SetName("task_stream_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "task_id", Value: 1}, {Key: "generation", Value: 1}, {Key: "source.source_id", Value: 1}, {Key: "agent_event_id", Value: 1}}, Options: options.Index().SetName("agent_event_unique").SetUnique(true).SetPartialFilterExpression(bson.M{"agent_event_id": bson.M{"$type": "string"}})},
			{Keys: bson.D{{Key: "task_id", Value: 1}, {Key: "cell.cell_key", Value: 1}, {Key: "cell.sample_seq", Value: -1}, {Key: "operation.final", Value: -1}, {Key: "operation.observation_seq", Value: -1}, {Key: "stream_seq", Value: -1}}, Options: options.Index().SetName("cell_rank")},
			{Keys: bson.D{{Key: "task_id", Value: 1}, {Key: "category", Value: 1}, {Key: "stream_seq", Value: 1}}, Options: options.Index().SetName("task_category_stream")},
		}},
		{s.cells, []mongo.IndexModel{{Keys: bson.D{{Key: "task_id", Value: 1}, {Key: "cell_key", Value: 1}}, Options: options.Index().SetName("task_cell_unique").SetUnique(true)}}},
		{s.idempotency, []mongo.IndexModel{
			{Keys: bson.D{{Key: "owner_id", Value: 1}, {Key: "idempotency_key", Value: 1}}, Options: options.Index().SetName("owner_idempotency_unique").SetUnique(true)},
			{Keys: bson.D{{Key: "task_id", Value: 1}}, Options: options.Index().SetName("idempotency_task")},
		}},
	}
	for _, model := range models {
		if _, err := model.collection.Indexes().CreateMany(ctx, model.indexes); err != nil {
			return fmt.Errorf("create indexes for %s: %w", model.collection.Name(), err)
		}
	}
	return nil
}

func idempotencyID(ownerID, key string) string {
	digest := sha256.Sum256([]byte(ownerID + "\x00" + key))
	return hex.EncodeToString(digest[:])
}

func transactionOptions() *options.TransactionOptionsBuilder {
	return options.Transaction().SetReadConcern(readconcern.Majority()).SetWriteConcern(writeconcern.Majority())
}

func (s *Store) withTransaction(ctx context.Context, fn func(context.Context) error) error {
	session, err := s.client.StartSession()
	if err != nil {
		return fmt.Errorf("start MongoDB session: %w", err)
	}
	defer session.EndSession(context.Background())
	_, err = session.WithTransaction(ctx, func(sessionCtx context.Context) (any, error) {
		return nil, fn(sessionCtx)
	}, transactionOptions())
	return err
}

func (s *Store) CreateTask(ctx context.Context, created task.Task, key, requestHash string) (task.CreateResult, error) {
	if key == "" || len(key) > 255 || requestHash == "" {
		return task.CreateResult{}, fmt.Errorf("idempotency key and request hash are required")
	}
	idem := idempotencyDocument{ID: idempotencyID(created.Owner.OwnerID, key), OwnerID: created.Owner.OwnerID, IdempotencyKey: key, RequestHash: requestHash, TaskID: created.TaskID}
	result := task.CreateResult{}
	err := s.withTransaction(ctx, func(sessionCtx context.Context) error {
		result = task.CreateResult{}
		var existing idempotencyDocument
		err := s.idempotency.FindOne(sessionCtx, bson.M{"_id": idem.ID}).Decode(&existing)
		if err == nil {
			if existing.RequestHash != requestHash {
				return fmt.Errorf("%w: idempotency key was used for another request", task.ErrConflict)
			}
			stored, getErr := s.getTask(sessionCtx, existing.TaskID, created.Owner.OwnerID)
			if getErr != nil {
				return getErr
			}
			result = task.CreateResult{Task: stored, Created: false}
			return nil
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return fmt.Errorf("read idempotency record: %w", err)
		}
		if _, err := s.tasks.InsertOne(sessionCtx, created); err != nil {
			return mapWriteError(err, "task ID")
		}
		cells := make([]any, 0, len(created.Plan.Cells))
		for _, cell := range created.Plan.Cells {
			cells = append(cells, cellDocument{ID: created.TaskID + ":" + cell.CellKey, TaskID: created.TaskID, CellKey: cell.CellKey, NextSampleSeq: 1})
		}
		if len(cells) > 0 {
			if _, err := s.cells.InsertMany(sessionCtx, cells); err != nil {
				return fmt.Errorf("insert task cells: %w", err)
			}
		}
		if _, err := s.idempotency.InsertOne(sessionCtx, idem); err != nil {
			return mapWriteError(err, "idempotency key")
		}
		result = task.CreateResult{Task: created, Created: true}
		return nil
	})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			var existing idempotencyDocument
			if lookupErr := s.idempotency.FindOne(ctx, bson.M{"_id": idem.ID}).Decode(&existing); lookupErr == nil {
				if existing.RequestHash != requestHash {
					return task.CreateResult{}, fmt.Errorf("%w: idempotency key was used for another request", task.ErrConflict)
				}
				stored, getErr := s.getTask(ctx, existing.TaskID, created.Owner.OwnerID)
				return task.CreateResult{Task: stored, Created: false}, getErr
			}
		}
		return task.CreateResult{}, fmt.Errorf("create task transaction: %w", err)
	}
	return result, nil
}

func mapWriteError(err error, field string) error {
	if mongo.IsDuplicateKeyError(err) {
		return fmt.Errorf("%w: duplicate %s", task.ErrConflict, field)
	}
	return err
}

func (s *Store) getTask(ctx context.Context, taskID, ownerID string) (task.Task, error) {
	filter := bson.M{"_id": taskID, "deletion_state": task.DeletionActive}
	if ownerID != "" {
		filter["owner.owner_id"] = ownerID
	}
	var stored task.Task
	if err := s.tasks.FindOne(ctx, filter).Decode(&stored); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return task.Task{}, task.ErrNotFound
		}
		return task.Task{}, fmt.Errorf("find task: %w", err)
	}
	return stored, nil
}

func (s *Store) GetTask(ctx context.Context, taskID, ownerID string) (task.Task, error) {
	return s.getTask(ctx, taskID, ownerID)
}

func (s *Store) GetTaskForIngestion(ctx context.Context, taskID string) (task.Task, error) {
	return s.getTask(ctx, taskID, "")
}

func (s *Store) ListTasks(ctx context.Context, query task.TaskQuery) (task.TaskPage, error) {
	limit := query.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	filter := bson.M{"owner.owner_id": query.OwnerID, "deletion_state": task.DeletionActive}
	if query.Status != "" {
		filter["status"] = query.Status
	}
	if !query.AfterCreatedAt.IsZero() {
		filter["$or"] = bson.A{
			bson.M{"created_at": bson.M{"$lt": query.AfterCreatedAt}},
			bson.M{"created_at": query.AfterCreatedAt, "_id": bson.M{"$lt": query.AfterTaskID}},
		}
	}
	cursor, err := s.tasks.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(limit+1)))
	if err != nil {
		return task.TaskPage{}, fmt.Errorf("list tasks: %w", err)
	}
	defer cursor.Close(ctx)
	items := make([]task.Task, 0, limit)
	if err := cursor.All(ctx, &items); err != nil {
		return task.TaskPage{}, fmt.Errorf("decode task list: %w", err)
	}
	page := task.TaskPage{}
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		encoded, err := task.EncodeTaskCursor(last.CreatedAt, last.TaskID)
		if err != nil {
			return task.TaskPage{}, err
		}
		page.NextCursor = &encoded
	}
	page.Items = items
	return page, nil
}

func (s *Store) AppendEvent(ctx context.Context, event task.TaskEvent) (task.TaskEvent, error) {
	if err := event.ValidateForAppend(); err != nil {
		return task.TaskEvent{}, err
	}
	var committed task.TaskEvent
	err := s.withTransaction(ctx, func(sessionCtx context.Context) error {
		committed = task.TaskEvent{}
		event.EventID = ""
		event.StreamSeq = 0
		event.PersistedAt = time.Time{}
		stored, err := s.getTask(sessionCtx, event.TaskID, "")
		if err != nil {
			return err
		}
		if event.Generation > stored.Generation {
			return fmt.Errorf("%w: event generation exceeds current task generation", task.ErrConflict)
		}
		if event.AgentEventID != nil && *event.AgentEventID != "" && event.Source != nil {
			var existing eventDocument
			filter := bson.M{"task_id": event.TaskID, "generation": event.Generation, "source.source_id": event.Source.SourceID, "agent_event_id": *event.AgentEventID}
			err := s.events.FindOne(sessionCtx, filter).Decode(&existing)
			if err == nil {
				committed = existing.TaskEvent
				return nil
			}
			if !errors.Is(err, mongo.ErrNoDocuments) {
				return fmt.Errorf("check agent event idempotency: %w", err)
			}
		}
		if event.Category == task.CategoryProbe && !hasCell(stored.Plan, event.Cell.CellKey) {
			return fmt.Errorf("event cell is not present in immutable plan")
		}
		if event.Type == "task.state_changed.v1" {
			if event.Generation != stored.Generation {
				return fmt.Errorf("%w: stale generation cannot change task state", task.ErrConflict)
			}
			if event.Category != task.CategoryTask {
				return fmt.Errorf("state changes must be task events")
			}
			var change task.StateChangePayload
			if err := json.Unmarshal(event.Payload, &change); err != nil {
				return fmt.Errorf("invalid state change payload: %w", err)
			}
			if change.FromState != stored.Status || change.Revision != stored.Revision+1 {
				return fmt.Errorf("%w: stale state change", task.ErrConflict)
			}
			if err := stored.Transition(change.ToState, change.Reason, s.clock()); err != nil {
				return err
			}
		}
		event.StreamSeq = stored.LastEventSeq + 1
		event.EventID = task.EventID(event.TaskID, event.StreamSeq)
		event.PersistedAt = s.clock().UTC()
		if err := event.ValidateCommitted(); err != nil {
			return err
		}
		stored.LastEventSeq = event.StreamSeq
		stored.LastEventAt = &event.PersistedAt
		update := bson.M{"$set": bson.M{
			"last_event_seq": stored.LastEventSeq, "last_event_at": stored.LastEventAt,
			"status": stored.Status, "status_reason": stored.StatusReason, "revision": stored.Revision,
			"updated_at": stored.UpdatedAt, "started_at": stored.StartedAt, "finished_at": stored.FinishedAt,
		}}
		updateResult, err := s.tasks.UpdateOne(sessionCtx, bson.M{"_id": stored.TaskID, "last_event_seq": event.StreamSeq - 1, "deletion_state": task.DeletionActive}, update)
		if err != nil {
			return fmt.Errorf("advance task sequence: %w", err)
		}
		if updateResult.MatchedCount != 1 {
			return fmt.Errorf("%w: concurrent task sequence update", task.ErrConflict)
		}
		if _, err := s.events.InsertOne(sessionCtx, eventDocument{ID: event.EventID, TaskEvent: event}); err != nil {
			return fmt.Errorf("insert event: %w", err)
		}
		committed = event
		return nil
	})
	if err != nil {
		return task.TaskEvent{}, fmt.Errorf("append event transaction: %w", err)
	}
	return committed, nil
}

func hasCell(plan task.Plan, cellKey string) bool {
	for _, cell := range plan.Cells {
		if cell.CellKey == cellKey {
			return true
		}
	}
	return false
}

func (s *Store) ReadEvents(ctx context.Context, query task.EventQuery) (task.EventPage, error) {
	if query.TaskID == "" || query.AfterStreamSeq < 0 || query.BeforeStreamSeq < 0 || (query.BeforeStreamSeq > 0 && query.BeforeStreamSeq <= query.AfterStreamSeq) {
		return task.EventPage{}, fmt.Errorf("invalid event query range")
	}
	if query.Limit == 0 {
		query.Limit = task.DefaultEventPageLimit
	}
	if query.Limit < 0 || query.Limit > task.MaxEventPageLimit {
		return task.EventPage{}, fmt.Errorf("event limit must be between 1 and 1000")
	}
	stored, err := s.getTask(ctx, query.TaskID, "")
	if err != nil {
		return task.EventPage{}, err
	}
	filter := bson.M{"task_id": query.TaskID, "stream_seq": bson.M{"$gt": query.AfterStreamSeq}}
	if query.BeforeStreamSeq > 0 {
		filter["stream_seq"] = bson.M{"$gt": query.AfterStreamSeq, "$lt": query.BeforeStreamSeq}
	}
	if query.Category != "" {
		filter["category"] = query.Category
	}
	if query.CellKey != "" {
		filter["cell.cell_key"] = query.CellKey
	}
	cursor, err := s.events.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "stream_seq", Value: 1}}).SetLimit(int64(query.Limit+1)))
	if err != nil {
		return task.EventPage{}, fmt.Errorf("read events: %w", err)
	}
	defer cursor.Close(ctx)
	var documents []eventDocument
	if err := cursor.All(ctx, &documents); err != nil {
		return task.EventPage{}, fmt.Errorf("decode events: %w", err)
	}
	page := task.EventPage{TaskID: query.TaskID, Items: make([]task.TaskEvent, 0, min(query.Limit, len(documents))), Page: task.EventPageInfo{Limit: query.Limit, LatestStreamSeq: stored.LastEventSeq, NextAfterStreamSeq: query.AfterStreamSeq, HistoryComplete: true}}
	if len(documents) > query.Limit {
		page.Page.HasMore = true
		documents = documents[:query.Limit]
	}
	for _, document := range documents {
		page.Items = append(page.Items, document.TaskEvent)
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

func (s *Store) AllocateSampleSeq(ctx context.Context, taskID, cellKey string) (int64, error) {
	var cell cellDocument
	err := s.cells.FindOneAndUpdate(ctx, bson.M{"task_id": taskID, "cell_key": cellKey}, bson.M{"$inc": bson.M{"next_sample_seq": 1}}, options.FindOneAndUpdate().SetReturnDocument(options.Before)).Decode(&cell)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return 0, fmt.Errorf("unknown task or plan cell")
		}
		return 0, fmt.Errorf("allocate sample sequence: %w", err)
	}
	return cell.NextSampleSeq, nil
}

func (s *Store) Watch(ctx context.Context, taskID string, after int64) (<-chan task.TaskEvent, <-chan error, error) {
	if after < 0 {
		return nil, nil, fmt.Errorf("after stream sequence must be non-negative")
	}
	if _, err := s.getTask(ctx, taskID, ""); err != nil {
		return nil, nil, err
	}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"operationType": "insert", "fullDocument.task_id": taskID, "fullDocument.stream_seq": bson.M{"$gt": after}}}},
	}
	stream, err := s.events.Watch(ctx, pipeline, options.ChangeStream().SetBatchSize(128))
	if err != nil {
		return nil, nil, fmt.Errorf("open event change stream: %w", err)
	}
	events := make(chan task.TaskEvent, 256)
	errs := make(chan error, 1)
	go func() {
		defer close(events)
		defer close(errs)
		defer stream.Close(context.Background())
		for stream.Next(ctx) {
			var change struct {
				FullDocument eventDocument `bson:"fullDocument"`
			}
			if err := stream.Decode(&change); err != nil {
				errs <- fmt.Errorf("decode event change stream: %w", err)
				return
			}
			select {
			case events <- change.FullDocument.TaskEvent:
			case <-ctx.Done():
				return
			}
		}
		if err := stream.Err(); err != nil && ctx.Err() == nil {
			errs <- fmt.Errorf("event change stream: %w", err)
		}
	}()
	return events, errs, nil
}
