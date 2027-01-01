package ssoweb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/sso"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type Provider struct {
	ID          string           `json:"id"`
	Type        sso.ProviderType `json:"type"`
	DisplayName string           `json:"display_name"`
	SortOrder   int              `json:"sort_order"`
	IconDataURL string           `json:"icon_data_url"`
	StartURL    string           `json:"start_url"`
}

type ProvidersResponse struct {
	Providers []Provider `json:"providers"`
}

type EntraClientFactory func(authority, clientID, clientSecret string) (confidential.Client, error)

type Config struct {
	SessionLifespan    time.Duration
	TokenIssuer        pkgauth.JWTIssuer
	NonceIssuer        pkgauth.NonceIssuer
	VisitorHandler     *pkghandler.VisitorLoginHandler
	EntraClientFactory EntraClientFactory // Optional test hook; production uses confidential.New.
}

type loginEntry struct {
	handler http.Handler
	visitor bool
}

type snapshot struct {
	entries map[string]loginEntry
	types   map[string]sso.ProviderType
	public  []Provider
}

type Registry struct {
	config     Config
	current    atomic.Pointer[snapshot]
	mu         sync.Mutex
	namespaces map[string]sso.IdentityNamespace
}

func NewRegistry(config Config) *Registry {
	r := &Registry{config: config, namespaces: map[string]sso.IdentityNamespace{}}
	r.current.Store(&snapshot{entries: map[string]loginEntry{}, types: map[string]sso.ProviderType{}, public: []Provider{}})
	return r
}

func additionalSubjectPrefix(provider sso.Provider) string {
	defaultID := string(provider.Type)
	if provider.ID == defaultID {
		return ""
	}
	return fmt.Sprintf("%s:%s", provider.Type, provider.ID)
}

