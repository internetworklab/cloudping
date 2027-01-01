package ssoweb

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/confidential"
	pkghandler "github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/sso"
)

const testIcon = "data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciLz4="

func testProviders() []sso.Provider {
	return []sso.Provider{
		{ID: "visitor", Type: sso.ProviderTypeVisitor, DisplayName: "Visitor", Enabled: true, IconDataURL: testIcon, Config: map[string]any{}},
		{ID: "github", Type: sso.ProviderTypeGitHub, DisplayName: "GitHub", Enabled: true, IconDataURL: testIcon, Config: map[string]any{"client_id": "id", "client_secret": "secret", "redirect_url": "https://hub.example/api/login/as/github/auth"}},
		{ID: "google", Type: sso.ProviderTypeGoogle, DisplayName: "Google", Enabled: true, IconDataURL: testIcon, Config: map[string]any{"client_id": "id", "client_secret": "secret", "redirect_url": "https://hub.example/api/login/as/google/auth"}},
		{ID: "entra", Type: sso.ProviderTypeEntraID, DisplayName: "Entra ID", Enabled: true, IconDataURL: testIcon, Config: map[string]any{"tenant_id": "tenant", "client_id": "id", "client_secret": "secret", "redirect_url": "https://hub.example/api/login/as/entra/auth"}},
		{ID: "iedon", Type: sso.ProviderTypeGenericOIDC, DisplayName: "iEdon", Enabled: true, IconDataURL: testIcon, Config: map[string]any{"issuer_url": "https://auth.iedon.net", "client_id": "id", "client_secret": "secret", "redirect_url": "https://hub.example/api/login/as/iedon/auth"}},
		{ID: "kioubit", Type: sso.ProviderTypeGenericOIDC, DisplayName: "Kioubit", Enabled: true, IconDataURL: testIcon, Config: map[string]any{"issuer_url": "https://dn42.g-load.eu", "client_id": "id", "client_secret": "secret", "redirect_url": "https://hub.example/api/login/as/kioubit/auth"}},
	}
}

func newTestRegistry() *Registry {
	return NewRegistry(Config{
		SessionLifespan: time.Hour, VisitorHandler: &pkghandler.VisitorLoginHandler{},
		EntraClientFactory: func(_, _, _ string) (confidential.Client, error) { return confidential.Client{}, nil },
	})
}

func getProviders(t *testing.T, registry *Registry) (ProvidersResponse, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/login/providers", nil)
	recorder := httptest.NewRecorder()
	registry.ServeProvidersHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("providers status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", recorder.Header().Get("Cache-Control"))
	}
	var response ProvidersResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response, recorder.Body.String()
}

func TestRegistryPublishesAllProviderTypesWithoutSecrets(t *testing.T) {
	registry := newTestRegistry()
	if err := registry.Apply(testProviders()); err != nil {
		t.Fatal(err)
	}
	response, raw := getProviders(t, registry)
	if len(response.Providers) != 6 {
		t.Fatalf("providers = %d, want 6: %+v", len(response.Providers), response.Providers)
	}
	if strings.Contains(raw, "client_secret") || strings.Contains(raw, "secret") || strings.Contains(raw, "config") {
		t.Fatalf("public response leaked private config: %s", raw)
	}
	wantTypes := map[string]sso.ProviderType{}
	for _, item := range response.Providers {
		wantTypes[item.ID] = item.Type
		if item.IconDataURL != testIcon {
			t.Errorf("provider %q icon = %q", item.ID, item.IconDataURL)
		}
		if item.Type == sso.ProviderTypeVisitor && item.StartURL != "/api/login/as/visitor" {
			t.Errorf("visitor start_url = %q", item.StartURL)
		}
		if item.Type != sso.ProviderTypeVisitor && item.StartURL != "/api/login/as/"+item.ID+"/start" {
			t.Errorf("provider %q start_url = %q", item.ID, item.StartURL)
		}
	}
	for _, provider := range testProviders() {
		if wantTypes[provider.ID] != provider.Type {
			t.Errorf("provider %q type = %q, want %q", provider.ID, wantTypes[provider.ID], provider.Type)
		}
	}
}

