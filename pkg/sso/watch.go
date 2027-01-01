package sso

import (
	"context"
	"fmt"
	"log"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	watchInitialBackoff = 100 * time.Millisecond
	watchMaximumBackoff = 2 * time.Second
	watchDebounce       = 20 * time.Millisecond
)

// Run is an alias for Watch, suitable for a goroutine supervised by the Hub.
func (s *Store) Run(ctx context.Context, apply func([]Provider) error) error {
	return s.Watch(ctx, apply)
}

// RunSnapshot is the full-snapshot counterpart of Run.
func (s *Store) RunSnapshot(ctx context.Context, apply func(Snapshot) error) error {
	return s.WatchSnapshot(ctx, apply)
}

// Watch opens the change stream before the initial full List, closing the
// startup race. Callback errors are logged and do not stop later updates; the
// callback should validate a candidate fully before replacing its registry.
func (s *Store) Watch(ctx context.Context, apply func([]Provider) error) error {
	if apply == nil {
		return fmt.Errorf("SSO provider watch callback is nil")
	}
	return s.WatchSnapshot(ctx, func(snapshot Snapshot) error {
		return apply(snapshot.Providers)
	})
}

// WatchSnapshot delivers providers and mappings from the same stable revision.
func (s *Store) WatchSnapshot(ctx context.Context, apply func(Snapshot) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	if apply == nil {
		return fmt.Errorf("SSO snapshot watch callback is nil")
	}
	backoff := watchInitialBackoff
	var stream *mongo.ChangeStream
	var err error
	var resumeToken bson.Raw
	for ctx.Err() == nil {
		stream, err = s.openChangeStream(ctx, nil)
		if err == nil {
			var initial Snapshot
			initial, err = s.ListSnapshot(ctx)
			if err == nil {
				applySnapshot(apply, initial)
				break
			}
			_ = stream.Close(context.Background())
		}
		if ctx.Err() != nil {
			return nil
		}
		log.Printf("SSO provider watcher initialization failed; retrying: %v", err)
		if !sleepContext(ctx, backoff) {
			return nil
		}
		backoff = nextBackoff(backoff)
	}
	if ctx.Err() != nil {
		return nil
	}
	backoff = watchInitialBackoff
	for ctx.Err() == nil {
		reloadFailed := false
		for stream.Next(ctx) {
			var event bson.Raw
			if err := stream.Decode(&event); err != nil {
				log.Printf("SSO provider change decode failed: %v", err)
				reloadFailed = true
				break
			}
			resumeToken = append(bson.Raw(nil), stream.ResumeToken()...)
			if !sleepContext(ctx, watchDebounce) {
				_ = stream.Close(context.Background())
				return nil
			}
			snapshot, err := s.ListSnapshot(ctx)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("SSO provider snapshot reload failed: %v", err)
				}
				reloadFailed = true
				break
			}
			applySnapshot(apply, snapshot)
			backoff = watchInitialBackoff
		}
		streamErr := stream.Err()
		_ = stream.Close(context.Background())
		if ctx.Err() != nil {
			return nil
		}
		if streamErr != nil {
			log.Printf("SSO provider change stream failed: %v", streamErr)
		} else if !reloadFailed {
			log.Printf("SSO provider change stream closed; reconnecting")
		}
		if !sleepContext(ctx, backoff) {
			return nil
		}
		backoff = nextBackoff(backoff)

		for ctx.Err() == nil {
			stream, err = s.openChangeStream(ctx, resumeToken)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				log.Printf("SSO provider change stream reconnect failed: %v", err)
				if len(resumeToken) != 0 {
					resumeToken = nil
				}
			} else {
				var snapshot Snapshot
				snapshot, err = s.ListSnapshot(ctx)
				if err == nil {
					applySnapshot(apply, snapshot)
					backoff = watchInitialBackoff
					break
				}
				_ = stream.Close(context.Background())
				log.Printf("SSO provider snapshot reload after reconnect failed: %v", err)
			}
			if !sleepContext(ctx, backoff) {
				return nil
			}
			backoff = nextBackoff(backoff)
		}
	}
	return nil
}

func (s *Store) openChangeStream(ctx context.Context, resumeToken bson.Raw) (*mongo.ChangeStream, error) {
	pipeline := mongo.Pipeline{{{Key: "$match", Value: bson.M{"ns.coll": bson.M{"$in": bson.A{providerCollectionName, mappingCollectionName, namespaceCollectionName, manifestCollectionName}}}}}}
	streamOptions := options.ChangeStream().SetBatchSize(32)
	if len(resumeToken) != 0 {
		streamOptions.SetResumeAfter(resumeToken)
	}
	stream, err := s.database.Watch(ctx, pipeline, streamOptions)
	if err != nil {
		return nil, fmt.Errorf("open SSO provider change stream: %w", err)
	}
	return stream, nil
}

func applySnapshot(apply func(Snapshot) error, snapshot Snapshot) {
	if err := apply(snapshot); err != nil {
		log.Printf("SSO provider snapshot callback rejected update: %v", err)
	}
}

func sleepContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func nextBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > watchMaximumBackoff {
		return watchMaximumBackoff
	}
	return next
}
