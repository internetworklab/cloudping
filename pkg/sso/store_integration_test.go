package sso

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func newMongoIntegrationStore(t *testing.T) (*Store, string) {
	t.Helper()
	uri := os.Getenv("CLOUDPING_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("CLOUDPING_TEST_MONGODB_URI is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("connect test MongoDB: %v", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		t.Fatalf("ping test MongoDB: %v", err)
	}
	database := fmt.Sprintf("cloudping_sso_test_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		_ = client.Database(database).Drop(cleanupCtx)
		_ = client.Disconnect(cleanupCtx)
	})
	store := NewStore(client, database, testConfigCipher(t))
	if err := store.EnsureIndexes(ctx); err != nil {
		t.Fatalf("EnsureIndexes: %v", err)
	}
	return store, database
}

func manifestRevision(t *testing.T, store *Store) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	revision, err := store.readRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func TestMongoImportListAndManifest(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx := context.Background()
	github := testProvider(ProviderTypeGitHub)
	github.ID, github.DisplayName, github.SortOrder = "github", "Zulu", 20
	visitor := testProvider(ProviderTypeVisitor)
	visitor.ID, visitor.DisplayName, visitor.SortOrder = "visitor", "A visitor", 10
	if err := store.ImportProviders(ctx, []Provider{github, visitor}, false); err != nil {
		t.Fatalf("initial import: %v", err)
	}
	if revision := manifestRevision(t, store); revision != 1 {
		t.Fatalf("manifest revision = %d, want 1", revision)
	}

	var stored struct {
		Config bson.M `bson:"config"`
	}
	if err := store.providers.FindOne(ctx, bson.M{"_id": "github"}).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	encrypted, ok := stored.Config["client_secret"].(string)
	if !ok || !strings.HasPrefix(encrypted, encryptedSecretPrefix) || strings.Contains(encrypted, "test-only-secret") {
		t.Fatal("MongoDB client_secret is not versioned ciphertext")
	}
	listed, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].ID != "visitor" || listed[1].ID != "github" {
		t.Fatalf("unexpected sorted snapshot")
	}
	if listed[1].Config["client_secret"] != "test-only-secret" {
		t.Fatal("List did not return the decrypted secret")
	}
	if _, err := DecodeProviderConfig(listed[1]); err != nil {
		t.Fatalf("List returned invalid typed config: %v", err)
	}
	createdAt := listed[1].CreatedAt
	updatedAt := listed[1].UpdatedAt
	time.Sleep(5 * time.Millisecond)

	github.DisplayName = "Alpha"
	if err := store.ImportProviders(ctx, []Provider{github}, false); err != nil {
		t.Fatalf("update import: %v", err)
	}
	listed, err = store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var updated Provider
	for _, p := range listed {
		if p.ID == "github" {
			updated = p
		}
	}
	if !updated.CreatedAt.Equal(createdAt) || !updated.UpdatedAt.After(updatedAt) {
		t.Fatal("created_at was not preserved or updated_at did not advance")
	}
	if revision := manifestRevision(t, store); revision != 2 {
		t.Fatalf("manifest revision = %d, want 2", revision)
	}

	changedType := testProvider(ProviderTypeGoogle)
	changedType.ID = "github"
	if err := store.ImportProviders(ctx, []Provider{changedType}, false); err == nil {
		t.Fatal("provider type change accepted")
	}
	if revision := manifestRevision(t, store); revision != 2 {
		t.Fatal("failed import advanced manifest revision")
	}
	secondVisitor := testProvider(ProviderTypeVisitor)
	secondVisitor.ID = "visitor-two"
	if err := store.ImportProviders(ctx, []Provider{secondVisitor}, false); err == nil {
		t.Fatal("second visitor accepted against existing snapshot")
	}

	generic := testProvider(ProviderTypeGenericOIDC)
	generic.ID = "oidc"
	if err := store.ImportProviders(ctx, []Provider{generic}, true); err != nil {
		t.Fatalf("replace import: %v", err)
	}
	listed, err = store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != "oidc" {
		t.Fatal("replace did not delete providers outside the import")
	}
	if err := store.ImportProviders(ctx, nil, true); err != nil {
		t.Fatalf("empty replace import: %v", err)
	}
	listed, err = store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 0 {
		t.Fatal("empty replace left providers behind")
	}
}

