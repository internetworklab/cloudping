package sso

import (
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ProviderType identifies the login implementation and its configuration schema.
type ProviderType string

const (
	ProviderTypeGitHub      ProviderType = "github"
	ProviderTypeGoogle      ProviderType = "google"
	ProviderTypeEntraID     ProviderType = "entra_id"
	ProviderTypeGenericOIDC ProviderType = "generic_oidc"
	ProviderTypeVisitor     ProviderType = "visitor"
)

const maxProviderIDLength = 64
const maxProviderSortOrder = 1_000_000

// ProviderConfig contains only string, []string, and boolean values after
// normalization. Store.List returns client_secret decrypted; MongoDB stores it encrypted.
type ProviderConfig map[string]any

// Provider is the dynamic SSO provider document stored in MongoDB.
type Provider struct {
	ID                   string         `json:"id" bson:"_id"`
	Type                 ProviderType   `json:"type" bson:"type"`
	DisplayName          string         `json:"display_name" bson:"display_name"`
	SortOrder            int            `json:"sort_order" bson:"sort_order"`
	Enabled              bool           `json:"enabled" bson:"enabled"`
	IconDataURL          string         `json:"icon_data_url" bson:"icon_data_url"`
	ClaimMappingID       string         `json:"claim_mapping_id,omitempty" bson:"claim_mapping_id,omitempty"`
	Config               ProviderConfig `json:"config" bson:"config"`
	CreatedAt            time.Time      `json:"created_at" bson:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at" bson:"updated_at"`
	ResolvedClaimMapping ClaimMapping   `json:"-" bson:"-"`
}

var providerSchemas = map[ProviderType][]string{
	ProviderTypeGitHub: {
		"client_id", "client_secret", "redirect_url", "scopes",
		"authorize_url", "token_url", "userinfo_url", "revocation_url",
		"allow_insecure_http",
	},
	ProviderTypeGoogle: {
		"client_id", "client_secret", "redirect_url", "scopes",
		"authorize_url", "token_url", "userinfo_url", "revocation_url",
		"allow_insecure_http",
	},
	ProviderTypeEntraID: {
		"tenant_id", "client_id", "client_secret", "redirect_url", "scopes",
		"authority_url", "allow_insecure_http",
	},
	ProviderTypeGenericOIDC: {
		"issuer_url", "client_id", "client_secret", "redirect_url", "scopes",
		"allow_insecure_http",
	},
	ProviderTypeVisitor: {},
}

var providerDefaultScopes = map[ProviderType][]string{
	ProviderTypeGitHub:      {"read:user"},
	ProviderTypeGoogle:      {"openid", "profile", "email"},
	ProviderTypeEntraID:     {"openid", "profile", "email"},
	ProviderTypeGenericOIDC: {"openid", "profile", "email"},
	ProviderTypeVisitor:     {},
}

// DefaultScopes returns a copy of the scopes used by the existing login handlers.
func DefaultScopes(providerType ProviderType) []string {
	return append([]string(nil), providerDefaultScopes[providerType]...)
}

// ValidateProvider strictly validates a provider and applies defaults in a copy.
func ValidateProvider(p Provider) error {
	_, err := DecodeProviderConfig(p)
	return err
}

// NormalizeProvider validates a provider, applies defaults, and returns a deep
// copy so normalization never mutates the caller's configuration map.
func NormalizeProvider(p Provider) (Provider, error) {
	if err := validateProviderID(p.ID); err != nil {
		return Provider{}, err
	}
	if _, known := providerSchemas[p.Type]; !known {
		return Provider{}, fmt.Errorf("provider %q has unsupported type", p.ID)
	}
	if !utf8.ValidString(p.DisplayName) {
		return Provider{}, fmt.Errorf("provider %q display_name is not valid UTF-8", p.ID)
	}
	p.DisplayName = strings.TrimSpace(p.DisplayName)
	if length := utf8.RuneCountInString(p.DisplayName); length < 1 || length > 80 {
		return Provider{}, fmt.Errorf("provider %q display_name must contain 1..80 characters", p.ID)
	}
	if p.SortOrder < 0 || p.SortOrder > maxProviderSortOrder {
		return Provider{}, fmt.Errorf("provider %q sort_order must be between 0 and %d", p.ID, maxProviderSortOrder)
	}
	if p.ClaimMappingID != "" {
		if p.Type == ProviderTypeVisitor {
			return Provider{}, fmt.Errorf("visitor provider %q must not reference a claim mapping", p.ID)
		}
		if err := validateClaimMappingIDForProvider(p.ClaimMappingID); err != nil {
			return Provider{}, fmt.Errorf("provider %q claim_mapping_id: %w", p.ID, err)
		}
	}
	config, err := normalizeConfig(p.ID, p.Type, p.Config, p.Enabled)
	if err != nil {
		return Provider{}, err
	}
	p.Config = config
	if p.IconDataURL == "" {
		p.IconDataURL = defaultIconDataURL(p.Type)
	} else if _, err := validateIconDataURL(p.IconDataURL); err != nil {
		return Provider{}, fmt.Errorf("provider %q icon_data_url: %w", p.ID, err)
	}
	return p, nil
}

// NormalizeProviders validates a complete snapshot and sorts it by display
// name, then provider ID. At most one visitor provider may exist in a snapshot.
func NormalizeProviders(providers []Provider) ([]Provider, error) {
	normalized := make([]Provider, 0, len(providers))
	ids := make(map[string]struct{}, len(providers))
	visitors := 0
	for _, input := range providers {
		p, err := NormalizeProvider(input)
		if err != nil {
			return nil, err
		}
		if _, exists := ids[p.ID]; exists {
			return nil, fmt.Errorf("duplicate provider id %q", p.ID)
		}
		ids[p.ID] = struct{}{}
		if p.Type == ProviderTypeVisitor {
			visitors++
			if visitors > 1 {
				return nil, fmt.Errorf("a snapshot may contain at most one visitor provider")
			}
		}
		normalized = append(normalized, p)
	}
	sortProviders(normalized)
	return normalized, nil
}

func sortProviders(providers []Provider) {
	sort.Slice(providers, func(i, j int) bool {
		if providers[i].SortOrder == providers[j].SortOrder {
			return providers[i].ID < providers[j].ID
		}
		return providers[i].SortOrder < providers[j].SortOrder
	})
}

func validateProviderID(id string) error {
	if len(id) == 0 || len(id) > maxProviderIDLength {
		return fmt.Errorf("provider id must contain 1..%d characters", maxProviderIDLength)
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("provider id %q contains characters outside [a-z0-9_-]", id)
	}
	return nil
}

func normalizeConfig(id string, providerType ProviderType, input ProviderConfig, enabled bool) (ProviderConfig, error) {
	allowed := make(map[string]struct{})
	for _, key := range providerSchemas[providerType] {
		allowed[key] = struct{}{}
	}
	for key := range input {
		if _, ok := allowed[key]; !ok {
			return nil, fmt.Errorf("provider %q config contains unknown field %q", id, key)
		}
	}
	if providerType == ProviderTypeVisitor {
		return ProviderConfig{}, nil
	}

	result := make(ProviderConfig, len(allowed))
	stringFields := []string{"client_id", "client_secret", "redirect_url", "authorize_url", "token_url", "userinfo_url", "revocation_url", "tenant_id", "authority_url", "issuer_url"}
	for _, key := range stringFields {
		if _, ok := allowed[key]; !ok {
			continue
		}
		value, err := configString(input, key)
		if err != nil {
			return nil, fmt.Errorf("provider %q config.%s %w", id, key, err)
		}
		if key != "client_secret" {
			value = strings.TrimSpace(value)
		}
		result[key] = value
	}

	allowInsecure := false
	if raw, ok := input["allow_insecure_http"]; ok {
		value, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("provider %q config.allow_insecure_http must be a boolean", id)
		}
		allowInsecure = value
	}
	result["allow_insecure_http"] = allowInsecure

	scopes, err := normalizeScopes(input, providerType)
	if err != nil {
		return nil, fmt.Errorf("provider %q config.scopes %w", id, err)
	}
	result["scopes"] = scopes

	for key, raw := range result {
		if !strings.HasSuffix(key, "_url") {
			continue
		}
		value := raw.(string)
		if value == "" {
			continue
		}
		if err := validateHTTPSURL(value, allowInsecure); err != nil {
			return nil, fmt.Errorf("provider %q config.%s: %w", id, key, err)
		}
	}

	required := []string{"client_id", "client_secret", "redirect_url"}
	if providerType == ProviderTypeEntraID {
		required = append(required, "tenant_id")
	}
	if providerType == ProviderTypeGenericOIDC {
		required = append(required, "issuer_url")
	}
	if enabled {
		for _, key := range required {
			if result[key].(string) == "" {
				return nil, fmt.Errorf("provider %q config.%s is required when enabled", id, key)
			}
		}
	}
	return result, nil
}

