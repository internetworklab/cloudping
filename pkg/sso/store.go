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
	providerCollectionName  = "sso_providers"
	mappingCollectionName   = "sso_claim_mappings"
	namespaceCollectionName = "sso_identity_namespaces"
	manifestCollectionName  = "sso_provider_manifest"
	manifestDocumentID      = "current"
	listRevisionRetries     = 8
)

// Store persists SSO providers and their monotonically increasing snapshot revision.
type Store struct {
	client     *mongo.Client
	database   *mongo.Database
	providers  *mongo.Collection
	mappings   *mongo.Collection
	namespaces *mongo.Collection
	manifest   *mongo.Collection
	cipher     *ConfigCipher
	clock      func() time.Time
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
		s.mappings = db.Collection(mappingCollectionName)
		s.namespaces = db.Collection(namespaceCollectionName)
		s.manifest = db.Collection(manifestCollectionName)
	}
	return s
}

// EnsureIndexes creates indexes used for ordered listings and mapping references.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.providers == nil || s.mappings == nil || s.namespaces == nil {
		return fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	model := mongo.IndexModel{
		Keys:    bson.D{{Key: "sort_order", Value: 1}, {Key: "_id", Value: 1}},
		Options: options.Index().SetName("sort_order_id"),
	}
	if _, err := s.providers.Indexes().CreateOne(ctx, model); err != nil {
		return fmt.Errorf("create SSO provider index: %w", err)
	}
	referenceModel := mongo.IndexModel{
		Keys:    bson.D{{Key: "claim_mapping_id", Value: 1}},
		Options: options.Index().SetName("claim_mapping_id"),
	}
	if _, err := s.providers.Indexes().CreateOne(ctx, referenceModel); err != nil {
		return fmt.Errorf("create SSO provider field mapping index: %w", err)
	}
	mappingModel := mongo.IndexModel{
		Keys:    bson.D{{Key: "updated_at", Value: 1}},
		Options: options.Index().SetName("updated_at"),
	}
	if _, err := s.mappings.Indexes().CreateOne(ctx, mappingModel); err != nil {
		return fmt.Errorf("create SSO field mapping index: %w", err)
	}
	return nil
}

// List returns a fully validated, decrypted, stably sorted provider snapshot.
// Each provider carries its resolved mapping for legacy Registry.Apply callers.
func (s *Store) List(ctx context.Context) ([]Provider, error) {
	snapshot, err := s.ListSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snapshot.Providers, nil
}