func TestMongoWatchHotReloadAndCallbackFailure(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan []Provider, 32)
	initialCalled := make(chan struct{})
	done := make(chan error, 1)
	var calls atomic.Int32
	go func() {
		done <- store.Run(ctx, func(providers []Provider) error {
			if calls.Add(1) == 1 {
				close(initialCalled)
				return errors.New("test callback rejection")
			}
			updates <- providers
			return nil
		})
	}()
	select {
	case <-initialCalled:
	case <-time.After(15 * time.Second):
		t.Fatal("watcher did not deliver its initial snapshot")
	}

	github := testProvider(ProviderTypeGitHub)
	github.ID, github.DisplayName = "github", "Initial"
	if err := store.ImportProviders(ctx, []Provider{github}, false); err != nil {
		t.Fatal(err)
	}
	waitForProviderSnapshot(t, updates, func(providers []Provider) bool {
		return len(providers) == 1 && providers[0].ID == "github" && providers[0].DisplayName == "Initial"
	})
	github.DisplayName = "Updated"
	if err := store.ImportProviders(ctx, []Provider{github}, false); err != nil {
		t.Fatal(err)
	}
	waitForProviderSnapshot(t, updates, func(providers []Provider) bool {
		return len(providers) == 1 && providers[0].ID == "github" && providers[0].DisplayName == "Updated"
	})
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher returned an error on cancellation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not stop on context cancellation")
	}
}

func TestMongoImportCanRepairInvalidStoredProvider(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx := context.Background()
	provider := testProvider(ProviderTypeGitHub)
	provider.ID, provider.DisplayName = "github", "Initial"
	if err := store.ImportProviders(ctx, []Provider{provider}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.providers.UpdateOne(ctx, bson.M{"_id": provider.ID}, bson.M{"$set": bson.M{"display_name": ""}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(ctx); err == nil {
		t.Fatal("expected the direct invalid update to make List fail")
	}
	provider.DisplayName = "Repaired"
	if err := store.ImportProviders(ctx, []Provider{provider}, true); err != nil {
		t.Fatalf("valid import could not repair invalid stored provider: %v", err)
	}
	listed, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].DisplayName != "Repaired" {
		t.Fatalf("unexpected repaired snapshot: %+v", listed)
	}
}

func TestMongoWatchRetriesInitialSnapshotFailure(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	provider := testProvider(ProviderTypeGitHub)
	provider.ID, provider.DisplayName = "github", "Initial"
	if err := store.ImportProviders(context.Background(), []Provider{provider}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.providers.UpdateOne(context.Background(), bson.M{"_id": provider.ID}, bson.M{"$set": bson.M{"display_name": ""}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan []Provider, 1)
	done := make(chan error, 1)
	go func() {
		done <- store.Run(ctx, func(providers []Provider) error {
			select {
			case updates <- providers:
			default:
			}
			return nil
		})
	}()
	time.Sleep(150 * time.Millisecond)
	if _, err := store.providers.UpdateOne(context.Background(), bson.M{"_id": provider.ID}, bson.M{"$set": bson.M{"display_name": "Recovered"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case providers := <-updates:
		if len(providers) != 1 || providers[0].DisplayName != "Recovered" {
			t.Fatalf("unexpected recovered snapshot: %+v", providers)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("watcher did not recover after its initial snapshot failed")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher returned an error on cancellation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not stop on context cancellation")
	}
}

func waitForProviderSnapshot(t *testing.T, updates <-chan []Provider, match func([]Provider) bool) {
	t.Helper()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case providers := <-updates:
			if match(providers) {
				return
			}
		case <-timer.C:
			t.Fatal("timed out waiting for provider snapshot")
		}
	}
}
