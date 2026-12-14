package cli

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"github.com/internetworklab/cloudping/pkg/hubconfigmongo"
)

type ConfigCmd struct {
	PutICEServers PutICEServersCmd `cmd:"put-ice-servers" help:"Validate and replace MongoDB ICE server configuration from a JSON file"`
}

type PutICEServersCmd struct {
	FromFile          string `name:"from-file" help:"JSON file containing server and client ICE server arrays" type:"path" required:"true"`
	MongoDBURIFromEnv string `name:"mongodb-uri-from-env" help:"Name of the environment variable containing the MongoDB URI" default:"CLOUDPING_MONGODB_URI"`
	MongoDBDatabase   string `name:"mongodb-database" help:"MongoDB database containing hub_config" default:"cloudping"`
}

func (cmd *PutICEServersCmd) Run() error {
	data, err := os.ReadFile(cmd.FromFile)
	if err != nil {
		return fmt.Errorf("read ICE server config file: %w", err)
	}
	if len(data) > 1024*1024 {
		return fmt.Errorf("ICE server config file exceeds 1 MiB")
	}
	config, err := hubconfig.DecodeICEConfig(data)
	if err != nil {
		return fmt.Errorf("validate ICE server config: %w", err)
	}
	uri := os.Getenv(cmd.MongoDBURIFromEnv)
	if uri == "" {
		return fmt.Errorf("MongoDB URI is not set in environment variable %s", cmd.MongoDBURIFromEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := hubconfigmongo.Open(ctx, uri, cmd.MongoDBDatabase)
	if err != nil {
		return err
	}
	defer store.Close(context.Background())
	document, err := store.Replace(ctx, config)
	if err != nil {
		return err
	}
	// Never print URLs, usernames, credentials or the source file contents.
	log.Printf("Stored ICE server configuration revision %d: server=%d client=%d", document.Revision, len(document.Server), len(document.Client))
	return nil
}
