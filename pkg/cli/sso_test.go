package cli

import (
	"strings"
	"testing"
)

func TestReadSSOProvidersExpandsEnvironmentWithoutJSONInjection(t *testing.T) {
	secret := "quote\" dollar$ newline\nvalue"
	t.Setenv("TEST_SSO_CLIENT_ID", "client-id")
	t.Setenv("TEST_SSO_SECRET", secret)
	t.Setenv("TEST_SSO_DOMAIN", "hub.example.test")
	input := `{"providers":[{"id":"github","type":"github","display_name":"GitHub","enabled":true,"config":{"client_id":"${TEST_SSO_CLIENT_ID}","client_secret":"${TEST_SSO_SECRET}","redirect_url":"https://${TEST_SSO_DOMAIN}/api/login/as/github/auth"}}]}`
	providers, err := readSSOProviders(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 {
		t.Fatalf("providers = %d", len(providers))
	}
	config := providers[0].Config
	if config["client_id"] != "client-id" || config["client_secret"] != secret {
		t.Fatal("environment expansion changed credentials")
	}
	if config["redirect_url"] != "https://hub.example.test/api/login/as/github/auth" {
		t.Fatalf("redirect_url = %q", config["redirect_url"])
	}
}

func TestReadSSOProvidersRejectsMissingEnvironmentAndTrailingJSON(t *testing.T) {
	if _, err := readSSOProviders(strings.NewReader(`{"providers":[],"value":"${MISSING_SSO_VALUE}"}`)); err == nil || !strings.Contains(err.Error(), "MISSING_SSO_VALUE") {
		t.Fatalf("missing environment error = %v", err)
	}
	if _, err := readSSOProviders(strings.NewReader(`{"providers":[]} {}`)); err == nil {
		t.Fatal("expected trailing JSON to fail")
	}
}

func TestReadSSOImportSupportsOptionalClaimMappings(t *testing.T) {
	input := `{"providers":[{"id":"acme","type":"generic_oidc","display_name":"Acme","enabled":true,"claim_mapping_id":"corp","config":{"issuer_url":"https://issuer.example","client_id":"client","client_secret":"test-only-secret","redirect_url":"https://hub.example/api/login/as/acme/auth"}}],"field_mappings":[{"id":"corp","user_id":["/employee_id","/sub"],"username":["/name"],"email":["/email"],"organization":["/org/name"],"organization_id":["/org/id"]}]}`
	document, err := readSSOImport(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(document.Providers) != 1 || len(document.FieldMappings) != 1 || document.Providers[0].ClaimMappingID != "corp" || document.FieldMappings[0].UserID[0] != "/employee_id" {
		t.Fatalf("unexpected CLI import document: %+v", document)
	}
}
