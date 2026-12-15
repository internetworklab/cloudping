package agent

import (
	"context"
	"testing"

	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
)

type runnerFunc func(context.Context, *pinger.SimplePingRequest) <-chan pinger.PingEvent

func (function runnerFunc) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	return function(ctx, request)
}

func unusedRunner() runnerFunc {
	return func(context.Context, *pinger.SimplePingRequest) <-chan pinger.PingEvent {
		output := make(chan pinger.PingEvent)
		close(output)
		return output
	}
}

func TestNewSharedConstructorPreservesDeclaredCapabilities(t *testing.T) {
	registration := &nodereg.NodeRegistrationAgent{
		NodeName: "custom", ServerAddress: "wss://hub.example/ws", ProbeRunner: unusedRunner(),
		NodeAttributes: nodereg.ConnectionAttributes{nodereg.AttributeKeyPingCapability: "true"},
	}
	instance, err := New(registration)
	if err != nil {
		t.Fatal(err)
	}
	if instance != registration || instance.NodeAttributes[nodereg.AttributeKeyNodeName] != "custom" {
		t.Fatal("shared constructor did not initialize the supplied agent")
	}
	if _, present := instance.NodeAttributes[nodereg.AttributeKeyLivenessCheck]; present {
		t.Fatal("constructor restored an explicitly withdrawn liveness capability")
	}
	if _, present := instance.NodeAttributes[nodereg.AttributeKeySupportUDP]; present {
		t.Fatal("constructor invented a UDP capability")
	}
}

func TestNewDefaultAgentHasRealBackhaulCapabilities(t *testing.T) {
	instance, err := New(&nodereg.NodeRegistrationAgent{NodeName: "default", ServerAddress: "wss://hub.example/ws", ProbeRunner: unusedRunner()})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		nodereg.AttributeKeyPingCapability, nodereg.AttributeKeyLivenessCheck, nodereg.AttributeKeyBackhaulProtocol,
		nodereg.AttributeKeySupportUDP, nodereg.AttributeKeySupportTCP, nodereg.AttributeKeyDNSProbeCapability, nodereg.AttributeKeyHTTPProbeCapability,
	} {
		if instance.NodeAttributes[key] == "" {
			t.Errorf("default capability %s is missing", key)
		}
	}
}
