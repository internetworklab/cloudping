package sso

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const (
	providerCollectionName = "sso_providers"
	manifestCollectionName = "sso_provider_manifest"
	manifestDocumentID     = "current"
	listRevisionRetries    = 8
)

// Store persists SSO providers and their monotonically increasing snapshot revision.
type Store struct {
	client    *mongo.Client
	database  *mongo.Database
	providers *mongo.Collection
	manifest  *mongo.Collection
	cipher    *ConfigCipher
	clock     func() time.Time
}

type manifestDocument struct {
	ID        string    `bson:"_id"`
	Revision  int64     `bson:"revision"`
	UpdatedAt time.Time `bson:"updated_at"`
}

// NewStore constructs a provider store. Encryption is required only when an
// external provider has a nonempty client_secret.
func NewStore(client *mongo.Client, database string, configCipher *ConfigCipher) *Store {
	var db *mongo.Database
	if client != nil {
		db = client.Database(database)
	}
	s := &Store{client: client, database: db, cipher: configCipher, clock: time.Now}
	if db != nil {
		s.providers = db.Collection(providerCollectionName)
		s.manifest = db.Collection(manifestCollectionName)
	}
	return s
}

// EnsureIndexes creates the auxiliary index used for ordered provider listings.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.providers == nil {
		return fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	model := mongo.IndexModel{
		Keys:    bson.D{{Key: "display_name", Value: 1}, {Key: "_id", Value: 1}},
		Options: options.Index().SetName("display_name_id"),
	}
	if _, err := s.providers.Indexes().CreateOne(ctx, model); err != nil {
		return fmt.Errorf("create SSO provider index: %w", err)
	}
	return nil
}

// List returns a fully validated, decrypted, stably sorted provider snapshot.
func (s *Store) List(ctx context.Context) ([]Provider, error) {
	if s == nil || s.providers == nil || s.manifest == nil {
		return nil, fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	return s.listConsistent(ctx)
}

func (s *Store) listConsistent(ctx context.Context) ([]Provider, error) {
	documents, err := s.listDocumentsConsistent(ctx)
	if err != nil {
		return nil, err
	}
	return s.decodeSnapshot(documents)
}

// listDocumentsConsistent reads only stored metadata. Importers use it so a
// valid replacement can repair an invalid document already present in MongoDB.
func (s *Store) listDocumentsConsistent(ctx context.Context) ([]Provider, error) {
	for attempt := 0; attempt < listRevisionRetries; attempt++ {
		before, err := s.readRevision(ctx)
		if err != nil {
			return nil, err
		}
		cursor, err := s.providers.Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "display_name", Value: 1}, {Key: "_id", Value: 1}}))
		if err != nil {
			return nil, fmt.Errorf("list SSO providers: %w", err)
		}
		var documents []Provider
		decodeErr := cursor.All(ctx, &documents)
		if decodeErr != nil {
			return nil, fmt.Errorf("decode SSO providers: %w", decodeErr)
		}
		after, err := s.readRevision(ctx)
		if err != nil {
			return nil, err
		}
		if before != after {
			continue
		}
		return documents, nil
	}
	return nil, fmt.Errorf("SSO provider snapshot revision did not stabilize after %d attempts", listRevisionRetries)
}

func (s *Store) readRevision(ctx context.Context) (int64, error) {
	var document manifestDocument
	err := s.manifest.FindOne(ctx, bson.M{"_id": manifestDocumentID}).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read SSO provider manifest: %w", err)
	}
	if document.Revision < 0 {
		return 0, fmt.Errorf("SSO provider manifest has an invalid revision")
	}
	return document.Revision, nil
}

func (s *Store) decodeSnapshot(documents []Provider) ([]Provider, error) {
	normalized, err := NormalizeProviders(documents)
	if err != nil {
		return nil, fmt.Errorf("validate stored SSO provider snapshot: %w", err)
	}
	for i := range normalized {
		decrypted, err := decryptProviderSecret(s.cipher, normalized[i])
		if err != nil {
			return nil, err
		}
		normalized[i] = decrypted
	}
	normalized, err = NormalizeProviders(normalized)
	if err != nil {
		return nil, fmt.Errorf("validate decrypted SSO provider snapshot: %w", err)
	}
	for _, p := range normalized {
		if _, err := DecodeProviderConfig(p); err != nil {
			return nil, err
		}
	}
	return normalized, nil
}

