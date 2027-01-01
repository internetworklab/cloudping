package handler

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/internetworklab/cloudping/pkg/pinger"
)

func TestPingHandlerTCPDomainRespondRangeUsesHost(t *testing.T) {
	tcp := pinger.L4ProtoTCP
	handler := &PingHandler{DomainRespondRange: []regexp.Regexp{*regexp.MustCompile(`^example\.com$`)}}
	request := &pinger.SimplePingRequest{L4PacketType: &tcp, Targets: []string{"example.com:443", "192.0.2.1:80", "[2001:db8::1]:443"}}
	if err := handler.checkDomainRespondRange(request); err != nil {
		t.Fatalf("valid TCP targets rejected: %v", err)
	}
	for _, destination := range []string{"example.com", "example.com:", "example.com:https", "example.com:0", "example.com:65536", ":443"} {
		request.Targets = []string{destination}
		if err := handler.checkDomainRespondRange(request); err == nil {
			t.Errorf("invalid TCP destination %q was accepted", destination)
		}
	}
	request.Targets = []string{"denied.example:443"}
	if err := handler.checkDomainRespondRange(request); err == nil || strings.Contains(err.Error(), ":443") {
		t.Fatalf("TCP domain denial did not use the stripped host: %v", err)
	}
}

func TestPingHandlerDomainRespondRangeLeavesOtherProtocolsUnchanged(t *testing.T) {
	udp := pinger.L4ProtoUDP
	request := &pinger.SimplePingRequest{L4PacketType: &udp, Targets: []string{"example.com:443"}}
	handler := &PingHandler{DomainRespondRange: []regexp.Regexp{*regexp.MustCompile(`:443$`)}}
	if err := handler.checkDomainRespondRange(request); err != nil {
		t.Fatalf("non-TCP destination was unexpectedly split: %v", err)
	}
	handler.DomainRespondRange = []regexp.Regexp{*regexp.MustCompile(`^example\.com$`)}
	if err := handler.checkDomainRespondRange(request); err == nil {
		t.Fatal("non-TCP destination no longer matches the legacy full-string policy")
	}
}

func TestPingHandlerProbeRejectsTCPDomainBeforeProbe(t *testing.T) {
	tcp := pinger.L4ProtoTCP
	handler := &PingHandler{DomainRespondRange: []regexp.Regexp{*regexp.MustCompile(`^allowed\.example$`)}, CounterStore: dnsTestCounterStore}
	events := handler.Probe(context.Background(), &pinger.SimplePingRequest{
		L4PacketType: &tcp, Targets: []string{"denied.example:443"},
	})
	var received []pinger.PingEvent
	for event := range events {
		received = append(received, event)
	}
	if len(received) != 1 || received[0].Err == nil || !strings.Contains(*received[0].Err, "denied.example") || strings.Contains(*received[0].Err, ":443") {
		t.Fatalf("TCP domain rejection events = %+v", received)
	}
}
