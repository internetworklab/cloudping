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
