package sso

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNormalizeIdentityUsesRawNumbersAndJSONPointers(t *testing.T) {
	const rawID = "9007199254740993123456789"
	mapping := ClaimMapping{
		UserID:         []string{"/account/user~1id"},
		Username:       []string{"/profiles/0/name"},
		Email:          []string{"/contact/email"},
		Organization:   []string{"/organization/name"},
		OrganizationID: []string{"/organization/id"},
	}
	claims := map[string]any{
		"account":      map[string]any{"user/id": json.Number(rawID)},
		"profiles":     []any{map[string]any{"name": "alice"}},
		"contact":      map[string]any{"email": "alice@example.test"},
		"organization": map[string]any{"name": "Example Org", "id": "org-1"},
	}
	identity, err := NormalizeIdentity("acme", ProviderTypeGenericOIDC, mapping, claims)
	if err != nil {
		t.Fatal(err)
	}
	want := Identity{ProviderID: "acme", ExternalSubject: rawID, Username: "alice", Email: "alice@example.test", Organization: "Example Org", OrganizationID: "org-1"}
	if !reflect.DeepEqual(identity, want) {
		t.Fatalf("identity = %+v, want %+v", identity, want)
	}
	for _, value := range []any{float64(9007199254740992), float32(1), json.Number("1.5"), json.Number("1e3"), true, "", "   "} {
		if _, err := NormalizeIdentity("github", ProviderTypeGitHub, ClaimMapping{}, map[string]any{"id": value}); err == nil {
			t.Errorf("invalid user ID %#v (%T) accepted", value, value)
		}
	}
}

func TestNormalizeIdentityDefaultFallbacks(t *testing.T) {
	google, err := NormalizeIdentity("google", ProviderTypeGoogle, ClaimMapping{}, map[string]any{"id": "legacy-id", "name": "Google User"})
	if err != nil || google.ExternalSubject != "legacy-id" || google.Username != "Google User" {
		t.Fatalf("Google fallback = %+v, %v", google, err)
	}
	entra, err := NormalizeIdentity("entra", ProviderTypeEntraID, ClaimMapping{}, map[string]any{"sub": "stable-sub", "preferred_username": "preferred@example.test", "tid": "tenant-1"})
	if err != nil || entra.ExternalSubject != "stable-sub" || entra.Username != "preferred@example.test" || entra.OrganizationID != "tenant-1" {
		t.Fatalf("Entra fallback = %+v, %v", entra, err)
	}
	github, err := NormalizeIdentity("github", ProviderTypeGitHub, ClaimMapping{}, map[string]any{"id": json.Number("000123"), "login": "octo"})
	if err != nil || github.ExternalSubject != "123" || github.Username != "octo" {
		t.Fatalf("GitHub decimal normalization = %+v, %v", github, err)
	}
}

func TestNormalizeIdentityOIDCSourcePriorityAndSubjectIsolation(t *testing.T) {
	mapping := ClaimMapping{UserID: []string{"/sub"}, Username: []string{"/display", "/name"}, Email: []string{"/email"}}
	primary := map[string]any{"sub": "verified", "name": "token-name"}
	userinfo := map[string]any{"sub": "verified", "display": "userinfo-display", "name": "userinfo-name", "email": "user@example.test"}
	identity, err := NormalizeIdentity("acme", ProviderTypeGenericOIDC, mapping, primary, userinfo)
	if err != nil {
		t.Fatal(err)
	}
	if identity.Username != "token-name" || identity.Email != "user@example.test" {
		t.Fatalf("OIDC source priority was not preserved: %+v", identity)
	}
	custom := ClaimMapping{UserID: []string{"/account/id"}}
	if _, err := NormalizeIdentity("acme", ProviderTypeGenericOIDC, custom, map[string]any{"sub": "verified"}, map[string]any{"account": map[string]any{"id": "unverified"}}); err == nil {
		t.Fatal("user_id was read from UserInfo instead of verified ID token claims")
	}
	if _, err := NormalizeIdentity("acme", ProviderTypeGenericOIDC, ClaimMapping{}, map[string]any{"name": "missing subject"}); err == nil {
		t.Fatal("missing external subject was accepted")
	}
}
