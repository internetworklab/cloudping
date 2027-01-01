package sso

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxClaimMappingIDLength  = 64
	maxClaimPointersPerField = 8
	maxJSONPointerLength     = 512
)

// ClaimMapping contains ordered RFC 6901 JSON Pointers for identity fields.
// Earlier pointers have higher priority. ClaimMappingID is named claim_mapping_id
// on Provider; the import envelope retains the requested field_mappings key.
type ClaimMapping struct {
	ID             string    `json:"id" bson:"_id"`
	UserID         []string  `json:"user_id" bson:"user_id"`
	Username       []string  `json:"username,omitempty" bson:"username,omitempty"`
	Email          []string  `json:"email,omitempty" bson:"email,omitempty"`
	Organization   []string  `json:"organization,omitempty" bson:"organization,omitempty"`
	OrganizationID []string  `json:"organization_id,omitempty" bson:"organization_id,omitempty"`
	CreatedAt      time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt      time.Time `json:"updated_at" bson:"updated_at"`
}

// FieldMapping is retained as an alias for the initial subsystem terminology.
type FieldMapping = ClaimMapping

// Snapshot is a consistent, validated view of providers and claim mappings.
type Snapshot struct {
	Providers     []Provider     `json:"providers"`
	FieldMappings []ClaimMapping `json:"field_mappings,omitempty"`
	Revision      int64          `json:"revision"`
}

// ImportDocument is the sso import JSON envelope.
type ImportDocument struct {
	Providers     []Provider     `json:"providers"`
	FieldMappings []ClaimMapping `json:"field_mappings,omitempty"`
}

// DefaultClaimMapping returns the legacy claims and fallback order for a type.
func DefaultClaimMapping(providerType ProviderType) ClaimMapping {
	switch providerType {
	case ProviderTypeGitHub:
		return ClaimMapping{UserID: []string{"/id"}, Username: []string{"/login"}, Email: []string{"/email"}, Organization: []string{"/company"}}
	case ProviderTypeGoogle:
		return ClaimMapping{UserID: []string{"/sub", "/id"}, Username: []string{"/email", "/name"}, Email: []string{"/email"}, Organization: []string{"/organization"}, OrganizationID: []string{"/organization_id"}}
	case ProviderTypeEntraID:
		return ClaimMapping{UserID: []string{"/oid", "/sub"}, Username: []string{"/email", "/preferred_username"}, Email: []string{"/email"}, Organization: []string{"/organization"}, OrganizationID: []string{"/tid"}}
	case ProviderTypeGenericOIDC:
		return ClaimMapping{UserID: []string{"/sub"}, Username: []string{"/preferred_username", "/email", "/name"}, Email: []string{"/email"}, Organization: []string{"/organization"}, OrganizationID: []string{"/organization_id"}}
	default:
		return ClaimMapping{}
	}
}

// DefaultFieldMapping is an alias for DefaultClaimMapping.
func DefaultFieldMapping(providerType ProviderType) ClaimMapping {
	return DefaultClaimMapping(providerType)
}

// ValidateClaimMapping strictly validates an independently stored mapping.
func ValidateClaimMapping(mapping ClaimMapping) error {
	_, err := NormalizeClaimMapping(mapping)
	return err
}

// ValidateFieldMapping is an alias for ValidateClaimMapping.
func ValidateFieldMapping(mapping ClaimMapping) error { return ValidateClaimMapping(mapping) }

// NormalizeClaimMapping validates IDs, pointer counts, syntax, and duplicates.
func NormalizeClaimMapping(mapping ClaimMapping) (ClaimMapping, error) {
	if err := validateClaimMappingID(mapping.ID); err != nil {
		return ClaimMapping{}, err
	}
	return normalizeClaimMappingFields(mapping)
}

// NormalizeFieldMapping is an alias for NormalizeClaimMapping.
func NormalizeFieldMapping(mapping ClaimMapping) (ClaimMapping, error) {
	return NormalizeClaimMapping(mapping)
}

func normalizeClaimMappingFields(mapping ClaimMapping) (ClaimMapping, error) {
	fields := []struct {
		name     string
		pointers *[]string
		required bool
	}{
		{"user_id", &mapping.UserID, true},
		{"username", &mapping.Username, false},
		{"email", &mapping.Email, false},
		{"organization", &mapping.Organization, false},
		{"organization_id", &mapping.OrganizationID, false},
	}
	for _, field := range fields {
		pointers := *field.pointers
		if field.required && len(pointers) == 0 {
			return ClaimMapping{}, fmt.Errorf("claim mapping %q user_id requires at least one JSON Pointer", mapping.ID)
		}
		if len(pointers) > maxClaimPointersPerField {
			return ClaimMapping{}, fmt.Errorf("claim mapping %q %s allows at most %d pointers", mapping.ID, field.name, maxClaimPointersPerField)
		}
		normalized := make([]string, len(pointers))
		seen := make(map[string]struct{}, len(pointers))
		for i, pointer := range pointers {
			if err := validateJSONPointer(pointer); err != nil {
				return ClaimMapping{}, fmt.Errorf("claim mapping %q %s pointer %d: %w", mapping.ID, field.name, i, err)
			}
			if _, exists := seen[pointer]; exists {
				return ClaimMapping{}, fmt.Errorf("claim mapping %q %s contains duplicate pointer %q", mapping.ID, field.name, pointer)
			}
			seen[pointer] = struct{}{}
			normalized[i] = pointer
		}
		*field.pointers = normalized
	}
	return mapping, nil
}

