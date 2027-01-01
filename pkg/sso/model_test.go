package sso

import (
	"reflect"
	"strings"
	"testing"
)

func testProvider(providerType ProviderType) Provider {
	p := Provider{ID: "test-provider", Type: providerType, DisplayName: "Test provider", Enabled: true}
	switch providerType {
	case ProviderTypeGitHub, ProviderTypeGoogle:
		p.Config = ProviderConfig{
			"client_id": "client", "client_secret": "test-only-secret",
			"redirect_url": "https://hub.example/api/login/as/test-provider/auth",
		}
	case ProviderTypeEntraID:
		p.Config = ProviderConfig{
			"tenant_id": "tenant", "client_id": "client", "client_secret": "test-only-secret",
			"redirect_url": "https://hub.example/api/login/as/test-provider/auth",
		}
	case ProviderTypeGenericOIDC:
		p.Config = ProviderConfig{
			"issuer_url": "https://issuer.example", "client_id": "client", "client_secret": "test-only-secret",
			"redirect_url": "https://hub.example/api/login/as/test-provider/auth",
		}
	case ProviderTypeVisitor:
		p.Config = ProviderConfig{}
	}
	return p
}

func TestDecodeProviderConfigEveryType(t *testing.T) {
	types := []ProviderType{ProviderTypeGitHub, ProviderTypeGoogle, ProviderTypeEntraID, ProviderTypeGenericOIDC, ProviderTypeVisitor}
	for _, providerType := range types {
		t.Run(string(providerType), func(t *testing.T) {
			input := testProvider(providerType)
			decoded, err := DecodeProviderConfig(input)
			if err != nil {
				t.Fatalf("DecodeProviderConfig: %v", err)
			}
			switch providerType {
			case ProviderTypeGitHub:
				config, ok := decoded.(*GitHubConfig)
				if !ok || config.ClientSecret != "test-only-secret" || !reflect.DeepEqual(config.Scopes, []string{"read:user"}) {
					t.Fatalf("unexpected GitHub config or defaults")
				}
			case ProviderTypeGoogle:
				config, ok := decoded.(*GoogleConfig)
				if !ok || !reflect.DeepEqual(config.Scopes, []string{"openid", "profile", "email"}) {
					t.Fatalf("unexpected Google config or defaults")
				}
			case ProviderTypeEntraID:
				config, ok := decoded.(*EntraIDConfig)
				if !ok || config.TenantID != "tenant" || !reflect.DeepEqual(config.Scopes, []string{"openid", "profile", "email"}) {
					t.Fatalf("unexpected Entra ID config or defaults")
				}
			case ProviderTypeGenericOIDC:
				config, ok := decoded.(*GenericOIDCConfig)
				if !ok || config.IssuerURL != "https://issuer.example" || !reflect.DeepEqual(config.Scopes, []string{"openid", "profile", "email"}) {
					t.Fatalf("unexpected generic OIDC config or defaults")
				}
			case ProviderTypeVisitor:
				if _, ok := decoded.(*VisitorConfig); !ok {
					t.Fatalf("unexpected visitor config type %T", decoded)
				}
			}
			normalized, err := NormalizeProvider(input)
			if err != nil {
				t.Fatal(err)
			}
			if normalized.IconDataURL == "" {
				t.Fatal("default icon was not applied")
			}
			if _, err := validateIconDataURL(normalized.IconDataURL); err != nil {
				t.Fatalf("invalid default icon: %v", err)
			}
			if _, exists := input.Config["scopes"]; providerType != ProviderTypeVisitor && exists {
				t.Fatal("normalization mutated input config")
			}
			if input.IconDataURL != "" {
				t.Fatal("normalization mutated input icon")
			}
		})
	}
}

