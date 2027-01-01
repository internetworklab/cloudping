package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/dnsprobe"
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

func TestLocalProbeRunnerPropagatesDNSLookupErrors(t *testing.T) {
	runner := NewLocalProbeRunner(LocalProbeConfig{})
	l7 := pinger.L7ProtoDNS
	events := runner.Probe(context.Background(), &pinger.SimplePingRequest{
		L7PacketType: &l7,
		DNSTargets: []dnsprobe.LookupParameter{{
			AddrPort:  "127.0.0.1:53",
			Target:    "example.test",
			QueryType: dnsprobe.DNSQueryType("invalid"),
		}},
	})

	select {
	case event, ok := <-events:
		if !ok {
			t.Fatal("local agent DNS probe closed without an error event")
		}
		if event.Error == nil || event.Err == nil || !strings.Contains(*event.Err, "query type") {
			t.Fatalf("local agent DNS error event = %+v", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for local agent DNS error")
	}
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("local agent DNS probe emitted more than one terminal error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("local agent DNS probe did not close after the error")
	}
}