func configString(config ProviderConfig, key string) (string, error) {
	raw, ok := config[key]
	if !ok {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("must be a string")
	}
	return value, nil
}

func normalizeScopes(config ProviderConfig, providerType ProviderType) ([]string, error) {
	raw, ok := config["scopes"]
	if !ok || raw == nil {
		return DefaultScopes(providerType), nil
	}
	value := reflect.ValueOf(raw)
	if value.Kind() != reflect.Slice && value.Kind() != reflect.Array {
		return nil, fmt.Errorf("must be an array of strings")
	}
	if value.Len() == 0 {
		return DefaultScopes(providerType), nil
	}
	scopes := make([]string, 0, value.Len())
	seen := make(map[string]struct{}, value.Len())
	for i := 0; i < value.Len(); i++ {
		scope, ok := value.Index(i).Interface().(string)
		if !ok {
			return nil, fmt.Errorf("must contain only strings")
		}
		scope = strings.TrimSpace(scope)
		if scope == "" || strings.IndexFunc(scope, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return nil, fmt.Errorf("contains an invalid scope")
		}
		if _, duplicate := seen[scope]; duplicate {
			return nil, fmt.Errorf("contains duplicate scope %q", scope)
		}
		seen[scope] = struct{}{}
		scopes = append(scopes, scope)
	}
	return scopes, nil
}

func validateHTTPSURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || !u.IsAbs() {
		return fmt.Errorf("must be an absolute URL")
	}
	if u.User != nil {
		return fmt.Errorf("must not contain user information")
	}
	if u.Fragment != "" {
		return fmt.Errorf("must not contain a fragment")
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme != "http" || !allowInsecure {
		return fmt.Errorf("must use https")
	}
	hostname := u.Hostname()
	if hostname != "localhost" && hostname != "127.0.0.1" {
		return fmt.Errorf("insecure HTTP is allowed only for localhost or 127.0.0.1")
	}
	return nil
}
