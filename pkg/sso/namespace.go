package sso

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// IdentityNamespace permanently binds a provider ID to its identity authority.
// Store never deletes these documents, including during replace imports.
type IdentityNamespace struct {
	ID        string       `json:"provider_id" bson:"_id"`
	Type      ProviderType `json:"type" bson:"type"`
	Source    string       `json:"source" bson:"source"`
	CreatedAt time.Time    `json:"created_at" bson:"created_at"`
}

// ProviderIdentitySource derives the authority that owns external subjects.
// Disabled templates and visitors do not acquire a binding until active use.
func ProviderIdentitySource(provider Provider) (string, error) {
	normalized, err := NormalizeProvider(provider)
	if err != nil {
		return "", err
	}
	return providerIdentitySource(normalized)
}

// providerIdentitySource reads only identity authority fields. Import uses it
// for stored providers so an unrelated invalid field remains repairable while
// the old provider's immutable identity binding is still acquired first.
func providerIdentitySource(normalized Provider) (string, error) {
	if err := validateProviderID(normalized.ID); err != nil {
		return "", err
	}
	if _, known := providerSchemas[normalized.Type]; !known {
		return "", fmt.Errorf("provider %q has unsupported type", normalized.ID)
	}
	if !normalized.Enabled || normalized.Type == ProviderTypeVisitor {
		return "", nil
	}
	configString := func(key string) (string, error) {
		raw, ok := normalized.Config[key]
		if !ok {
			return "", nil
		}
		value, ok := raw.(string)
		if !ok {
			return "", fmt.Errorf("provider %q config.%s must be a string", normalized.ID, key)
		}
		return strings.TrimSpace(value), nil
	}
	switch normalized.Type {
	case ProviderTypeGenericOIDC:
		issuer, err := configString("issuer_url")
		if err != nil {
			return "", err
		}
		if issuer == "" {
			return "", fmt.Errorf("provider %q config.issuer_url is required when enabled", normalized.ID)
		}
		return canonicalIdentityURL(issuer)
	case ProviderTypeEntraID:
		tenant, err := configString("tenant_id")
		if err != nil {
			return "", err
		}
		if tenant == "" {
			return "", fmt.Errorf("provider %q config.tenant_id is required when enabled", normalized.ID)
		}
		tenant = strings.ToLower(tenant)
		authority, err := configString("authority_url")
		if err != nil {
			return "", err
		}
		if authority != "" {
			source, err := canonicalIdentityURL(authority)
			if err != nil {
				return "", err
			}
			return source + "|tenant:" + tenant, nil
		}
		return "tenant:" + tenant, nil
	case ProviderTypeGitHub:
		source, err := configString("userinfo_url")
		if err != nil {
			return "", err
		}
		if source == "" {
			source = "https://api.github.com/user"
		}
		return canonicalIdentityURL(source)
	case ProviderTypeGoogle:
		source, err := configString("userinfo_url")
		if err != nil {
			return "", err
		}
		if source == "" {
			source = "https://openidconnect.googleapis.com/v1/userinfo"
		}
		return canonicalIdentityURL(source)
	default:
		return "", fmt.Errorf("provider %q has no identity namespace", normalized.ID)
	}
}

// canonicalIdentityURL performs only semantics-preserving normalization.
// OIDC paths, queries, and trailing slashes remain significant.
func canonicalIdentityURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("identity source must be an absolute URL")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	hostname := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(hostname, ":") {
		if port != "" {
			parsed.Host = net.JoinHostPort(hostname, port)
		} else {
			parsed.Host = "[" + hostname + "]"
		}
	} else if port != "" {
		parsed.Host = hostname + ":" + port
	} else {
		parsed.Host = hostname
	}
	return parsed.String(), nil
}

func validateIdentityNamespace(binding IdentityNamespace) error {
	if err := validateProviderID(binding.ID); err != nil {
		return err
	}
	if binding.Type != ProviderTypeGitHub && binding.Type != ProviderTypeGoogle && binding.Type != ProviderTypeEntraID && binding.Type != ProviderTypeGenericOIDC {
		return fmt.Errorf("identity namespace %q has invalid provider type", binding.ID)
	}
	if binding.Source == "" {
		return fmt.Errorf("identity namespace %q has an empty source", binding.ID)
	}
	return nil
}
