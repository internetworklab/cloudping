package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/hubconfigmongo"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestPutICEServersCommandStoresValidatedMongoConfig(t *testing.T) {
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("set CLOUDPING_TEST_MONGODB_URI to run config command integration test")
	}
	database := fmt.Sprintf("cloudping_cli_config_test_%d", time.Now().UnixNano())
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = client.Database(database).Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	path := filepath.Join(t.TempDir(), "ice.json")
	data := []byte(`{"server":[{"urls":"stun:server.example.com"}],"client":[{"urls":["turn:turn.example.com:3478"],"username":"test-user","credential":"test-password","origins":["https://app.example.com"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDPING_TEST_CONFIG_MONGO_URI", uri)
	command := PutICEServersCmd{FromFile: path, MongoDBURIFromEnv: "CLOUDPING_TEST_CONFIG_MONGO_URI", MongoDBDatabase: database}
	if err := command.Run(); err != nil {
		t.Fatal(err)
	}
	loaded, err := hubconfigmongo.NewStore(client, database).Load(context.Background())
	if err != nil || loaded.Revision != 1 || len(loaded.Server) != 1 || len(loaded.Client) != 1 {
		t.Fatalf("stored config = %+v, %v", loaded, err)
	}
	if loaded.Client[0].Origins[0] != "https://app.example.com:443" || loaded.Client[0].CredentialType != "password" {
		t.Fatalf("command did not normalize config: %+v", loaded.Client[0])
	}
}

func TestPutICEServersCommandRejectsInvalidFileBeforeMongo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(path, []byte(`{"client":[{"urls":"turn:example.com","username":"missing-credential"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	command := PutICEServersCmd{FromFile: path, MongoDBURIFromEnv: "UNUSED"}
	if err := command.Run(); err == nil {
		t.Fatal("invalid TURN file accepted")
	}
}
