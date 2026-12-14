package taskmongo_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/task/tasktest"
	"github.com/internetworklab/cloudping/pkg/taskmongo"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func mongoURI(t *testing.T) string {
	t.Helper()
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("set CLOUDPING_TEST_MONGODB_URI to run real MongoDB tests")
	}
	return uri
}

func newMongoStore(t *testing.T, uri string) (*taskmongo.Store, *mongo.Database) {
	t.Helper()
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("cloudping_test_%d", time.Now().UnixNano())
	db := client.Database(name)
	store := taskmongo.NewStore(client, name)
	if err := store.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := db.Drop(ctx); err != nil {
			t.Errorf("drop test database: %v", err)
		}
		if err := client.Disconnect(ctx); err != nil {
			t.Errorf("disconnect MongoDB: %v", err)
		}
	})
	return store, db
}

func TestMongoStoreContract(t *testing.T) {
	uri := mongoURI(t)
	tasktest.RunStoreContract(t, func(t *testing.T) task.Store {
		store, _ := newMongoStore(t, uri)
		return store
	})
}

func TestMongoReplicaSetAndRequiredIndexes(t *testing.T) {
	uri := mongoURI(t)
	_, db := newMongoStore(t, uri)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var hello bson.M
	if err := db.RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		t.Fatal(err)
	}
	if primary, ok := hello["isWritablePrimary"].(bool); !ok || !primary {
		t.Fatalf("test MongoDB is not a writable replica-set primary: %v", hello)
	}
	if _, ok := hello["setName"]; !ok {
		t.Fatalf("standalone MongoDB cannot satisfy transaction/change-stream tests: %v", hello)
	}
	required := map[string]bool{
		"task_stream_unique": false, "agent_event_unique": false, "cell_rank": false,
		"task_cell_unique": false, "owner_idempotency_unique": false,
	}
	for _, collection := range []string{"events", "task_cells", "task_idempotency"} {
		cursor, err := db.Collection(collection).Indexes().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var indexes []bson.M
		if err := cursor.All(ctx, &indexes); err != nil {
			t.Fatal(err)
		}
		for _, index := range indexes {
			name, _ := index["name"].(string)
			if _, ok := required[name]; ok {
				required[name] = true
			}
			if name == "task_stream_unique" || name == "agent_event_unique" || name == "task_cell_unique" || name == "owner_idempotency_unique" {
				if unique, _ := index["unique"].(bool); !unique {
					t.Errorf("required index %s is not unique", name)
				}
			}
		}
	}
	for name, found := range required {
		if !found {
			t.Errorf("required index %s was not created", name)
		}
	}
}