func TestProviderIDAndDisplayNameValidation(t *testing.T) {
	validIDs := []string{"a", "github_2", "provider-name", "0", strings.Repeat("x", 64)}
	for _, id := range validIDs {
		p := testProvider(ProviderTypeGitHub)
		p.ID = id
		if err := ValidateProvider(p); err != nil {
			t.Errorf("valid ID %q rejected: %v", id, err)
		}
	}
	invalidIDs := []string{"", "UPPER", "has space", "slash/name", "unicode-é", strings.Repeat("x", 65)}
	for _, id := range invalidIDs {
		p := testProvider(ProviderTypeGitHub)
		p.ID = id
		if err := ValidateProvider(p); err == nil {
			t.Errorf("invalid ID %q accepted", id)
		}
	}
	for _, name := range []string{"", "   ", strings.Repeat("界", 81)} {
		p := testProvider(ProviderTypeGitHub)
		p.DisplayName = name
		if err := ValidateProvider(p); err == nil {
			t.Errorf("invalid display name accepted")
		}
	}
	p := testProvider(ProviderTypeGitHub)
	p.DisplayName = "  " + strings.Repeat("界", 80) + "  "
	normalized, err := NormalizeProvider(p)
	if err != nil || len([]rune(normalized.DisplayName)) != 80 {
		t.Fatalf("valid Unicode display name rejected: %v", err)
	}
}

func TestProviderTypeAndUnknownConfigFieldsRejected(t *testing.T) {
	p := testProvider(ProviderTypeGitHub)
	p.Type = ProviderType("unknown")
	if err := ValidateProvider(p); err == nil {
		t.Fatal("unsupported type accepted")
	}
	for _, providerType := range []ProviderType{ProviderTypeGitHub, ProviderTypeGoogle, ProviderTypeEntraID, ProviderTypeGenericOIDC, ProviderTypeVisitor} {
		p := testProvider(providerType)
		p.Config["unexpected"] = "value"
		if err := ValidateProvider(p); err == nil {
			t.Errorf("unknown config field accepted for %s", providerType)
		}
	}
}

func TestRequiredConfigOnlyForEnabledProviders(t *testing.T) {
	tests := []struct {
		providerType ProviderType
		required     []string
	}{
		{ProviderTypeGitHub, []string{"client_id", "client_secret", "redirect_url"}},
		{ProviderTypeGoogle, []string{"client_id", "client_secret", "redirect_url"}},
		{ProviderTypeEntraID, []string{"tenant_id", "client_id", "client_secret", "redirect_url"}},
		{ProviderTypeGenericOIDC, []string{"issuer_url", "client_id", "client_secret", "redirect_url"}},
	}
	for _, test := range tests {
		for _, field := range test.required {
			p := testProvider(test.providerType)
			p.Config[field] = ""
			if err := ValidateProvider(p); err == nil {
				t.Errorf("enabled %s accepted without %s", test.providerType, field)
			}
			p.Enabled = false
			if err := ValidateProvider(p); err != nil {
				t.Errorf("disabled %s template rejected without %s: %v", test.providerType, field, err)
			}
		}
	}
}

func TestConfigValueTypesAndScopes(t *testing.T) {
	p := testProvider(ProviderTypeGitHub)
	p.Config["client_id"] = true
	if err := ValidateProvider(p); err == nil {
		t.Fatal("non-string client_id accepted")
	}
	p = testProvider(ProviderTypeGitHub)
	p.Config["allow_insecure_http"] = "true"
	if err := ValidateProvider(p); err == nil {
		t.Fatal("non-boolean allow_insecure_http accepted")
	}
	p = testProvider(ProviderTypeGitHub)
	p.Config["scopes"] = "read:user"
	if err := ValidateProvider(p); err == nil {
		t.Fatal("string scopes accepted")
	}
	for _, scopes := range []any{[]string{"read:user", "read:user"}, []string{"read user"}, []string{" "}, []any{"read:user", 1}} {
		p = testProvider(ProviderTypeGitHub)
		p.Config["scopes"] = scopes
		if err := ValidateProvider(p); err == nil {
			t.Errorf("invalid scopes accepted: %#v", scopes)
		}
	}
	p = testProvider(ProviderTypeGitHub)
	p.Config["scopes"] = []any{"read:user", "user:email"}
	decoded, err := DecodeProviderConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.(*GitHubConfig).Scopes, []string{"read:user", "user:email"}) {
		t.Fatal("JSON-style scopes were not normalized")
	}
}

