package hubconfigmongo_test

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/internetworklab/cloudping/pkg/hubconfigmongo"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func newConfigStore(t *testing.T) *hubconfigmongo.Store {
	t.Helper()
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("set CLOUDPING_TEST_MONGODB_URI to run MongoDB config tests")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	database := fmt.Sprintf("cloudping_config_test_%d", time.Now().UnixNano())
	store := hubconfigmongo.NewStore(client, database)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = client.Database(database).Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	return store
}

func TestICEConfigMongoRoundTripAndRevision(t *testing.T) {
	store := newConfigStore(t)
	ctx := context.Background()
	empty, err := store.Load(ctx)
	if err != nil || empty.Revision != 0 || len(empty.Server) != 0 || len(empty.Client) != 0 {
		t.Fatalf("empty config = %+v, %v", empty, err)
	}
	config, err := hubconfig.DecodeICEConfig([]byte(`{"server":[{"urls":"stun:server.example.com:3478"}],"client":[{"urls":"stun:global.example.com:3478"},{"urls":"turn:turn.example.com:3478?transport=udp","username":"test-user","credential":"test-password","origins":["https://app.example.com"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Replace(ctx, config)
	if err != nil || first.Revision != 1 || first.UpdatedAt.IsZero() {
		t.Fatalf("first replace = %+v, %v", first, err)
	}
	loaded, err := store.Load(ctx)
	if err != nil || loaded.Revision != 1 || len(loaded.Server) != 1 || len(loaded.Client) != 2 {
		t.Fatalf("loaded config = %+v, %v", loaded, err)
	}
	if loaded.Client[1].Credential != "test-password" || loaded.Client[1].CredentialType != hubconfig.CredentialTypePassword || loaded.Client[1].Origins[0] != "https://app.example.com:443" {
		t.Fatalf("Mongo round trip changed ICE entry: %+v", loaded.Client[1])
	}
	second, err := store.Replace(ctx, hubconfig.ICEConfig{Client: []hubconfig.ICEServer{{URLs: []string{"stun:new.example.com"}}}})
	if err != nil || second.Revision != 2 || len(second.Server) != 0 || len(second.Client) != 1 {
		t.Fatalf("second replace = %+v, %v", second, err)
	}
}

func TestICEConfigConcurrentReplaceHasMonotonicRevision(t *testing.T) {
	store := newConfigStore(t)
	const writes = 12
	var wg sync.WaitGroup
	errs := make(chan error, writes)
	for i := 0; i < writes; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := store.Replace(context.Background(), hubconfig.ICEConfig{Client: []hubconfig.ICEServer{{URLs: []string{fmt.Sprintf("stun:s%d.example.com", i)}}}})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := store.Load(context.Background())
	if err != nil || loaded.Revision != writes || len(loaded.Client) != 1 {
		t.Fatalf("concurrent revisions = %+v, %v", loaded, err)
	}
}

func TestInvalidConfigDoesNotCreateMongoDocument(t *testing.T) {
	store := newConfigStore(t)
	if _, err := store.Replace(context.Background(), hubconfig.ICEConfig{Client: []hubconfig.ICEServer{{URLs: []string{"turn:example.com"}, Username: "missing-credential"}}}); err == nil {
		t.Fatal("invalid TURN config accepted")
	}
	loaded, err := store.Load(context.Background())
	if err != nil || loaded.Revision != 0 {
		t.Fatalf("invalid replace mutated MongoDB: %+v, %v", loaded, err)
	}
}

func TestICEConfigMongoPreservesPriorityOrder(t *testing.T) {
	store := newConfigStore(t)
	ctx := context.Background()
	config, err := hubconfig.DecodeICEConfig([]byte(`{
		"server":[
			{"urls":"turn:fallback.example.com:3478","username":"test-user","credential":"test-password","priority":200},
			{"urls":"stun:preferred.example.com:3478","priority":10}
		],
		"client":[
			{"urls":"turn:fallback.example.com:3478","username":"test-user","credential":"test-password","priority":200},
			{"urls":"stun:preferred.example.com:3478","priority":10}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Replace(ctx, config); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for side, entries := range map[string][]hubconfig.ICEServer{"server": loaded.Server, "client": loaded.Client} {
		if len(entries) != 2 || entries[0].URLs[0] != "stun:preferred.example.com:3478" || entries[0].Priority != 10 || entries[1].Priority != 200 {
			t.Fatalf("%s priority order = %+v", side, entries)
		}
	}
}
