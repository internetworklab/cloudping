package backhaul

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/internetworklab/cloudping/pkg/dnsprobe"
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

func TestProbeRequestDNSRoundTripPreservesLookupParameters(t *testing.T) {
	timeout := int64(2750)
	transport := dnsprobe.TransportTLS
	l7 := pinger.L7ProtoDNS
	original := pinger.SimplePingRequest{
		From:         []string{"agent-a"},
		L7PacketType: &l7,
		DNSTargets: []dnsprobe.LookupParameter{{
			CorrelationID: "source-0/target-1/resolver-2",
			AddrPort:      "tls://127.0.0.1:8853",
			Target:        "example.test",
			TimeoutMs:     &timeout,
			Transport:     &transport,
			QueryType:     dnsprobe.DNSQueryTypeTXT,
			DoTServerName: "resolver.test",
		}},
	}

	encoded, err := json.Marshal(NewProbeRequest(original))
	if err != nil {
		t.Fatalf("marshal DNS probe request: %v", err)
	}
	var wire ProbeRequest
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("unmarshal DNS probe request: %v", err)
	}
	decoded, err := wire.SimplePingRequest()
	if err != nil {
		t.Fatalf("decode DNS probe request: %v", err)
	}
	if decoded.L7PacketType == nil || *decoded.L7PacketType != pinger.L7ProtoDNS {
		t.Fatalf("L7 packet type was not preserved: %+v", decoded.L7PacketType)
	}
	if !reflect.DeepEqual(decoded.DNSTargets, original.DNSTargets) {
		t.Fatalf("DNS lookup parameters changed during wire round trip:\n got: %+v\nwant: %+v", decoded.DNSTargets, original.DNSTargets)
	}
}