// ImportProviders atomically upserts a complete import and advances the manifest
// revision. replace also deletes provider IDs absent from items.
func (s *Store) ImportProviders(ctx context.Context, items []Provider, replace bool) error {
	if s == nil || s.client == nil || s.providers == nil || s.manifest == nil {
		return fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	normalized, err := NormalizeProviders(items)
	if err != nil {
		return err
	}
	prepared := make([]Provider, 0, len(normalized))
	for _, p := range normalized {
		encrypted, err := encryptProviderSecret(s.cipher, p)
		if err != nil {
			return err
		}
		prepared = append(prepared, encrypted)
	}

	session, err := s.client.StartSession()
	if err != nil {
		return fmt.Errorf("start SSO import MongoDB session: %w", err)
	}
	defer session.EndSession(context.Background())
	transactionOptions := options.Transaction().SetReadConcern(readconcern.Majority()).SetWriteConcern(writeconcern.Majority())
	_, err = session.WithTransaction(ctx, func(sessionCtx context.Context) (any, error) {
		existing, err := s.listDocumentsConsistent(sessionCtx)
		if err != nil {
			return nil, err
		}
		existingByID := make(map[string]Provider, len(existing))
		for _, p := range existing {
			existingByID[p.ID] = p
		}
		for _, p := range prepared {
			if previous, ok := existingByID[p.ID]; ok && previous.Type != p.Type {
				return nil, fmt.Errorf("provider %q type cannot change during import", p.ID)
			}
		}
		if err := validateImportedVisitorCount(existingByID, prepared, replace); err != nil {
			return nil, err
		}

		now := s.clock().UTC()
		ids := make([]string, 0, len(prepared))
		for _, input := range prepared {
			p := input
			if previous, ok := existingByID[p.ID]; ok {
				p.CreatedAt = previous.CreatedAt
			}
			if p.CreatedAt.IsZero() {
				p.CreatedAt = now
			}
			p.UpdatedAt = now
			ids = append(ids, p.ID)
			if _, err := s.providers.ReplaceOne(sessionCtx, bson.M{"_id": p.ID}, p, options.Replace().SetUpsert(true)); err != nil {
				return nil, fmt.Errorf("upsert SSO provider %q: %w", p.ID, err)
			}
		}
		if replace {
			if _, err := s.providers.DeleteMany(sessionCtx, bson.M{"_id": bson.M{"$nin": ids}}); err != nil {
				return nil, fmt.Errorf("delete SSO providers outside import: %w", err)
			}
		}
		manifestUpdate := bson.M{
			"$inc": bson.M{"revision": 1},
			"$set": bson.M{"updated_at": now},
		}
		if _, err := s.manifest.UpdateOne(sessionCtx, bson.M{"_id": manifestDocumentID}, manifestUpdate, options.UpdateOne().SetUpsert(true)); err != nil {
			return nil, fmt.Errorf("advance SSO provider manifest: %w", err)
		}
		return nil, nil
	}, transactionOptions)
	if err != nil {
		return fmt.Errorf("import SSO providers transaction: %w", err)
	}
	return nil
}

func validateImportedVisitorCount(existing map[string]Provider, imported []Provider, replace bool) error {
	visitorCount := 0
	if !replace {
		for _, p := range existing {
			if p.Type == ProviderTypeVisitor {
				visitorCount++
			}
		}
	}
	for _, p := range imported {
		if previous, ok := existing[p.ID]; ok && !replace && previous.Type == ProviderTypeVisitor {
			visitorCount--
		}
		if p.Type == ProviderTypeVisitor {
			visitorCount++
		}
	}
	if visitorCount > 1 {
		return fmt.Errorf("a snapshot may contain at most one visitor provider")
	}
	return nil
}
