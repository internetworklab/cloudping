package sso

import (
	"strings"
	"testing"
)

func validTestClaimMapping() ClaimMapping {
	return ClaimMapping{
		ID:             "corp",
		UserID:         []string{"/account/id", "/sub"},
		Username:       []string{"/display_name", "/name"},
		Email:          []string{"/contact/email"},
		Organization:   []string{"/organization/name"},
		OrganizationID: []string{"/organization/id"},
	}
}

func TestClaimMappingValidationAndSnapshotResolution(t *testing.T) {
	mapping := validTestClaimMapping()
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ClaimMappingID = mapping.ID
	snapshot, err := NormalizeSnapshot(Snapshot{Providers: []Provider{provider}, FieldMappings: []ClaimMapping{mapping}, Revision: 7})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Revision != 7 || len(snapshot.FieldMappings) != 1 {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
	if got := snapshot.Providers[0].ResolvedClaimMapping.UserID; len(got) != 2 || got[0] != "/account/id" {
		t.Fatalf("resolved user_id pointers = %v", got)
	}
	unreferenced := testProvider(ProviderTypeGoogle)
	resolved, err := NormalizeSnapshot(Snapshot{Providers: []Provider{unreferenced}})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved.Providers[0].ResolvedClaimMapping.UserID; len(got) != 2 || got[0] != "/sub" || got[1] != "/id" {
		t.Fatalf("default Google mapping = %v", got)
	}
	visitor := testProvider(ProviderTypeVisitor)
	visitor.ClaimMappingID = mapping.ID
	if _, err := NormalizeSnapshot(Snapshot{Providers: []Provider{visitor}, FieldMappings: []ClaimMapping{mapping}}); err == nil {
		t.Fatal("visitor claim mapping was accepted")
	}
	missing := testProvider(ProviderTypeGitHub)
	missing.ClaimMappingID = "missing"
	if _, err := NormalizeSnapshot(Snapshot{Providers: []Provider{missing}}); err == nil {
		t.Fatal("unknown mapping reference was accepted")
	}
	if _, err := NormalizeClaimMappings([]ClaimMapping{mapping, mapping}); err == nil {
		t.Fatal("duplicate mapping ID was accepted")
	}
}

func TestClaimMappingStrictValidation(t *testing.T) {
	invalidPointers := []string{"", "sub", "/~", "/~2", "/ok/~9", "/line\nbreak", "/" + strings.Repeat("x", maxJSONPointerLength)}
	for _, pointer := range invalidPointers {
		mapping := validTestClaimMapping()
		mapping.UserID = []string{pointer}
		if err := ValidateClaimMapping(mapping); err == nil {
			t.Errorf("invalid JSON Pointer %q accepted", pointer)
		}
	}
	mapping := validTestClaimMapping()
	mapping.UserID = nil
	if err := ValidateClaimMapping(mapping); err == nil {
		t.Fatal("mapping without user_id was accepted")
	}
	mapping = validTestClaimMapping()
	mapping.Username = []string{"/name", "/name"}
	if err := ValidateClaimMapping(mapping); err == nil {
		t.Fatal("duplicate pointers were accepted")
	}
	mapping = validTestClaimMapping()
	mapping.Email = make([]string, maxClaimPointersPerField+1)
	for i := range mapping.Email {
		mapping.Email[i] = "/" + strings.Repeat("x", i+1)
	}
	if err := ValidateClaimMapping(mapping); err == nil {
		t.Fatal("excess pointer count was accepted")
	}
	for _, id := range []string{"", "UPPER", "has space", strings.Repeat("x", maxClaimMappingIDLength+1)} {
		mapping = validTestClaimMapping()
		mapping.ID = id
		if err := ValidateClaimMapping(mapping); err == nil {
			t.Errorf("invalid mapping ID %q accepted", id)
		}
	}
}

func TestJSONPointerArrayIndexSyntax(t *testing.T) {
	document := map[string]any{
		"array": []any{"zero", "one"},
		"object": map[string]any{
			"+1": "plus-one",
			"-0": "minus-zero",
			"00": "double-zero",
			"0":  "zero",
			"1":  "one",
		},
	}
	tests := []struct {
		pointer string
		want    any
		found   bool
	}{
		{pointer: "/array/+1"},
		{pointer: "/array/-0"},
		{pointer: "/array/00"},
		{pointer: "/array/0", want: "zero", found: true},
		{pointer: "/array/1", want: "one", found: true},
		{pointer: "/object/+1", want: "plus-one", found: true},
		{pointer: "/object/-0", want: "minus-zero", found: true},
		{pointer: "/object/00", want: "double-zero", found: true},
		{pointer: "/object/0", want: "zero", found: true},
		{pointer: "/object/1", want: "one", found: true},
	}
	for _, test := range tests {
		value, found := valueAtJSONPointer(document, test.pointer)
		if found != test.found || (found && value != test.want) {
			t.Errorf("valueAtJSONPointer(%q) = %#v, %t; want %#v, %t", test.pointer, value, found, test.want, test.found)
		}
	}
}