func TestRegistrySortsProvidersByOrderThenID(t *testing.T) {
	registry := newTestRegistry()
	providers := testProviders()
	orders := map[string]int{"visitor": 10, "github": 10, "google": 1, "entra": 10, "iedon": 5, "kioubit": 10}
	for i := range providers {
		providers[i].DisplayName = "Same display name"
		providers[i].SortOrder = orders[providers[i].ID]
	}
	if err := registry.Apply(providers); err != nil {
		t.Fatal(err)
	}
	response, _ := getProviders(t, registry)
	wantIDs := []string{"google", "iedon", "entra", "github", "kioubit", "visitor"}
	wantOrders := []int{1, 5, 10, 10, 10, 10}
	for i, provider := range response.Providers {
		if provider.ID != wantIDs[i] || provider.SortOrder != wantOrders[i] {
			t.Fatalf("provider %d = %+v, want %s at order %d", i, provider, wantIDs[i], wantOrders[i])
		}
	}
}

func TestRegistryHotUpdateAndTypeChangeKeepsLastGoodSnapshot(t *testing.T) {
	registry := newTestRegistry()
	initial := testProviders()
	if err := registry.Apply(initial); err != nil {
		t.Fatal(err)
	}
	updated := testProviders()[1:5]
	updated = append(updated, sso.Provider{ID: "acme", Type: sso.ProviderTypeGenericOIDC, DisplayName: "Acme ID", Enabled: true, IconDataURL: testIcon, Config: map[string]any{
		"issuer_url": "https://login.acme.test/realms/main", "client_id": "acme-client", "client_secret": "secret", "redirect_url": "https://hub.example/api/login/as/acme/auth",
	}})
	if err := registry.Apply(updated); err != nil {
		t.Fatal(err)
	}
	response, _ := getProviders(t, registry)
	if len(response.Providers) != 5 || response.Providers[len(response.Providers)-1].ID == "visitor" {
		t.Fatalf("unexpected hot-updated providers: %+v", response.Providers)
	}
	foundAcme := false
	for _, item := range response.Providers {
		if item.ID == "acme" && item.Type == sso.ProviderTypeGenericOIDC && item.DisplayName == "Acme ID" {
			foundAcme = true
		}
		if item.ID == "visitor" || item.ID == "kioubit" {
			t.Errorf("removed provider still public: %+v", item)
		}
	}
	if !foundAcme {
		t.Fatalf("arbitrary generic OIDC provider not published: %+v", response.Providers)
	}
	recorder := httptest.NewRecorder()
	registry.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/login/as/visitor", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("removed visitor route = %d, want 404", recorder.Code)
	}

	before, _ := getProviders(t, registry)
	changedType := append([]sso.Provider(nil), updated...)
	changedType[0].Type = sso.ProviderTypeGoogle
	if err := registry.Apply(changedType); err == nil {
		t.Fatal("expected provider type change to fail")
	}
	after, _ := getProviders(t, registry)
	if len(after.Providers) != len(before.Providers) {
		t.Fatalf("invalid update changed snapshot: before=%+v after=%+v", before.Providers, after.Providers)
	}
	for i := range before.Providers {
		if after.Providers[i] != before.Providers[i] {
			t.Fatalf("invalid update changed provider %d: before=%+v after=%+v", i, before.Providers[i], after.Providers[i])
		}
	}
}

func TestRegistryEmptySnapshotAndMethodGuards(t *testing.T) {
	registry := newTestRegistry()
	response, raw := getProviders(t, registry)
	if len(response.Providers) != 0 || raw != "{\"providers\":[]}\n" {
		t.Fatalf("empty providers = %s", raw)
	}
	recorder := httptest.NewRecorder()
	registry.ServeProvidersHTTP(recorder, httptest.NewRequest(http.MethodPost, "/login/providers", nil))
	if recorder.Code != http.StatusMethodNotAllowed || recorder.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST providers = %d Allow=%q", recorder.Code, recorder.Header().Get("Allow"))
	}
}

