package backhaul

import (
	"testing"

	"github.com/internetworklab/cloudping/pkg/pinger"
)

func TestProbeRequestRoundTripUsesExplicitWireFields(t *testing.T) {
	count, payload, timeout := 3, 128, 2500
	preferV6 := true
	protocol := pinger.L4ProtoUDP
	resolver := "127.0.0.1:53"
	original := pinger.SimplePingRequest{
		From: []string{"agent-a"}, Targets: []string{"example.com"}, IntvMilliseconds: 100,
		PktTimeoutMilliseconds: timeout, PreferV6: &preferV6, TotalPkts: &count, Resolver: &resolver,
		TTL: &pinger.AutoTTL{Start: 4, Next: 4}, RandomPayloadSize: &payload,
		L4PacketType: &protocol, UDPDstPort: new(int),
	}
	wire := NewProbeRequest(original)
	decoded, err := wire.SimplePingRequest()
	if err != nil {
		t.Fatal(err)
	}
	if decoded.From[0] != "agent-a" || decoded.Targets[0] != "example.com" || *decoded.TotalPkts != count ||
		decoded.IntvMilliseconds != 100 || decoded.PktTimeoutMilliseconds != timeout || decoded.TTL.String() != "auto(4)" ||
		*decoded.RandomPayloadSize != payload || *decoded.L4PacketType != protocol || !*decoded.PreferV6 {
		t.Fatalf("request round trip changed fields: %+v", decoded)
	}
}

func TestProbeRequestRejectsWrongSourceAndInvalidTTL(t *testing.T) {
	valid := ProbeRequest{From: []string{"agent-a"}, TTL: "64", IntervalMS: 1, PacketTimeoutMS: 1}
	if _, err := valid.SimplePingRequest(); err != nil {
		t.Fatal(err)
	}
	valid.From = []string{"agent-a", "agent-b"}
	if _, err := valid.SimplePingRequest(); err == nil {
		t.Fatal("multiple sources accepted for one backhaul call")
	}
	valid.From = []string{"agent-a"}
	valid.TTL = "not-a-ttl"
	if _, err := valid.SimplePingRequest(); err == nil {
		t.Fatal("invalid TTL accepted")
	}
}