// ListSnapshot returns providers, mappings, and their manifest revision from
// one stable logical snapshot.
func (s *Store) ListSnapshot(ctx context.Context) (Snapshot, error) {
	if s == nil || s.providers == nil || s.mappings == nil || s.namespaces == nil || s.manifest == nil {
		return Snapshot{}, fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	var lastBindingErr error
	for attempt := 0; attempt < 3; attempt++ {
		documents, err := s.listDocumentsConsistent(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		snapshot, missing, err := s.decodeStoredSnapshotWithNamespaces(documents)
		if err != nil {
			return Snapshot{}, err
		}
		if len(missing) == 0 {
			return snapshot, nil
		}
		if err := s.bindIdentityNamespaces(ctx, missing); err != nil {
			if ctx.Err() != nil {
				return Snapshot{}, err
			}
			lastBindingErr = err
		}
	}
	if lastBindingErr != nil {
		return Snapshot{}, fmt.Errorf("bind SSO identity namespaces: %w", lastBindingErr)
	}
	return Snapshot{}, fmt.Errorf("SSO identity namespace bindings did not stabilize")
}

type storedDocuments struct {
	providers  []Provider
	mappings   []FieldMapping
	namespaces []IdentityNamespace
	revision   int64
}

// listDocumentsConsistent reads only stored metadata. Importers use it so a
// valid replacement can repair an invalid document already present in MongoDB.
func (s *Store) listDocumentsConsistent(ctx context.Context) (storedDocuments, error) {
	for attempt := 0; attempt < listRevisionRetries; attempt++ {
		before, err := s.readRevision(ctx)
		if err != nil {
			return storedDocuments{}, err
		}
		cursor, err := s.providers.Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "sort_order", Value: 1}, {Key: "_id", Value: 1}}))
		if err != nil {
			return storedDocuments{}, fmt.Errorf("list SSO providers: %w", err)
		}
		var documents []Provider
		if err := cursor.All(ctx, &documents); err != nil {
			return storedDocuments{}, fmt.Errorf("decode SSO providers: %w", err)
		}
		mappingCursor, err := s.mappings.Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return storedDocuments{}, fmt.Errorf("list SSO field mappings: %w", err)
		}
		var mappings []FieldMapping
		if err := mappingCursor.All(ctx, &mappings); err != nil {
			return storedDocuments{}, fmt.Errorf("decode SSO field mappings: %w", err)
		}
		namespaceCursor, err := s.namespaces.Find(ctx, bson.M{})
		if err != nil {
			return storedDocuments{}, fmt.Errorf("list SSO identity namespaces: %w", err)
		}
		var namespaces []IdentityNamespace
		if err := namespaceCursor.All(ctx, &namespaces); err != nil {
			return storedDocuments{}, fmt.Errorf("decode SSO identity namespaces: %w", err)
		}
		after, err := s.readRevision(ctx)
		if err != nil {
			return storedDocuments{}, err
		}
		if before != after {
			continue
		}
		return storedDocuments{providers: documents, mappings: mappings, namespaces: namespaces, revision: after}, nil
	}
	return storedDocuments{}, fmt.Errorf("SSO provider snapshot revision did not stabilize after %d attempts", listRevisionRetries)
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

// decodeSnapshot retains the provider-only test and legacy internal contract.
func (s *Store) decodeSnapshot(documents []Provider) ([]Provider, error) {
	snapshot, err := s.decodeStoredSnapshot(storedDocuments{providers: documents})
	if err != nil {
		return nil, err
	}
	return snapshot.Providers, nil
}

func (s *Store) decodeStoredSnapshot(documents storedDocuments) (Snapshot, error) {
	normalized, err := NormalizeSnapshot(Snapshot{Providers: documents.providers, FieldMappings: documents.mappings, Revision: documents.revision})
	if err != nil {
		return Snapshot{}, fmt.Errorf("validate stored SSO provider snapshot: %w", err)
	}
	for i := range normalized.Providers {
		decrypted, err := decryptProviderSecret(s.cipher, normalized.Providers[i])
		if err != nil {
			return Snapshot{}, err
		}
		normalized.Providers[i] = decrypted
	}
	normalized, err = NormalizeSnapshot(normalized)
	if err != nil {
		return Snapshot{}, fmt.Errorf("validate decrypted SSO provider snapshot: %w", err)
	}
	for _, p := range normalized.Providers {
		if _, err := DecodeProviderConfig(p); err != nil {
			return Snapshot{}, err
		}
	}
	return normalized, nil
}

func (s *Store) decodeStoredSnapshotWithNamespaces(documents storedDocuments) (Snapshot, []IdentityNamespace, error) {
	snapshot, err := s.decodeStoredSnapshot(documents)
	if err != nil {
		return Snapshot{}, nil, err
	}
	missing, err := requiredIdentityBindings(snapshot, documents.namespaces)
	if err != nil {
		return Snapshot{}, nil, err
	}
	return snapshot, missing, nil
}

