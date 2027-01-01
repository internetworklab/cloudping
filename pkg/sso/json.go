package sso

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// ReadProvidersJSON strictly decodes the legacy {"providers":[...]} envelope.
func ReadProvidersJSON(r io.Reader) ([]Provider, error) {
	document, err := readImportJSON(r, false)
	if err != nil {
		return nil, err
	}
	return document.Providers, nil
}

// ReadImportJSON decodes providers and optional field mappings. Unknown
// envelope/entity/config fields, duplicate IDs, and trailing JSON are rejected.
func ReadImportJSON(r io.Reader) (ImportDocument, error) {
	return readImportJSON(r, true)
}

func readImportJSON(r io.Reader, allowMappings bool) (ImportDocument, error) {
	if r == nil {
		return ImportDocument{}, fmt.Errorf("SSO provider import reader is nil")
	}
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	var envelope struct {
		Providers     json.RawMessage `json:"providers"`
		FieldMappings json.RawMessage `json:"field_mappings"`
	}
	if err := decoder.Decode(&envelope); err != nil {
		return ImportDocument{}, fmt.Errorf("decode SSO provider import: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return ImportDocument{}, fmt.Errorf("SSO provider import contains trailing JSON data")
	}
	if len(envelope.Providers) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Providers), []byte("null")) {
		return ImportDocument{}, fmt.Errorf("SSO provider import requires a providers array")
	}
	if len(envelope.FieldMappings) != 0 && !allowMappings {
		return ImportDocument{}, fmt.Errorf("SSO provider import contains unknown field field_mappings")
	}
	providerDecoder := json.NewDecoder(bytes.NewReader(envelope.Providers))
	providerDecoder.DisallowUnknownFields()
	var providers []Provider
	if err := providerDecoder.Decode(&providers); err != nil {
		return ImportDocument{}, fmt.Errorf("decode SSO providers: %w", err)
	}
	providers, err := NormalizeProviders(providers)
	if err != nil {
		return ImportDocument{}, err
	}
	var mappings []FieldMapping
	if len(envelope.FieldMappings) != 0 {
		if bytes.Equal(bytes.TrimSpace(envelope.FieldMappings), []byte("null")) {
			return ImportDocument{}, fmt.Errorf("SSO provider import field_mappings must be an array")
		}
		mappingDecoder := json.NewDecoder(bytes.NewReader(envelope.FieldMappings))
		mappingDecoder.DisallowUnknownFields()
		if err := mappingDecoder.Decode(&mappings); err != nil {
			return ImportDocument{}, fmt.Errorf("decode SSO field mappings: %w", err)
		}
	}
	mappings, err = NormalizeFieldMappings(mappings)
	if err != nil {
		return ImportDocument{}, err
	}
	// Imports may add a mapping for an existing provider, so references that
	// depend on the merged database state are checked inside the transaction.
	return ImportDocument{Providers: providers, FieldMappings: mappings}, nil
}
