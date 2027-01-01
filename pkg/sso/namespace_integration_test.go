package sso

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestMongoIdentityNamespaceSurvivesRestartAndIssuerChange(t *testing.T) {
	store, database := newMongoIntegrationStore(t)
	ctx := context.Background()
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ID = "acme"
	provider.Config["issuer_url"] = "https://issuer-a.example/realm"
	if err := store.ImportProviders(ctx, []Provider{provider}, true); err != nil {
		t.Fatal(err)
	}
	var binding IdentityNamespace
	if err := store.namespaces.FindOne(ctx, bson.M{"_id": provider.ID}).Decode(&binding); err != nil {
		t.Fatal(err)
	}
	if binding.Source != "https://issuer-a.example/realm" || binding.Type != ProviderTypeGenericOIDC {
		t.Fatalf("unexpected identity binding: %+v", binding)
	}
	restarted := NewStore(store.client, database, store.cipher)
	changed := testProvider(ProviderTypeGenericOIDC)
	changed.ID = provider.ID
	changed.Config["issuer_url"] = "https://issuer-b.example/realm"
	if err := restarted.ImportProviders(ctx, []Provider{changed}, false); err == nil {
		t.Fatal("restarted Store accepted an issuer change for the same provider ID")
	}
	listed, err := restarted.List(ctx)
	if err != nil || len(listed) != 1 || listed[0].Config["issuer_url"] != "https://issuer-a.example/realm" {
		t.Fatalf("failed issuer import changed last-good stored provider: %+v, %v", listed, err)
	}
	if _, err := restarted.providers.UpdateOne(ctx, bson.M{"_id": provider.ID}, bson.M{"$set": bson.M{"config.issuer_url": "https://issuer-b.example/realm"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.List(ctx); err == nil {
		t.Fatal("restart List accepted a directly changed issuer despite the persisted binding")
	}
}

func TestMongoIdentityNamespaceBlocksDeleteRecreateCollision(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx := context.Background()
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ID = "acme"
	provider.Config["issuer_url"] = "https://issuer-a.example"
	if err := store.ImportProviders(ctx, []Provider{provider}, true); err != nil {
		t.Fatal(err)
	}
	if err := store.ImportProviders(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	replacement := testProvider(ProviderTypeGenericOIDC)
	replacement.ID = provider.ID
	replacement.Config["issuer_url"] = "https://issuer-b.example"
	if err := store.ImportProviders(ctx, []Provider{replacement}, true); err == nil {
		t.Fatal("replace/delete then recreate with another IdP was accepted")
	}
	snapshot, err := store.ListSnapshot(ctx)
	if err != nil || len(snapshot.Providers) != 0 {
		t.Fatalf("failed recreation was not rolled back: %+v, %v", snapshot, err)
	}
	if err := store.ImportProviders(ctx, []Provider{provider}, true); err != nil {
		t.Fatalf("same provider ID and same IdP should be allowed: %v", err)
	}
	count, err := store.namespaces.CountDocuments(ctx, bson.M{"_id": provider.ID})
	if err != nil || count != 1 {
		t.Fatalf("identity namespace count = %d, %v", count, err)
	}
}

func TestMongoListBindsLegacyProviderBeforeValidatingChanges(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx := context.Background()
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ID = "legacy-acme"
	provider.Config["issuer_url"] = "https://legacy-issuer.example"
	encrypted, err := encryptProviderSecret(store.cipher, provider)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.providers.InsertOne(ctx, encrypted); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(ctx); err != nil {
		t.Fatalf("first List could not bind a legacy provider: %v", err)
	}
	var binding IdentityNamespace
	if err := store.namespaces.FindOne(ctx, bson.M{"_id": provider.ID}).Decode(&binding); err != nil {
		t.Fatal(err)
	}
	if binding.Source != "https://legacy-issuer.example" || binding.CreatedAt.IsZero() {
		t.Fatalf("legacy binding was not persisted: %+v", binding)
	}
	if _, err := store.providers.UpdateOne(ctx, bson.M{"_id": provider.ID}, bson.M{"$set": bson.M{"config.issuer_url": "https://new-issuer.example"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.List(ctx); err == nil {
		t.Fatal("issuer change after first List binding was accepted")
	}
}

func TestMongoImportBindsLegacyProviderBeforeValidatingChanges(t *testing.T) {
	for _, test := range []struct {
		name    string
		replace bool
	}{
		{name: "direct_issuer_change"},
		{name: "first_replace", replace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _ := newMongoIntegrationStore(t)
			ctx := context.Background()
			provider := testProvider(ProviderTypeGenericOIDC)
			provider.ID = "legacy-acme"
			provider.Config["issuer_url"] = "https://issuer-a.example"
			encrypted, err := encryptProviderSecret(store.cipher, provider)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.providers.InsertOne(ctx, encrypted); err != nil {
				t.Fatal(err)
			}

			changed := testProvider(ProviderTypeGenericOIDC)
			changed.ID = provider.ID
			changed.Config["issuer_url"] = "https://issuer-b.example"
			if err := store.ImportProviders(ctx, []Provider{changed}, test.replace); err == nil {
				t.Fatal("import without a prior List changed the issuer of an unbound legacy provider")
			}
			var stored Provider
			if err := store.providers.FindOne(ctx, bson.M{"_id": provider.ID}).Decode(&stored); err != nil {
				t.Fatal(err)
			}
			if stored.Config["issuer_url"] != "https://issuer-a.example" {
				t.Fatalf("failed import changed legacy issuer to %v", stored.Config["issuer_url"])
			}
			if count, err := store.namespaces.CountDocuments(ctx, bson.M{}); err != nil || count != 0 {
				t.Fatalf("failed import did not roll back legacy binding: count=%d, err=%v", count, err)
			}
			if revision := manifestRevision(t, store); revision != 0 {
				t.Fatalf("failed import advanced manifest revision to %d", revision)
			}
		})
	}
}

func TestMongoReplaceBindsDeletedLegacyProviderBeforeRecreation(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx := context.Background()
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ID = "legacy-acme"
	provider.Config["issuer_url"] = "https://issuer-a.example"
	encrypted, err := encryptProviderSecret(store.cipher, provider)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.providers.InsertOne(ctx, encrypted); err != nil {
		t.Fatal(err)
	}
	if err := store.ImportProviders(ctx, nil, true); err != nil {
		t.Fatalf("replace deleting an unbound legacy provider failed: %v", err)
	}
	var binding IdentityNamespace
	if err := store.namespaces.FindOne(ctx, bson.M{"_id": provider.ID}).Decode(&binding); err != nil {
		t.Fatalf("replace did not bind the deleted legacy provider: %v", err)
	}
	if binding.Source != "https://issuer-a.example" || binding.Type != ProviderTypeGenericOIDC {
		t.Fatalf("unexpected deleted legacy binding: %+v", binding)
	}
	revision := manifestRevision(t, store)

	replacement := testProvider(ProviderTypeGenericOIDC)
	replacement.ID = provider.ID
	replacement.Config["issuer_url"] = "https://issuer-b.example"
	if err := store.ImportProviders(ctx, []Provider{replacement}, true); err == nil {
		t.Fatal("recreated a deleted legacy provider ID with a different issuer")
	}
	if count, err := store.providers.CountDocuments(ctx, bson.M{}); err != nil || count != 0 {
		t.Fatalf("failed recreation changed deleted provider state: count=%d, err=%v", count, err)
	}
	var after IdentityNamespace
	if err := store.namespaces.FindOne(ctx, bson.M{"_id": provider.ID}).Decode(&after); err != nil {
		t.Fatal(err)
	}
	if after.Source != binding.Source || after.Type != binding.Type || !after.CreatedAt.Equal(binding.CreatedAt) {
		t.Fatalf("failed recreation changed legacy binding: before=%+v after=%+v", binding, after)
	}
	if got := manifestRevision(t, store); got != revision {
		t.Fatalf("failed recreation advanced manifest revision from %d to %d", revision, got)
	}
}
