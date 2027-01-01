package sso

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// ReadProvidersJSON strictly decodes and validates {"providers":[...]}.
// Unknown envelope/provider/config fields, duplicate IDs, and trailing JSON are rejected.
func ReadProvidersJSON(r io.Reader) ([]Provider, error) {
	if r == nil {
		return nil, fmt.Errorf("SSO provider import reader is nil")
	}
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	var envelope struct {
		Providers json.RawMessage `json:"providers"`
	}
	if err := decoder.Decode(&envelope); err != nil {
		return nil, fmt.Errorf("decode SSO provider import: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("SSO provider import contains trailing JSON data")
	}
	if len(envelope.Providers) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Providers), []byte("null")) {
		return nil, fmt.Errorf("SSO provider import requires a providers array")
	}
	providerDecoder := json.NewDecoder(bytes.NewReader(envelope.Providers))
	providerDecoder.DisallowUnknownFields()
	var providers []Provider
	if err := providerDecoder.Decode(&providers); err != nil {
		return nil, fmt.Errorf("decode SSO providers: %w", err)
	}
	return NormalizeProviders(providers)
}