func validateClaimMappingID(id string) error {
	if len(id) == 0 || len(id) > maxClaimMappingIDLength {
		return fmt.Errorf("claim mapping id must contain 1..%d characters", maxClaimMappingIDLength)
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("claim mapping id %q contains characters outside [a-z0-9_-]", id)
	}
	return nil
}

func validateJSONPointer(pointer string) error {
	if !utf8.ValidString(pointer) || len(pointer) == 0 || len(pointer) > maxJSONPointerLength || pointer[0] != '/' {
		return fmt.Errorf("must be a nonempty JSON Pointer of at most %d bytes", maxJSONPointerLength)
	}
	if strings.IndexFunc(pointer, unicode.IsControl) >= 0 {
		return fmt.Errorf("must not contain control characters")
	}
	for i := 0; i < len(pointer); i++ {
		if pointer[i] != '~' {
			continue
		}
		if i+1 >= len(pointer) || (pointer[i+1] != '0' && pointer[i+1] != '1') {
			return fmt.Errorf("contains an invalid ~ escape")
		}
		i++
	}
	return nil
}

func pointerTokens(pointer string) []string {
	raw := strings.Split(pointer[1:], "/")
	for i := range raw {
		raw[i] = strings.ReplaceAll(strings.ReplaceAll(raw[i], "~1", "/"), "~0", "~")
	}
	return raw
}

func valueAtJSONPointer(document map[string]any, pointer string) (any, bool) {
	var current any = document
	for _, token := range pointerTokens(pointer) {
		switch typed := current.(type) {
		case map[string]any:
			value, ok := typed[token]
			if !ok {
				return nil, false
			}
			current = value
		case []any:
			if token == "" || (len(token) > 1 && token[0] == '0') {
				return nil, false
			}
			for i := 0; i < len(token); i++ {
				if token[i] < '0' || token[i] > '9' {
					return nil, false
				}
			}
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(typed) {
				return nil, false
			}
			current = typed[index]
		default:
			return nil, false
		}
	}
	return current, true
}

func validateClaimMappingIDForProvider(id string) error { return validateClaimMappingID(id) }

// NormalizeClaimMappings validates unique IDs and returns a sorted copy.
func NormalizeClaimMappings(items []ClaimMapping) ([]ClaimMapping, error) {
	normalized := make([]ClaimMapping, 0, len(items))
	ids := make(map[string]struct{}, len(items))
	for _, input := range items {
		mapping, err := NormalizeClaimMapping(input)
		if err != nil {
			return nil, err
		}
		if _, exists := ids[mapping.ID]; exists {
			return nil, fmt.Errorf("duplicate claim mapping id %q", mapping.ID)
		}
		ids[mapping.ID] = struct{}{}
		normalized = append(normalized, mapping)
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].ID < normalized[j].ID })
	return normalized, nil
}

// NormalizeFieldMappings is an alias for NormalizeClaimMappings.
func NormalizeFieldMappings(items []ClaimMapping) ([]ClaimMapping, error) {
	return NormalizeClaimMappings(items)
}

// NormalizeSnapshot validates references and attaches each resolved mapping.
func NormalizeSnapshot(snapshot Snapshot) (Snapshot, error) {
	if snapshot.Revision < 0 {
		return Snapshot{}, fmt.Errorf("SSO snapshot revision must not be negative")
	}
	providers, err := NormalizeProviders(snapshot.Providers)
	if err != nil {
		return Snapshot{}, err
	}
	mappings, err := NormalizeClaimMappings(snapshot.FieldMappings)
	if err != nil {
		return Snapshot{}, err
	}
	byID := make(map[string]ClaimMapping, len(mappings))
	for _, mapping := range mappings {
		byID[mapping.ID] = mapping
	}
	for i := range providers {
		mapping := DefaultClaimMapping(providers[i].Type)
		if providers[i].ClaimMappingID != "" {
			var ok bool
			mapping, ok = byID[providers[i].ClaimMappingID]
			if !ok {
				return Snapshot{}, fmt.Errorf("provider %q references unknown claim mapping %q", providers[i].ID, providers[i].ClaimMappingID)
			}
		}
		if providers[i].Type != ProviderTypeVisitor {
			mapping, err = normalizeClaimMappingFields(mapping)
			if err != nil {
				return Snapshot{}, err
			}
		}
		providers[i].ResolvedClaimMapping = mapping
	}
	return Snapshot{Providers: providers, FieldMappings: mappings, Revision: snapshot.Revision}, nil
}

// ResolvedMapping supports legacy Apply callers without a separate mapping list.
func ResolvedMapping(provider Provider) (ClaimMapping, error) {
	if provider.Type == ProviderTypeVisitor {
		if provider.ClaimMappingID != "" {
			return ClaimMapping{}, fmt.Errorf("visitor provider %q must not reference a claim mapping", provider.ID)
		}
		return ClaimMapping{}, nil
	}
	mapping := provider.ResolvedClaimMapping
	if len(mapping.UserID) == 0 {
		mapping = DefaultClaimMapping(provider.Type)
	}
	return normalizeClaimMappingFields(mapping)
}