func requiredIdentityBindings(snapshot Snapshot, stored []IdentityNamespace) ([]IdentityNamespace, error) {
	byID := make(map[string]IdentityNamespace, len(stored))
	for _, binding := range stored {
		if err := validateIdentityNamespace(binding); err != nil {
			return nil, fmt.Errorf("validate stored SSO identity namespace: %w", err)
		}
		byID[binding.ID] = binding
	}
	var missing []IdentityNamespace
	for _, provider := range snapshot.Providers {
		source, err := providerIdentitySource(provider)
		if err != nil {
			return nil, err
		}
		if source == "" {
			continue
		}
		if binding, ok := byID[provider.ID]; ok {
			if binding.Type != provider.Type || binding.Source != source {
				return nil, fmt.Errorf("provider %q identity namespace is immutable; use a new provider ID for a different IdP", provider.ID)
			}
			continue
		}
		missing = append(missing, IdentityNamespace{ID: provider.ID, Type: provider.Type, Source: source})
	}
	return missing, nil
}

func (s *Store) bindIdentityNamespaces(ctx context.Context, expected []IdentityNamespace) error {
	session, err := s.client.StartSession()
	if err != nil {
		return fmt.Errorf("start SSO identity namespace session: %w", err)
	}
	defer session.EndSession(context.Background())
	transactionOptions := options.Transaction().SetReadConcern(readconcern.Majority()).SetWriteConcern(writeconcern.Majority())
	_, err = session.WithTransaction(ctx, func(sessionCtx context.Context) (any, error) {
		inserted := false
		now := s.clock().UTC()
		for _, candidate := range expected {
			var provider Provider
			if err := s.providers.FindOne(sessionCtx, bson.M{"_id": candidate.ID}).Decode(&provider); err != nil {
				return nil, fmt.Errorf("read provider %q while binding identity namespace: %w", candidate.ID, err)
			}
			source, err := ProviderIdentitySource(provider)
			if err != nil {
				return nil, err
			}
			if provider.Type != candidate.Type || source != candidate.Source {
				return nil, fmt.Errorf("provider %q changed while acquiring its identity namespace", candidate.ID)
			}
			var existing IdentityNamespace
			err = s.namespaces.FindOne(sessionCtx, bson.M{"_id": candidate.ID}).Decode(&existing)
			if err == nil {
				if existing.Type != candidate.Type || existing.Source != candidate.Source {
					return nil, fmt.Errorf("provider %q identity namespace is immutable", candidate.ID)
				}
				continue
			}
			if !errors.Is(err, mongo.ErrNoDocuments) {
				return nil, fmt.Errorf("read identity namespace %q: %w", candidate.ID, err)
			}
			candidate.CreatedAt = now
			if _, err := s.namespaces.InsertOne(sessionCtx, candidate); err != nil {
				return nil, fmt.Errorf("bind provider %q identity namespace: %w", candidate.ID, err)
			}
			inserted = true
		}
		if inserted {
			update := bson.M{"$inc": bson.M{"revision": 1}, "$set": bson.M{"updated_at": now}}
			if _, err := s.manifest.UpdateOne(sessionCtx, bson.M{"_id": manifestDocumentID}, update, options.UpdateOne().SetUpsert(true)); err != nil {
				return nil, fmt.Errorf("advance SSO identity namespace manifest: %w", err)
			}
		}
		return nil, nil
	}, transactionOptions)
	return err
}

// ImportProviders atomically upserts providers and advances the manifest.
// It retains the legacy behavior of never deleting field mapping documents.
func (s *Store) ImportProviders(ctx context.Context, items []Provider, replace bool) error {
	return s.importSnapshot(ctx, ImportDocument{Providers: items}, replace, false)
}

// ImportSnapshot atomically imports providers and mappings. With replace,
// absent providers and mappings are deleted in the same transaction.
func (s *Store) ImportSnapshot(ctx context.Context, document ImportDocument, replace bool) error {
	return s.importSnapshot(ctx, document, replace, true)
}

