package sso

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func encodeProviderImport(t *testing.T, providers []Provider) []byte {
	t.Helper()
	raw, err := json.Marshal(struct {
		Providers []Provider `json:"providers"`
	}{Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestReadProvidersJSON(t *testing.T) {
	p := testProvider(ProviderTypeGenericOIDC)
	raw := encodeProviderImport(t, []Provider{p})
	providers, err := ReadProvidersJSON(bytes.NewReader(append(raw, '\n', '\t', ' ')))
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 || providers[0].ID != p.ID || providers[0].IconDataURL == "" {
		t.Fatal("valid import was not normalized")
	}
}

func TestReadProvidersJSONSortOrder(t *testing.T) {
	p := testProvider(ProviderTypeGenericOIDC)
	p.SortOrder = 42
	raw := encodeProviderImport(t, []Provider{p})
	providers, err := ReadProvidersJSON(bytes.NewReader(raw))
	if err != nil || len(providers) != 1 || providers[0].SortOrder != 42 {
		t.Fatalf("sort_order was not decoded: %+v, %v", providers, err)
	}
	for _, invalid := range []string{`"sort_order":1.5`, `"sort_order":"42"`} {
		document := strings.Replace(string(raw), `"sort_order":42`, invalid, 1)
		if _, err := ReadProvidersJSON(strings.NewReader(document)); err == nil {
			t.Fatalf("non-integer sort_order accepted: %s", invalid)
		}
	}
}

func TestReadProvidersJSONRejectsInvalidDocuments(t *testing.T) {
	p := testProvider(ProviderTypeGitHub)
	valid := encodeProviderImport(t, []Provider{p})
	visitor1 := testProvider(ProviderTypeVisitor)
	visitor1.ID = "visitor-one"
	visitor2 := testProvider(ProviderTypeVisitor)
	visitor2.ID = "visitor-two"
	tests := []struct {
		name string
		raw  string
	}{
		{"unknown top-level", `{"providers":[],"unexpected":true}`},
		{"missing providers", `{}`},
		{"null providers", `{"providers":null}`},
		{"top-level array", `[]`},
		{"unknown provider field", strings.Replace(string(valid), `"id":`, `"unexpected":true,"id":`, 1)},
		{"unknown config field", strings.Replace(string(valid), `"client_id":`, `"unexpected":true,"client_id":`, 1)},
		{"trailing object", string(valid) + `{}`},
		{"trailing scalar", string(valid) + ` true`},
		{"duplicate IDs", string(encodeProviderImport(t, []Provider{p, p}))},
		{"multiple visitors", string(encodeProviderImport(t, []Provider{visitor1, visitor2}))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ReadProvidersJSON(strings.NewReader(test.raw)); err == nil {
				t.Fatal("invalid import accepted")
			}
		})
	}
	if _, err := ReadProvidersJSON(nil); err == nil {
		t.Fatal("nil reader accepted")
	}
}

func TestReadImportJSONWithClaimMappings(t *testing.T) {
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.ClaimMappingID = "corp"
	mapping := validTestClaimMapping()
	raw, err := json.Marshal(ImportDocument{Providers: []Provider{provider}, FieldMappings: []ClaimMapping{mapping}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := ReadImportJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(document.Providers) != 1 || document.Providers[0].ClaimMappingID != "corp" || len(document.FieldMappings) != 1 || document.FieldMappings[0].UserID[0] != "/account/id" {
		t.Fatalf("unexpected extended import: %+v", document)
	}
	if _, err := ReadProvidersJSON(bytes.NewReader(raw)); err == nil {
		t.Fatal("legacy provider-only decoder silently discarded field_mappings")
	}
	invalid := map[string]string{
		"null mappings":         `{"providers":[],"field_mappings":null}`,
		"unknown mapping field": `{"providers":[],"field_mappings":[{"id":"corp","user_id":["/sub"],"unexpected":true}]}`,
		"missing user_id":       `{"providers":[],"field_mappings":[{"id":"corp"}]}`,
		"invalid pointer":       `{"providers":[],"field_mappings":[{"id":"corp","user_id":["sub"]}]}`,
	}
	for name, input := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadImportJSON(strings.NewReader(input)); err == nil {
				t.Fatal("invalid mapping import was accepted")
			}
		})
	}
}