func TestRegistryIdentityNamespaceSurvivesDeletionAndFailedApply(t *testing.T) {
	registry := newTestRegistry()
	initial := testProviders()
	if err := registry.Apply(initial); err != nil {
		t.Fatal(err)
	}
	before, _ := getProviders(t, registry)
	changed := testProviders()
	for i := range changed {
		if changed[i].ID == "iedon" {
			changed[i].Config["issuer_url"] = "https://different-idp.example"
		}
	}
	if err := registry.Apply(changed); err == nil {
		t.Fatal("issuer change with a stable provider ID was accepted")
	}
	after, _ := getProviders(t, registry)
	if len(after.Providers) != len(before.Providers) {
		t.Fatal("failed identity source update replaced last-good snapshot")
	}
	if err := registry.Apply(nil); err != nil {
		t.Fatal(err)
	}
	recreated := testProviders()[4:5]
	recreated[0].Config["issuer_url"] = "https://different-idp.example"
	if err := registry.Apply(recreated); err == nil {
		t.Fatal("delete/recreate with a different issuer was accepted")
	}
	recreated[0].Config["issuer_url"] = "https://auth.iedon.net"
	if err := registry.Apply(recreated); err != nil {
		t.Fatalf("recreating the same IdP with the same provider ID should remain valid: %v", err)
	}
}

func TestRegistryClaimMappingHotUpdateAndLastGoodHandler(t *testing.T) {
	registry := newTestRegistry()
	provider := testProviders()[4]
	mapping := sso.ClaimMapping{ID: "corp", UserID: []string{"/sub"}, Username: []string{"/name"}}
	provider.ClaimMappingID = mapping.ID
	if err := registry.Apply([]sso.Provider{provider}); err == nil {
		t.Fatal("legacy Apply accepted an unresolved mapping reference")
	}
	if err := registry.ApplySnapshot(sso.Snapshot{Providers: []sso.Provider{provider}, FieldMappings: []sso.ClaimMapping{mapping}}); err != nil {
		t.Fatal(err)
	}
	first := registry.current.Load().entries[provider.ID].handler.(*pkghandler.GenericOIDCLoginHandler)
	if len(first.ClaimMapping.Username) != 1 || first.ClaimMapping.Username[0] != "/name" {
		t.Fatalf("initial handler mapping = %+v", first.ClaimMapping)
	}
	mapping.Username = []string{"/display_name", "/name"}
	resolved, err := sso.NormalizeSnapshot(sso.Snapshot{Providers: []sso.Provider{provider}, FieldMappings: []sso.ClaimMapping{mapping}})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Apply(resolved.Providers); err != nil {
		t.Fatalf("legacy Apply with Store-resolved providers failed: %v", err)
	}
	second := registry.current.Load().entries[provider.ID].handler.(*pkghandler.GenericOIDCLoginHandler)
	if first == second || len(second.ClaimMapping.Username) != 2 || second.ClaimMapping.Username[0] != "/display_name" {
		t.Fatal("legacy hot update did not rebuild the handler with the new mapping")
	}
	if err := registry.ApplySnapshot(sso.Snapshot{Providers: []sso.Provider{provider}}); err == nil {
		t.Fatal("snapshot with a missing mapping was accepted")
	}
	if got := registry.current.Load().entries[provider.ID].handler; got != second {
		t.Fatal("invalid mapping update replaced the last-good handler")
	}
}

func TestRegistryVisitorHandlerHasProviderSpecificIdentity(t *testing.T) {
	registry := newTestRegistry()
	visitor := testProviders()[0]
	if err := registry.Apply([]sso.Provider{visitor}); err != nil {
		t.Fatal(err)
	}
	cloned := registry.current.Load().entries[visitor.ID].handler.(*pkghandler.VisitorLoginHandler)
	if cloned == registry.config.VisitorHandler || cloned.ProviderID != visitor.ID || registry.config.VisitorHandler.ProviderID != "" {
		t.Fatal("visitor provider ID leaked through a shared handler or was not injected")
	}
}
