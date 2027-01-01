package sso

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
)

// Identity is the provider-independent identity stored in session claims.
type Identity struct {
	ProviderID      string
	ExternalSubject string
	Username        string
	Email           string
	Organization    string
	OrganizationID  string
}

// NormalizeIdentity reads user_id from verified primary claims only. For each
// other field, every pointer is tried in primary claims before secondary claims.
// This preserves OIDC ID-token priority without letting UserInfo replace identity.
func NormalizeIdentity(providerID string, providerType ProviderType, mapping ClaimMapping, primary map[string]any, secondary ...map[string]any) (Identity, error) {
	if err := validateProviderID(providerID); err != nil {
		return Identity{}, err
	}
	if _, known := providerSchemas[providerType]; !known || providerType == ProviderTypeVisitor {
		return Identity{}, fmt.Errorf("provider %q has no external identity mapping", providerID)
	}
	if len(mapping.UserID) == 0 {
		mapping = DefaultClaimMapping(providerType)
	}
	var err error
	mapping, err = normalizeClaimMappingFields(mapping)
	if err != nil {
		return Identity{}, err
	}
	subject, err := firstSubjectClaim(primary, mapping.UserID)
	if err != nil {
		return Identity{}, fmt.Errorf("provider %q user_id: %w", providerID, err)
	}
	if subject == "" {
		return Identity{}, fmt.Errorf("provider %q has no nonempty user_id claim", providerID)
	}
	sets := append([]map[string]any{primary}, secondary...)
	identity := Identity{ProviderID: providerID, ExternalSubject: subject}
	if identity.Username, err = firstStringClaim(sets, mapping.Username); err != nil {
		return Identity{}, fmt.Errorf("provider %q username: %w", providerID, err)
	}
	if identity.Email, err = firstStringClaim(sets, mapping.Email); err != nil {
		return Identity{}, fmt.Errorf("provider %q email: %w", providerID, err)
	}
	if identity.Organization, err = firstStringClaim(sets, mapping.Organization); err != nil {
		return Identity{}, fmt.Errorf("provider %q organization: %w", providerID, err)
	}
	if identity.OrganizationID, err = firstStringClaim(sets, mapping.OrganizationID); err != nil {
		return Identity{}, fmt.Errorf("provider %q organization_id: %w", providerID, err)
	}
	return identity, nil
}

func firstSubjectClaim(claims map[string]any, pointers []string) (string, error) {
	for _, pointer := range pointers {
		value, ok := valueAtJSONPointer(claims, pointer)
		if !ok || value == nil {
			continue
		}
		subject, err := normalizeSubjectValue(value)
		if err != nil {
			return "", fmt.Errorf("claim at %q: %w", pointer, err)
		}
		if subject != "" {
			return subject, nil
		}
	}
	return "", nil
}

// firstStringClaim exhausts one claim set's ordered fallbacks before using the
// next set. In OIDC this preserves ID-token priority for the complete field.
func firstStringClaim(sets []map[string]any, pointers []string) (string, error) {
	for _, claims := range sets {
		for _, pointer := range pointers {
			value, ok := valueAtJSONPointer(claims, pointer)
			if !ok || value == nil {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("claim at %q must be a string", pointer)
			}
			if text != "" {
				return text, nil
			}
		}
	}
	return "", nil
}

func normalizeSubjectValue(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return "", fmt.Errorf("must not be empty")
		}
		return typed, nil
	case json.Number:
		return normalizeDecimalInteger(typed.String())
	case int:
		return big.NewInt(int64(typed)).String(), nil
	case int8:
		return big.NewInt(int64(typed)).String(), nil
	case int16:
		return big.NewInt(int64(typed)).String(), nil
	case int32:
		return big.NewInt(int64(typed)).String(), nil
	case int64:
		return big.NewInt(typed).String(), nil
	case uint:
		return new(big.Int).SetUint64(uint64(typed)).String(), nil
	case uint8:
		return new(big.Int).SetUint64(uint64(typed)).String(), nil
	case uint16:
		return new(big.Int).SetUint64(uint64(typed)).String(), nil
	case uint32:
		return new(big.Int).SetUint64(uint64(typed)).String(), nil
	case uint64:
		return new(big.Int).SetUint64(typed).String(), nil
	case float32, float64:
		return "", fmt.Errorf("floating-point user IDs are forbidden because they lose precision")
	default:
		return "", fmt.Errorf("must be a string or json.Number integer")
	}
}

func normalizeDecimalInteger(text string) (string, error) {
	integer, ok := new(big.Int).SetString(text, 10)
	if !ok {
		return "", fmt.Errorf("JSON numeric user ID must be an integer without exponent or fraction")
	}
	return integer.String(), nil
}
