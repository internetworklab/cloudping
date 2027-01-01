package cli

import (
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func TestHubDefaultsToProductionAgentExecutor(t *testing.T) {
	var root struct {
		Hub HubCmd `cmd:"hub"`
	}
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"hub"}); err != nil {
		t.Fatal(err)
	}
	if root.Hub.TaskExecutor != "agent" {
		t.Fatalf("default Task executor = %q, want agent", root.Hub.TaskExecutor)
	}
	if root.Hub.MongoDBURIFromEnv != "CLOUDPING_MONGODB_URI" {
		t.Fatalf("MongoDB environment name = %q", root.Hub.MongoDBURIFromEnv)
	}
	if root.Hub.QUICJWTAuthListenAddress != ":18448" {
		t.Fatalf("default JWT QUIC listener = %q", root.Hub.QUICJWTAuthListenAddress)
	}
	if root.Hub.PublicHTTPSListenAddress != "" || root.Hub.PublicHTTP3ListenAddress != "" {
		t.Fatalf("TLS public listeners must default to disabled: HTTPS=%q H3=%q", root.Hub.PublicHTTPSListenAddress, root.Hub.PublicHTTP3ListenAddress)
	}
	if root.Hub.RedirectIfNoAuth != "/login" || root.Hub.VisitorSessionTicketGenIntv.String() != "1s" {
		t.Fatalf("migrated Web defaults: redirect=%q visitor interval=%s", root.Hub.RedirectIfNoAuth, root.Hub.VisitorSessionTicketGenIntv)
	}
	root.Hub = HubCmd{}
	if _, err := parser.Parse([]string{"hub", "--public-http-listen-address=127.0.0.1:8080", "--public-https-listen-address=127.0.0.1:8443", "--public-http3-listen-address=127.0.0.1:8443"}); err != nil {
		t.Fatal(err)
	}
	if root.Hub.PublicHTTPListenAddress != "127.0.0.1:8080" || root.Hub.PublicHTTPSListenAddress != "127.0.0.1:8443" || root.Hub.PublicHTTP3ListenAddress != "127.0.0.1:8443" {
		t.Fatalf("public listener flags were not parsed: %+v", root.Hub)
	}
}

func TestHubRequiresMongoDBBeforeStartingListeners(t *testing.T) {
	t.Setenv("CLOUDPING_TEST_MISSING_MONGODB_URI", "")
	cmd := HubCmd{MongoDBURIFromEnv: "CLOUDPING_TEST_MISSING_MONGODB_URI"}
	if err := cmd.Run(&pkgutils.GlobalSharedContext{}); err == nil || !strings.Contains(err.Error(), "MongoDB is required") {
		t.Fatalf("missing MongoDB error = %v", err)
	}
	cmd.MongoDBURIFromEnv = ""
	if err := cmd.Run(&pkgutils.GlobalSharedContext{}); err == nil || !strings.Contains(err.Error(), "mongodb-uri-from-env") {
		t.Fatalf("empty MongoDB environment name error = %v", err)
	}
}

func TestMockTaskSourcesAdvertiseDNS(t *testing.T) {
	sources, err := newMockTaskSources([]string{"mock-a", "mock-a", " mock-b "})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 {
		t.Fatalf("mock sources = %+v, want two unique sources", sources)
	}
	for _, item := range sources {
		if !hasSourceCapability(item, "ping") || !hasSourceCapability(item, "udp") || !hasSourceCapability(item, "dns") {
			t.Fatalf("mock source %q capabilities = %v", item.NodeName, item.Capabilities)
		}
	}
	if _, err := newMockTaskSources([]string{" "}); err == nil || !strings.Contains(err.Error(), "cannot be empty") {
		t.Fatalf("empty mock source error = %v", err)
	}
}
