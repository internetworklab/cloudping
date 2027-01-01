package source

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/safemap"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func registerTestNode(t *testing.T, registry *nodereg.ConnRegistry, key, name string, attributes nodereg.ConnectionAttributes) {
	registerTestNodeForSubject(t, registry, key, name, attributes, "")
}

func registerTestNodeForSubject(t *testing.T, registry *nodereg.ConnRegistry, key, name string, attributes nodereg.ConnectionAttributes, subject string) {
	t.Helper()
	registry.OpenConnection(key)
	payload := nodereg.RegisterPayload{NodeName: name, Ephemeral: subject != ""}
	var claims *jwt.RegisteredClaims
	if subject != "" {
		claims = &jwt.RegisteredClaims{Subject: subject}
	}
	if err := registry.Register(key, payload, claims); err != nil {
		t.Fatal(err)
	}
	attributes[nodereg.AttributeKeyNodeName] = name
	if err := registry.SetAttributes(key, &nodereg.AttributesAnnouncementPayload{Attributes: attributes}); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryProviderMergesSameNameCapabilitiesDeterministically(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registerTestNodeForSubject(t, registry, "0-other", "shared", nodereg.ConnectionAttributes{
		nodereg.AttributeKeyPingCapability: "true", nodereg.AttributeKeySupportTCP: "true",
		nodereg.AttributeKeyCountryCode: "ZZ", nodereg.AttributeKeyCityName: "Other Owner",
	}, "other")
	registerTestNodeForSubject(t, registry, "b-tcp", "shared", nodereg.ConnectionAttributes{
		nodereg.AttributeKeySupportTCP: "true", nodereg.AttributeKeyCountryCode: "CA", nodereg.AttributeKeyCityName: "TCP Instance",
	}, "owner")
	registerTestNodeForSubject(t, registry, "a-metadata", "shared", nodereg.ConnectionAttributes{
		nodereg.AttributeKeyPingCapability: "true", nodereg.AttributeKeyCountryCode: "US", nodereg.AttributeKeyCityName: "Stable Metadata",
		nodereg.AttributeKeyASN: "AS64500", nodereg.AttributeKeyISP: "Example Net",
	}, "owner")
	registerTestNodeForSubject(t, registry, "c-more-caps", "shared", nodereg.ConnectionAttributes{
		nodereg.AttributeKeySupportUDP: "true", nodereg.AttributeKeySupportPMTU: "true",
	}, "owner")
	provider := &RegistryProvider{Registry: registry}
	ownerContext := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "owner")
	items, err := provider.List(ownerContext)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].NodeName != "shared" {
		t.Fatalf("merged sources = %+v", items)
	}
	if got := strings.Join(items[0].Capabilities, ","); got != "ping,udp,tcp,pmtu" {
		t.Fatalf("merged capabilities = %q", got)
	}
	if items[0].CountryCode != "US" || items[0].City != "Stable Metadata" || items[0].ASN != "AS64500" || items[0].ISP != "Example Net" {
		t.Fatalf("metadata did not use deterministic first visible key: %+v", items[0])
	}
	for iteration := 0; iteration < 20; iteration++ {
		again, err := provider.List(ownerContext)
		if err != nil || !reflect.DeepEqual(again, items) {
			t.Fatalf("source listing changed across iterations: %+v, %v", again, err)
		}
	}
	otherContext := context.WithValue(context.Background(), pkgutils.CtxKeySubjectId, "other")
	other, err := provider.List(otherContext)
	if err != nil || len(other) != 1 || other[0].CountryCode != "ZZ" || strings.Join(other[0].Capabilities, ",") != "ping,tcp" {
		t.Fatalf("cross-owner source isolation failed: %+v, %v", other, err)
	}
	anonymous, err := provider.List(context.Background())
	if err != nil || len(anonymous) != 0 {
		t.Fatalf("ephemeral sources leaked to anonymous owner: %+v, %v", anonymous, err)
	}
}

func TestRegistryProviderSortsAndWhitelistsSourceView(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registerTestNode(t, registry, "b", "z-source", nodereg.ConnectionAttributes{nodereg.AttributeKeyPingCapability: "true", nodereg.AttributeKeyRespondRange: "203.0.113.0/24"})
	registerTestNode(t, registry, "a", "a-source", nodereg.ConnectionAttributes{nodereg.AttributeKeyPingCapability: "true", nodereg.AttributeKeySupportUDP: "true", nodereg.AttributeKeyCountryCode: "US", nodereg.AttributeKeyCityName: "Test City"})
	provider := &RegistryProvider{Registry: registry}
	items, err := provider.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].NodeName != "a-source" || items[1].NodeName != "z-source" {
		t.Fatalf("source order = %+v", items)
	}
	if got := strings.Join(items[0].Capabilities, ","); got != "ping,udp" {
		t.Fatalf("capabilities = %q", got)
	}
	encoded, _ := json.Marshal(items)
	for _, forbidden := range []string{"RespondRange", "Backhaul", "Claims", "OwnerSubject", "attributes"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("public source DTO leaked %q: %s", forbidden, encoded)
		}
	}
}

func TestStaticProviderHonorsContextAndSorts(t *testing.T) {
	provider := StaticProvider{{NodeName: "z"}, {NodeName: "a"}}
	items, err := provider.List(context.Background())
	if err != nil || items[0].NodeName != "a" {
		t.Fatalf("static source sort = %+v, %v", items, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := provider.List(ctx); err == nil {
		t.Fatal("canceled source lookup succeeded")
	}
}