func TestProviderURLValidation(t *testing.T) {
	fieldsByType := map[ProviderType][]string{
		ProviderTypeGitHub:      {"redirect_url", "authorize_url", "token_url", "userinfo_url", "revocation_url"},
		ProviderTypeGoogle:      {"redirect_url", "authorize_url", "token_url", "userinfo_url", "revocation_url"},
		ProviderTypeEntraID:     {"redirect_url", "authority_url"},
		ProviderTypeGenericOIDC: {"redirect_url", "issuer_url"},
	}
	invalid := []string{"relative/path", "https://", "http://example.com/callback", "ftp://example.com", "https://user@example.com/path", "https://example.com/path#fragment"}
	for providerType, fields := range fieldsByType {
		for _, field := range fields {
			for _, value := range invalid {
				p := testProvider(providerType)
				p.Config[field] = value
				if err := ValidateProvider(p); err == nil {
					t.Errorf("%s accepted invalid %s URL", providerType, field)
				}
			}
		}
	}
	for _, providerType := range []ProviderType{ProviderTypeGitHub, ProviderTypeGoogle, ProviderTypeEntraID, ProviderTypeGenericOIDC} {
		for _, host := range []string{"localhost:8080", "127.0.0.1:8080"} {
			p := testProvider(providerType)
			p.Config["redirect_url"] = "http://" + host + "/callback"
			p.Config["allow_insecure_http"] = true
			if err := ValidateProvider(p); err != nil {
				t.Errorf("local mock URL rejected for %s: %v", providerType, err)
			}
		}
		p := testProvider(providerType)
		p.Config["redirect_url"] = "http://127.0.0.1.example.com/callback"
		p.Config["allow_insecure_http"] = true
		if err := ValidateProvider(p); err == nil {
			t.Errorf("non-local HTTP URL accepted for %s", providerType)
		}
	}
}

func TestNormalizeProvidersRejectsDuplicatesAndSorts(t *testing.T) {
	first := testProvider(ProviderTypeGitHub)
	first.ID, first.DisplayName = "same", "Zulu"
	second := testProvider(ProviderTypeGoogle)
	second.ID, second.DisplayName = "other", "Alpha"
	duplicate := second
	duplicate.ID = first.ID
	if _, err := NormalizeProviders([]Provider{first, duplicate}); err == nil {
		t.Fatal("duplicate ID accepted")
	}
	visitor1 := testProvider(ProviderTypeVisitor)
	visitor1.ID = "visitor-one"
	visitor2 := testProvider(ProviderTypeVisitor)
	visitor2.ID = "visitor-two"
	if _, err := NormalizeProviders([]Provider{visitor1, visitor2}); err == nil {
		t.Fatal("multiple visitor providers accepted")
	}
	second.ID = "a-id"
	third := testProvider(ProviderTypeGenericOIDC)
	third.ID, third.DisplayName = "b-id", "Alpha"
	first.SortOrder, second.SortOrder, third.SortOrder = 20, 20, 20
	fourth := testProvider(ProviderTypeGitHub)
	fourth.ID, fourth.DisplayName, fourth.SortOrder = "z-first", "Zulu", 10
	normalized, err := NormalizeProviders([]Provider{first, third, second, fourth})
	if err != nil {
		t.Fatal(err)
	}
	if normalized[0].ID != "z-first" || normalized[1].ID != "a-id" || normalized[2].ID != "b-id" || normalized[3].ID != "same" {
		t.Fatalf("snapshot not sorted by sort_order and ID: %+v", normalized)
	}
}

func TestProviderSortOrderDefaultsAndValidation(t *testing.T) {
	p := testProvider(ProviderTypeGitHub)
	normalized, err := NormalizeProvider(p)
	if err != nil || normalized.SortOrder != 0 {
		t.Fatalf("missing sort_order did not default to zero: %+v, %v", normalized, err)
	}
	for _, order := range []int{-1, maxProviderSortOrder + 1} {
		p.SortOrder = order
		if err := ValidateProvider(p); err == nil {
			t.Errorf("invalid sort_order %d accepted", order)
		}
	}
	p.SortOrder = maxProviderSortOrder
	if err := ValidateProvider(p); err != nil {
		t.Fatalf("maximum sort_order rejected: %v", err)
	}
}
