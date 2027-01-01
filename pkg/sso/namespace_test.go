package sso

import "testing"

func TestProviderIdentitySourceNormalization(t *testing.T) {
	provider := testProvider(ProviderTypeGenericOIDC)
	provider.Config["issuer_url"] = "https://ISSUER.example:443/realm/"
	source, err := ProviderIdentitySource(provider)
	if err != nil || source != "https://issuer.example/realm/" {
		t.Fatalf("normalized issuer = %q, %v", source, err)
	}
	withoutSlash := testProvider(ProviderTypeGenericOIDC)
	withoutSlash.Config["issuer_url"] = "https://issuer.example/realm"
	otherSource, err := ProviderIdentitySource(withoutSlash)
	if err != nil || otherSource == source {
		t.Fatalf("significant OIDC trailing slash was conflated: %q vs %q", source, otherSource)
	}
	visitor := testProvider(ProviderTypeVisitor)
	if source, err := ProviderIdentitySource(visitor); err != nil || source != "" {
		t.Fatalf("visitor acquired identity source %q, %v", source, err)
	}
	disabled := testProvider(ProviderTypeGenericOIDC)
	disabled.Enabled = false
	if source, err := ProviderIdentitySource(disabled); err != nil || source != "" {
		t.Fatalf("disabled template acquired identity source %q, %v", source, err)
	}
}

func TestEntraIdentitySourceIncludesTenantWithCustomAuthority(t *testing.T) {
	first := testProvider(ProviderTypeEntraID)
	first.Config["authority_url"] = "https://login.example/common"
	first.Config["tenant_id"] = "tenant-a"
	second := testProvider(ProviderTypeEntraID)
	second.Config["authority_url"] = "https://login.example/common"
	second.Config["tenant_id"] = "tenant-b"
	firstSource, err := ProviderIdentitySource(first)
	if err != nil {
		t.Fatal(err)
	}
	secondSource, err := ProviderIdentitySource(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstSource == secondSource {
		t.Fatal("Entra tenant change was hidden by a shared authority URL")
	}
}
