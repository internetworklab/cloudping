package cli

import (
	"testing"

	"github.com/alecthomas/kong"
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
}
