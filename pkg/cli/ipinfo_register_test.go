package cli

import (
	"context"
	"testing"
	"time"

	"github.com/alecthomas/kong"
)

func TestControlTransportDefaultsToQUICAndAllowsWSS(t *testing.T) {
	var root struct {
		Agent    AgentCmd          `cmd:"agent"`
		Register IPInfoRegisterCmd `cmd:"register"`
	}
	parser, err := kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"agent"}); err != nil {
		t.Fatal(err)
	}
	if root.Agent.ControlTransport != "quic" || root.Agent.QUICServerAddress != "" {
		t.Fatalf("agent defaults = transport %q, QUIC %q", root.Agent.ControlTransport, root.Agent.QUICServerAddress)
	}
	root = struct {
		Agent    AgentCmd          `cmd:"agent"`
		Register IPInfoRegisterCmd `cmd:"register"`
	}{}
	parser, err = kong.New(&root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"register", "--control-transport=wss", "--server-address=wss://hub.example/ws"}); err != nil {
		t.Fatal(err)
	}
	if root.Register.ControlTransport != "wss" {
		t.Fatalf("provider control transport = %q", root.Register.ControlTransport)
	}
}

func TestIPInfoRegisterUsesEmptyClientICE(t *testing.T) {
	cmd := &IPInfoRegisterCmd{SignalingTimeout: 5 * time.Second}
	config, err := cmd.rtcConfiguration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Configuration.ICEServers) != 0 || config.SignalingTimeout != 5*time.Second {
		t.Fatalf("provider config = %+v", config)
	}
}
