package hubconfigmongo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/internetworklab/cloudping/pkg/hubconfig"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const iceConfigDocumentID = "ice_servers"

type Document struct {
	ID            string                `bson:"_id"`
	SchemaVersion string                `bson:"schema_version"`
	Revision      int64                 `bson:"revision"`
	UpdatedAt     time.Time             `bson:"updated_at"`
	Server        []hubconfig.ICEServer `bson:"server"`
	Client        []hubconfig.ICEServer `bson:"client"`
}

func (d Document) Config() hubconfig.ICEConfig {
	return hubconfig.ICEConfig{Server: d.Server, Client: d.Client}
}

type Store struct {
	client     *mongo.Client
	collection *mongo.Collection
	clock      func() time.Time
}

func Open(ctx context.Context, uri, database string) (*Store, error) {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("connect MongoDB for hub config: %w", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("ping MongoDB for hub config: %w", err)
	}
	return NewStore(client, database), nil
}

func NewStore(client *mongo.Client, database string) *Store {
	return &Store{client: client, collection: client.Database(database).Collection("hub_config"), clock: time.Now}
}

func (s *Store) Close(ctx context.Context) error {
	return s.client.Disconnect(ctx)
}

func (s *Store) Load(ctx context.Context) (Document, error) {
	var document Document
	err := s.collection.FindOne(ctx, bson.M{"_id": iceConfigDocumentID}).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Document{ID: iceConfigDocumentID, SchemaVersion: hubconfig.ICEConfigSchemaVersion, Server: []hubconfig.ICEServer{}, Client: []hubconfig.ICEServer{}}, nil
	}
	if err != nil {
		return Document{}, fmt.Errorf("load ICE server config: %w", err)
	}
	if document.SchemaVersion != hubconfig.ICEConfigSchemaVersion || document.Revision < 1 {
		return Document{}, fmt.Errorf("stored ICE server config has unsupported schema or revision")
	}
	normalized, err := hubconfig.NormalizeICEConfig(document.Config())
	if err != nil {
		return Document{}, fmt.Errorf("stored ICE server config is invalid: %w", err)
	}
	document.Server, document.Client = normalized.Server, normalized.Client
	return document, nil
}

// Replace atomically replaces both sides and increments revision. A single
// document prevents hub startup from observing a half-updated server/client set.
func (s *Store) Replace(ctx context.Context, config hubconfig.ICEConfig) (Document, error) {
	normalized, err := hubconfig.NormalizeICEConfig(config)
	if err != nil {
		return Document{}, err
	}
	now := s.clock().UTC()
	update := bson.M{
		"$set": bson.M{"schema_version": hubconfig.ICEConfigSchemaVersion, "updated_at": now, "server": normalized.Server, "client": normalized.Client},
		"$inc": bson.M{"revision": 1},
	}
	var document Document
	err = s.collection.FindOneAndUpdate(ctx, bson.M{"_id": iceConfigDocumentID}, update, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&document)
	if err != nil {
		return Document{}, fmt.Errorf("replace ICE server config: %w", err)
	}
	if document.Revision < 1 {
		return Document{}, fmt.Errorf("stored ICE server config revision is invalid")
	}
	document.Server, document.Client = normalized.Server, normalized.Client
	return document, nil
}