func (s *Store) importSnapshot(ctx context.Context, document ImportDocument, replace, includeMappings bool) error {
	if s == nil || s.client == nil || s.providers == nil || s.mappings == nil || s.namespaces == nil || s.manifest == nil {
		return fmt.Errorf("SSO store is not initialized with a MongoDB client")
	}
	normalized, err := NormalizeProviders(document.Providers)
	if err != nil {
		return err
	}
	normalizedMappings, err := NormalizeFieldMappings(document.FieldMappings)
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
		existingByID := make(map[string]Provider, len(existing.providers))
		for _, p := range existing.providers {
			existingByID[p.ID] = p
		}
		existingMappingsByID := make(map[string]FieldMapping, len(existing.mappings))
		for _, mapping := range existing.mappings {
			existingMappingsByID[mapping.ID] = mapping
		}
		now := s.clock().UTC()
		legacyNamespaces, err := requiredIdentityBindings(Snapshot{Providers: existing.providers}, existing.namespaces)
		if err != nil {
			return nil, fmt.Errorf("validate existing SSO identity namespaces: %w", err)
		}
		for _, binding := range legacyNamespaces {
			binding.CreatedAt = now
			if _, err := s.namespaces.InsertOne(sessionCtx, binding); err != nil {
				return nil, fmt.Errorf("bind existing provider %q identity namespace during import: %w", binding.ID, err)
			}
		}
		knownNamespaces := make([]IdentityNamespace, 0, len(existing.namespaces)+len(legacyNamespaces))
		knownNamespaces = append(knownNamespaces, existing.namespaces...)
		knownNamespaces = append(knownNamespaces, legacyNamespaces...)
		for _, p := range prepared {
			if previous, ok := existingByID[p.ID]; ok && previous.Type != p.Type {
				return nil, fmt.Errorf("provider %q type cannot change during import", p.ID)
			}
		}
		newNamespaces, err := requiredIdentityBindings(Snapshot{Providers: prepared}, knownNamespaces)
		if err != nil {
			return nil, err
		}
		if err := validateImportedVisitorCount(existingByID, prepared, replace); err != nil {
			return nil, err
		}
		availableMappings := make(map[string]FieldMapping, len(existingMappingsByID)+len(normalizedMappings))
		if !(includeMappings && replace) {
			for id, mapping := range existingMappingsByID {
				availableMappings[id] = mapping
			}
		}
		for _, mapping := range normalizedMappings {
			availableMappings[mapping.ID] = mapping
		}
		for _, provider := range prepared {
			if provider.ClaimMappingID != "" {
				if _, ok := availableMappings[provider.ClaimMappingID]; !ok {
					return nil, fmt.Errorf("provider %q references unknown claim mapping %q", provider.ID, provider.ClaimMappingID)
				}
			}
		}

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
		mappingIDs := make([]string, 0, len(normalizedMappings))
		for _, input := range normalizedMappings {
			mapping := input
			if previous, ok := existingMappingsByID[mapping.ID]; ok {
				mapping.CreatedAt = previous.CreatedAt
			}
			if mapping.CreatedAt.IsZero() {
				mapping.CreatedAt = now
			}
			mapping.UpdatedAt = now
			mappingIDs = append(mappingIDs, mapping.ID)
			if _, err := s.mappings.ReplaceOne(sessionCtx, bson.M{"_id": mapping.ID}, mapping, options.Replace().SetUpsert(true)); err != nil {
				return nil, fmt.Errorf("upsert SSO field mapping %q: %w", mapping.ID, err)
			}
		}
		if includeMappings && replace {
			if _, err := s.mappings.DeleteMany(sessionCtx, bson.M{"_id": bson.M{"$nin": mappingIDs}}); err != nil {
				return nil, fmt.Errorf("delete SSO field mappings outside import: %w", err)
			}
		}
		for _, binding := range newNamespaces {
			binding.CreatedAt = now
			if _, err := s.namespaces.InsertOne(sessionCtx, binding); err != nil {
				return nil, fmt.Errorf("bind provider %q identity namespace during import: %w", binding.ID, err)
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
