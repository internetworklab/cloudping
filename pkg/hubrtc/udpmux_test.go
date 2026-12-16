package hubrtc

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

func TestNormalizePublicIPs(t *testing.T) {
	got, err := normalizePublicIPs([]string{"192.0.2.10", " 2001:0db8::10 ", "192.0.2.10", "::ffff:192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.10", "2001:db8::10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("public IPs = %v, want %v", got, want)
	}
	for _, input := range [][]string{nil, {""}, {"not-an-ip"}, {"0.0.0.0"}, {"::"}, {"224.0.0.1"}, {"fe80::1%eth0"}} {
		if _, err := normalizePublicIPs(input); err == nil {
			t.Fatalf("normalizePublicIPs(%v) succeeded", input)
		}
	}
}

func TestUDPMuxPublishesDualStackHostCandidatesAndAnswersDTLSPassive(t *testing.T) {
	port := unusedUDPPort(t)
	settings, mux, err := NewUDPMux(fmt.Sprintf(":%d", port), []string{"192.0.2.10", "2001:db8::10"})
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	if got := mux.LocalAddr().(*net.UDPAddr).Port; got != port {
		t.Fatalf("UDPMux port = %d, want %d", got, port)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	api := webrtc.NewAPI(webrtc.WithSettingEngine(settings))
	hub, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	clientSettings := webrtc.SettingEngine{}
	clientSettings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	clientSettings.SetIncludeLoopbackCandidate(true)
	clientSettings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	client, err := webrtc.NewAPI(webrtc.WithSettingEngine(clientSettings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.CreateDataChannel("test", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	if err := hub.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := hub.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(hub)
	if err := hub.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	local := hub.LocalDescription()
	if local == nil {
		t.Fatal("hub has no local answer")
	}
	for _, publicIP := range []string{"192.0.2.10", "2001:db8::10"} {
		if !strings.Contains(local.SDP, " "+publicIP+" ") {
			t.Fatalf("answer does not advertise %s", publicIP)
		}
	}
	if !strings.Contains(local.SDP, "a=setup:passive") {
		t.Fatal("hub answer is not DTLS passive")
	}
	if strings.Contains(local.SDP, "a=setup:active") {
		t.Fatal("hub answer selected the DTLS client role")
	}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := mux.GetConn("closed", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}); err == nil {
		t.Fatal("closed UDPMux accepted a new connection")
	}
}

func TestUDPMuxRejectsUnfixedOrOccupiedPort(t *testing.T) {
	if _, _, err := NewUDPMux("127.0.0.1:0", []string{"192.0.2.10"}); err == nil {
		t.Fatal("ephemeral port was accepted")
	}
	port := unusedUDPPort(t)
	address := fmt.Sprintf("127.0.0.1:%d", port)
	_, mux, err := NewUDPMux(address, []string{"192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	if _, _, err := NewUDPMux(address, []string{"192.0.2.10"}); err == nil {
		t.Fatal("occupied port was accepted")
	}
}

func unusedUDPPort(t *testing.T) int {
	t.Helper()
	connection, err := net.ListenUDP("udp", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	port := connection.LocalAddr().(*net.UDPAddr).Port
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}