func buildHandler(config Config, provider sso.Provider) (http.Handler, error) {
	decoded, err := sso.DecodeProviderConfig(provider)
	if err != nil {
		return nil, err
	}
	mapping, err := sso.ResolvedMapping(provider)
	if err != nil {
		return nil, err
	}
	switch provider.Type {
	case sso.ProviderTypeGitHub:
		settings, ok := decoded.(*sso.GitHubConfig)
		if !ok {
			return nil, fmt.Errorf("provider %q has incompatible GitHub config", provider.ID)
		}
		return &pkghandler.GithubOAuthLoginHandler{
			SessionLifespan: config.SessionLifespan, TokenIssuer: config.TokenIssuer, NonceIssuer: config.NonceIssuer,
			GithubOAuthClientId: settings.ClientID, GithubOAuthAppSecret: settings.ClientSecret,
			GithubOAuthRedirURL: settings.RedirectURL, GithubOAuthScope: strings.Join(settings.Scopes, " "),
			GithubOAuthLoginPage: settings.AuthorizeURL, GithubOAuthTokenEndpoint: settings.TokenURL,
			GithubOAuthUserInfoURL: settings.UserInfoURL, GithubOAuthRevocationURL: settings.RevocationURL,
			AdditionalSubjectPrefix: additionalSubjectPrefix(provider), LoginSuccessRedirectURL: "/",
			ProviderID: provider.ID, ClaimMapping: mapping,
		}, nil
	case sso.ProviderTypeGoogle:
		settings, ok := decoded.(*sso.GoogleConfig)
		if !ok {
			return nil, fmt.Errorf("provider %q has incompatible Google config", provider.ID)
		}
		return &pkghandler.GoogleOAuthLoginHandler{
			SessionLifespan: config.SessionLifespan, TokenIssuer: config.TokenIssuer, NonceIssuer: config.NonceIssuer,
			GoogleOAuthClientId: settings.ClientID, GoogleOAuthClientSecret: settings.ClientSecret,
			GoogleOAuthRedirURL: settings.RedirectURL, GoogleOAuthScope: strings.Join(settings.Scopes, " "),
			GoogleOAuthLoginPage: settings.AuthorizeURL, GoogleOAuthTokenEndpoint: settings.TokenURL,
			GoogleOAuthUserInfoEndpoint: settings.UserInfoURL, GoogleOAuthRevocationEndpoint: settings.RevocationURL,
			AdditionalSubjectPrefix: additionalSubjectPrefix(provider), LoginSuccessRedirectURL: "/",
			ProviderID: provider.ID, ClaimMapping: mapping,
		}, nil
	case sso.ProviderTypeGenericOIDC:
		settings, ok := decoded.(*sso.GenericOIDCConfig)
		if !ok {
			return nil, fmt.Errorf("provider %q has incompatible generic OIDC config", provider.ID)
		}
		return &pkghandler.GenericOIDCLoginHandler{
			SessionLifespan: config.SessionLifespan, TokenIssuer: config.TokenIssuer, NonceIssuer: config.NonceIssuer,
			ProviderName: provider.ID, IssuerURL: settings.IssuerURL, ClientId: settings.ClientID,
			ClientSecret: settings.ClientSecret, RedirectURL: settings.RedirectURL,
			Scope: strings.Join(settings.Scopes, " "), LoginSuccessRedirectURL: "/",
			ClaimMapping: mapping,
		}, nil
	case sso.ProviderTypeEntraID:
		settings, ok := decoded.(*sso.EntraIDConfig)
		if !ok {
			return nil, fmt.Errorf("provider %q has incompatible Entra ID config", provider.ID)
		}
		authority := settings.AuthorityURL
		if authority == "" {
			authority = fmt.Sprintf("https://login.microsoftonline.com/%s", settings.TenantID)
		}
		var client confidential.Client
		if config.EntraClientFactory != nil {
			client, err = config.EntraClientFactory(authority, settings.ClientID, settings.ClientSecret)
		} else {
			var credential confidential.Credential
			credential, err = confidential.NewCredFromSecret(settings.ClientSecret)
			if err == nil {
				client, err = confidential.New(authority, settings.ClientID, credential)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("create Entra ID client: %w", err)
		}
		return &pkghandler.EntraIDLoginHandler{
			SessionLifespan: config.SessionLifespan, TokenIssuer: config.TokenIssuer, NonceIssuer: config.NonceIssuer,
			ProviderName: provider.ID, EntraIDTenantID: settings.TenantID, EntraIDClientID: settings.ClientID,
			EntraIDClientSecret: settings.ClientSecret, EntraIDRedirURL: settings.RedirectURL,
			EntraIDScope: strings.Join(settings.Scopes, " "), LoginSuccessRedirectURL: "/", MSALClient: client,
			ClaimMapping: mapping,
		}, nil
	case sso.ProviderTypeVisitor:
		if config.VisitorHandler == nil {
			return nil, fmt.Errorf("visitor login handler is not configured")
		}
		visitor := *config.VisitorHandler
		visitor.ProviderID = provider.ID
		return &visitor, nil
	default:
		return nil, fmt.Errorf("unsupported SSO provider type %q", provider.Type)
	}
}

func (r *Registry) Apply(providers []sso.Provider) error {
	return r.apply(providers, false)
}

// ApplySnapshot validates provider+mapping consistency before atomically
// replacing all login handlers and the public provider list.
func (r *Registry) ApplySnapshot(snapshot sso.Snapshot) error {
	normalized, err := sso.NormalizeSnapshot(snapshot)
	if err != nil {
		return err
	}
	return r.apply(normalized.Providers, true)
}

func (r *Registry) apply(providers []sso.Provider, resolvedSnapshot bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := &snapshot{entries: map[string]loginEntry{}, types: map[string]sso.ProviderType{}, public: []Provider{}}
	candidateNamespaces := map[string]sso.IdentityNamespace{}
	visitorCount := 0
	for _, provider := range providers {
		if err := sso.ValidateProvider(provider); err != nil {
			return fmt.Errorf("provider %q: %w", provider.ID, err)
		}
		source, err := sso.ProviderIdentitySource(provider)
		if err != nil {
			return fmt.Errorf("provider %q identity source: %w", provider.ID, err)
		}
		if source != "" {
			if binding, exists := r.namespaces[provider.ID]; exists && (binding.Type != provider.Type || binding.Source != source) {
				return fmt.Errorf("provider %q identity namespace is immutable; use a new provider ID for a different IdP", provider.ID)
			}
			candidateNamespaces[provider.ID] = sso.IdentityNamespace{ID: provider.ID, Type: provider.Type, Source: source}
		}
		if _, exists := next.types[provider.ID]; exists {
			return fmt.Errorf("duplicate provider id %q", provider.ID)
		}
		if !resolvedSnapshot && provider.ClaimMappingID != "" && len(provider.ResolvedClaimMapping.UserID) == 0 {
			return fmt.Errorf("provider %q claim mapping %q requires ApplySnapshot or a resolved Store snapshot", provider.ID, provider.ClaimMappingID)
		}
		next.types[provider.ID] = provider.Type
		if previous := r.current.Load(); previous != nil {
			if oldType, exists := previous.types[provider.ID]; exists && oldType != provider.Type {
				return fmt.Errorf("provider %q cannot change type from %q to %q", provider.ID, oldType, provider.Type)
			}
		}
		if !provider.Enabled {
			continue
		}
		if provider.Type == sso.ProviderTypeVisitor {
			visitorCount++
			if visitorCount > 1 {
				return fmt.Errorf("only one visitor provider may be enabled")
			}
		}
		handler, err := buildHandler(r.config, provider)
		if err != nil {
			return fmt.Errorf("build provider %q: %w", provider.ID, err)
		}
		next.entries[provider.ID] = loginEntry{handler: handler, visitor: provider.Type == sso.ProviderTypeVisitor}
		startURL := fmt.Sprintf("/api/login/as/%s/start", provider.ID)
		if provider.Type == sso.ProviderTypeVisitor {
			startURL = fmt.Sprintf("/api/login/as/%s", provider.ID)
		}
		next.public = append(next.public, Provider{
			ID: provider.ID, Type: provider.Type, DisplayName: provider.DisplayName,
			SortOrder:   provider.SortOrder,
			IconDataURL: provider.IconDataURL, StartURL: startURL,
		})
	}
	sort.Slice(next.public, func(i, j int) bool {
		if next.public[i].SortOrder == next.public[j].SortOrder {
			return next.public[i].ID < next.public[j].ID
		}
		return next.public[i].SortOrder < next.public[j].SortOrder
	})
	for id, binding := range candidateNamespaces {
		if _, exists := r.namespaces[id]; !exists {
			r.namespaces[id] = binding
		}
	}
	r.current.Store(next)
	return nil
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(pkgutils.ErrorResponse{Error: message})
}

func (r *Registry) ServeProvidersHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	current := r.current.Load()
	_ = json.NewEncoder(w).Encode(ProvidersResponse{Providers: current.public})
}

func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/login/as/")
	if path == req.URL.Path || path == "" {
		writeJSONError(w, http.StatusNotFound, "SSO provider not found")
		return
	}
	parts := strings.Split(path, "/")
	if len(parts) < 1 || len(parts) > 2 || parts[0] == "" {
		writeJSONError(w, http.StatusNotFound, "SSO provider not found")
		return
	}
	current := r.current.Load()
	entry, ok := current.entries[parts[0]]
	if !ok {
		writeJSONError(w, http.StatusNotFound, "SSO provider not found or disabled")
		return
	}
	if entry.visitor {
		if len(parts) != 1 {
			writeJSONError(w, http.StatusNotFound, "SSO provider not found")
			return
		}
	} else if len(parts) != 2 || (parts[1] != "start" && parts[1] != "auth") {
		writeJSONError(w, http.StatusNotFound, "SSO provider action not found")
		return
	}
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	entry.handler.ServeHTTP(w, req)
}
