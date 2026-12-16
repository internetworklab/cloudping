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
