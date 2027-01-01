package sso

import (
	"context"
	"testing"
	"time"
)

func TestMongoClaimMappingSnapshotHotReloadAndRollback(t *testing.T) {
	store, _ := newMongoIntegrationStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ID = "acme"
	provider.ClaimMappingID = "corp"
	mapping := ClaimMapping{ID: "corp", UserID: []string{"/employee_id", "/sub"}, Username: []string{"/name"}}
	document := ImportDocument{Providers: []Provider{provider}, FieldMappings: []ClaimMapping{mapping}}
	if err := store.ImportSnapshot(ctx, document, true); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ListSnapshot(ctx)
	if err != nil || len(initial.FieldMappings) != 1 || len(initial.Providers) != 1 {
		t.Fatalf("initial mapping snapshot = %+v, %v", initial, err)
	}
	if initial.Providers[0].ResolvedClaimMapping.UserID[0] != "/employee_id" || initial.FieldMappings[0].CreatedAt.IsZero() || initial.FieldMappings[0].UpdatedAt.IsZero() {
		t.Fatalf("mapping was not resolved or timestamped: %+v", initial)
	}
	createdAt := initial.FieldMappings[0].CreatedAt
	updates := make(chan Snapshot, 16)
	done := make(chan error, 1)
	go func() {
		done <- store.RunSnapshot(ctx, func(snapshot Snapshot) error { updates <- snapshot; return nil })
	}()
	waitForClaimSnapshot(t, updates, func(snapshot Snapshot) bool {
		return len(snapshot.FieldMappings) == 1 && len(snapshot.FieldMappings[0].Username) == 1 && snapshot.FieldMappings[0].Username[0] == "/name"
	})
	time.Sleep(5 * time.Millisecond)
	mapping.Username = []string{"/profile/display_name", "/name"}
	if err := store.ImportSnapshot(ctx, ImportDocument{FieldMappings: []ClaimMapping{mapping}}, false); err != nil {
		t.Fatal(err)
	}
	updated := waitForClaimSnapshot(t, updates, func(snapshot Snapshot) bool {
		return len(snapshot.FieldMappings) == 1 && len(snapshot.FieldMappings[0].Username) == 2 && snapshot.FieldMappings[0].Username[0] == "/profile/display_name"
	})
	if updated.Providers[0].ResolvedClaimMapping.Username[0] != "/profile/display_name" {
		t.Fatal("provider did not receive the updated resolved mapping")
	}
	if !updated.FieldMappings[0].CreatedAt.Equal(createdAt) || !updated.FieldMappings[0].UpdatedAt.After(createdAt) {
		t.Fatal("mapping timestamps did not preserve created_at and advance updated_at")
	}
	revision := updated.Revision
	if err := store.ImportSnapshot(ctx, ImportDocument{Providers: []Provider{provider}}, true); err == nil {
		t.Fatal("replace accepted a provider reference while deleting its mapping")
	}
	after, err := store.ListSnapshot(ctx)
	if err != nil || after.Revision != revision || len(after.FieldMappings) != 1 || len(after.FieldMappings[0].Username) != 2 {
		t.Fatalf("failed mapping replace was not atomic: %+v, %v", after, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mapping watcher did not stop")
	}
}

func waitForClaimSnapshot(t *testing.T, updates <-chan Snapshot, match func(Snapshot) bool) Snapshot {
	t.Helper()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case snapshot := <-updates:
			if match(snapshot) {
				return snapshot
			}
		case <-timer.C:
			t.Fatal("timed out waiting for claim mapping snapshot")
		}
	}
}
