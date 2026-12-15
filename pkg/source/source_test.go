package source

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/safemap"
)

func registerTestNode(t *testing.T, registry *nodereg.ConnRegistry, key, name string, attributes nodereg.ConnectionAttributes) {
	t.Helper()
	registry.OpenConnection(key, nil)
	if err := registry.Register(key, nodereg.RegisterPayload{NodeName: name}, nil); err != nil {
		t.Fatal(err)
	}
	attributes[nodereg.AttributeKeyNodeName] = name
	if err := registry.SetAttributes(key, &nodereg.AttributesAnnouncementPayload{Attributes: attributes}); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryProviderSortsAndWhitelistsSourceView(t *testing.T) {
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	registerTestNode(t, registry, "b", "z-source", nodereg.ConnectionAttributes{nodereg.AttributeKeyPingCapability: "true", nodereg.AttributeKeyHttpEndpoint: "https://secret-endpoint.invalid"})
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
	for _, forbidden := range []string{"secret-endpoint", "HttpEndpoint", "QUICConn", "Claims", "attributes"} {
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
