package handler

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/sso"
)

func TestSessionSubjectCompatibilityAndCollisionResistance(t *testing.T) {
	tests := []struct {
		name         string
		providerType sso.ProviderType
		providerID   string
		prefix       string
		external     string
		want         string
	}{
		{"legacy GitHub", sso.ProviderTypeGitHub, "github", "", "123", "github:123"},
		{"GitHub instance", sso.ProviderTypeGitHub, "work", "github:work", "123", "github:work:123"},
		{"legacy Google", sso.ProviderTypeGoogle, "google", "", "subject", "google:subject"},
		{"Google instance", sso.ProviderTypeGoogle, "work", "google:work", "subject", "google:work:subject"},
		{"OIDC one", sso.ProviderTypeGenericOIDC, "one", "", "same", "oidc-one:same"},
		{"OIDC two", sso.ProviderTypeGenericOIDC, "two", "", "same", "oidc-two:same"},
		{"Entra", sso.ProviderTypeEntraID, "corp", "", "object", "entraid-corp:object"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := sessionSubject(test.providerType, test.providerID, test.prefix, test.external); got != test.want {
				t.Fatalf("subject = %q, want %q", got, test.want)
			}
		})
	}
	legacyInstance := sessionSubject(sso.ProviderTypeGoogle, "a", "google:a", "b")
	ambiguousDefault := sessionSubject(sso.ProviderTypeGoogle, "google", "", "a:b")
	wantVersioned := "sso2:google:" + base64.RawURLEncoding.EncodeToString([]byte("a:b"))
	if legacyInstance != "google:a:b" || ambiguousDefault != wantVersioned || legacyInstance == ambiguousDefault {
		t.Fatalf("Google collision regression: legacy=%q default=%q want=%q", legacyInstance, ambiguousDefault, wantVersioned)
	}
	githubInstance := sessionSubject(sso.ProviderTypeGitHub, "a", "github:a", "b")
	githubDefault := sessionSubject(sso.ProviderTypeGitHub, "github", "", "a:b")
	if githubInstance == githubDefault || !strings.HasPrefix(githubDefault, "sso2:github:") {
		t.Fatalf("GitHub custom-ID collision was not prevented: %q vs %q", githubInstance, githubDefault)
	}
}

func TestNewSessionMapClaimsIncludesNormalizedIdentity(t *testing.T) {
	identity := sso.Identity{ProviderID: "corp", ExternalSubject: "external", Username: "alice", Email: "alice@example.test", Organization: "Org", OrganizationID: "org-id"}
	claims, err := newSessionMapClaims(identity, "oidc-corp:external", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"sub": "oidc-corp:external", "username": "alice", "idp_id": "corp", "external_subject": "external", "email": "alice@example.test", "organization": "Org", "organization_id": "org-id"} {
		if got := claims[key]; got != want {
			t.Errorf("claim %s = %#v, want %q", key, got, want)
		}
	}
}
