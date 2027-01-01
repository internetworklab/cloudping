package sso

import "fmt"

// GitHubConfig is the typed configuration for GitHub and compatible enterprise deployments.
type GitHubConfig struct {
	ClientID          string   `json:"client_id"`
	ClientSecret      string   `json:"client_secret"`
	RedirectURL       string   `json:"redirect_url"`
	Scopes            []string `json:"scopes"`
	AuthorizeURL      string   `json:"authorize_url"`
	TokenURL          string   `json:"token_url"`
	UserInfoURL       string   `json:"userinfo_url"`
	RevocationURL     string   `json:"revocation_url"`
	AllowInsecureHTTP bool     `json:"allow_insecure_http"`
}

// GoogleConfig is the typed configuration for Google OAuth/OIDC.
type GoogleConfig struct {
	ClientID          string   `json:"client_id"`
	ClientSecret      string   `json:"client_secret"`
	RedirectURL       string   `json:"redirect_url"`
	Scopes            []string `json:"scopes"`
	AuthorizeURL      string   `json:"authorize_url"`
	TokenURL          string   `json:"token_url"`
	UserInfoURL       string   `json:"userinfo_url"`
	RevocationURL     string   `json:"revocation_url"`
	AllowInsecureHTTP bool     `json:"allow_insecure_http"`
}

// EntraIDConfig is the typed configuration for Microsoft Entra ID.
type EntraIDConfig struct {
	TenantID          string   `json:"tenant_id"`
	ClientID          string   `json:"client_id"`
	ClientSecret      string   `json:"client_secret"`
	RedirectURL       string   `json:"redirect_url"`
	Scopes            []string `json:"scopes"`
	AuthorityURL      string   `json:"authority_url"`
	AllowInsecureHTTP bool     `json:"allow_insecure_http"`
}

// GenericOIDCConfig is the typed configuration for a discovered OIDC issuer.
type GenericOIDCConfig struct {
	IssuerURL         string   `json:"issuer_url"`
	ClientID          string   `json:"client_id"`
	ClientSecret      string   `json:"client_secret"`
	RedirectURL       string   `json:"redirect_url"`
	Scopes            []string `json:"scopes"`
	AllowInsecureHTTP bool     `json:"allow_insecure_http"`
}

// VisitorConfig intentionally has no provider-controlled fields.
type VisitorConfig struct{}

// DecodeProviderConfig returns the type-specific configuration pointer with
// defaults applied. The input is never modified.
func DecodeProviderConfig(p Provider) (any, error) {
	normalized, err := NormalizeProvider(p)
	if err != nil {
		return nil, err
	}
	c := normalized.Config
	switch normalized.Type {
	case ProviderTypeGitHub:
		return &GitHubConfig{
			ClientID: c["client_id"].(string), ClientSecret: c["client_secret"].(string),
			RedirectURL: c["redirect_url"].(string), Scopes: append([]string(nil), c["scopes"].([]string)...),
			AuthorizeURL: c["authorize_url"].(string), TokenURL: c["token_url"].(string),
			UserInfoURL: c["userinfo_url"].(string), RevocationURL: c["revocation_url"].(string),
			AllowInsecureHTTP: c["allow_insecure_http"].(bool),
		}, nil
	case ProviderTypeGoogle:
		return &GoogleConfig{
			ClientID: c["client_id"].(string), ClientSecret: c["client_secret"].(string),
			RedirectURL: c["redirect_url"].(string), Scopes: append([]string(nil), c["scopes"].([]string)...),
			AuthorizeURL: c["authorize_url"].(string), TokenURL: c["token_url"].(string),
			UserInfoURL: c["userinfo_url"].(string), RevocationURL: c["revocation_url"].(string),
			AllowInsecureHTTP: c["allow_insecure_http"].(bool),
		}, nil
	case ProviderTypeEntraID:
		return &EntraIDConfig{
			TenantID: c["tenant_id"].(string), ClientID: c["client_id"].(string),
			ClientSecret: c["client_secret"].(string), RedirectURL: c["redirect_url"].(string),
			Scopes: append([]string(nil), c["scopes"].([]string)...), AuthorityURL: c["authority_url"].(string),
			AllowInsecureHTTP: c["allow_insecure_http"].(bool),
		}, nil
	case ProviderTypeGenericOIDC:
		return &GenericOIDCConfig{
			IssuerURL: c["issuer_url"].(string), ClientID: c["client_id"].(string),
			ClientSecret: c["client_secret"].(string), RedirectURL: c["redirect_url"].(string),
			Scopes:            append([]string(nil), c["scopes"].([]string)...),
			AllowInsecureHTTP: c["allow_insecure_http"].(bool),
		}, nil
	case ProviderTypeVisitor:
		return &VisitorConfig{}, nil
	default:
		return nil, fmt.Errorf("provider %q has unsupported type", normalized.ID)
	}
}
