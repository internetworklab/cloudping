package backhaul

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/hubrtc"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

type cancelRunner struct {
	started  chan string
	canceled chan string
}

func (runner *cancelRunner) Probe(ctx context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
	output := make(chan pinger.PingEvent, 1)
	target := request.Targets[0]
	runner.started <- target
	go func() {
		defer close(output)
		if target != "block" {
			output <- pinger.PingEvent{Data: map[string]any{"target": target}}
			return
		}
		<-ctx.Done()
		runner.canceled <- target
	}()
	return output
}

func testRTCConfig() Config {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return Config{SettingEngine: settings, SignalingTimeout: 5 * time.Second}
}

func trickleTestCandidates(t *testing.T, ctx context.Context, agent *Agent, peer *Peer) {
	t.Helper()
	go func() {
		if err := datachannel.ForwardCandidates(ctx, agent, peer.AddCandidate); err != nil && ctx.Err() == nil {
			t.Errorf("forward agent candidates: %v", err)
		}
	}()
	go func() {
		if err := datachannel.ForwardCandidates(ctx, peer, agent.AddCandidate); err != nil && ctx.Err() == nil {
			t.Errorf("forward hub candidates: %v", err)
		}
	}()
}

func TestPeerCancelReusesChannelAndCloseFailsOutstandingCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	runner := &cancelRunner{started: make(chan string, 3), canceled: make(chan string, 2)}
	config := testRTCConfig()
	agent, offer, err := NewAgent(ctx, config, "agent-a", runner)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	peer, answer, err := NewHub(config).Answer(ctx, *offer)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := agent.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	trickleTestCandidates(t, ctx, agent, peer)
	if err := peer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	request := pinger.SimplePingRequest{From: []string{"agent-a"}, Targets: []string{"block"}, TTL: &pinger.RangeTTL{TTLs: []int{64}}}
	callCtx, cancelCall := context.WithCancel(ctx)
	events := peer.Ping(callCtx, request)
	if target := <-runner.started; target != "block" {
		t.Fatalf("started target = %q", target)
	}
	cancelCall()
	select {
	case <-events:
	case <-ctx.Done():
		t.Fatal("canceled hub call did not close")
	}
	select {
	case <-runner.canceled:
	case <-ctx.Done():
		t.Fatal("agent did not receive probe.cancel.v1")
	}

	request.Targets = []string{"next"}
	events = peer.Ping(ctx, request)
	if target := <-runner.started; target != "next" {
		t.Fatalf("reused channel target = %q", target)
	}
	event, ok := <-events
	data, dataOK := event.Data.(map[string]any)
	if !ok || event.Error != nil || !dataOK || data["target"] != "next" {
		t.Fatalf("unexpected event after channel reuse: %+v", event)
	}
	if _, open := <-events; open {
		t.Fatal("successful call did not end")
	}

	request.Targets = []string{"block"}
	events = peer.Ping(ctx, request)
	<-runner.started
	peer.Close()
	event, ok = <-events
	if !ok || event.Error == nil {
		t.Fatal("closing backhaul did not fail the outstanding call")
	}
}

func TestSDPRolesUseClientOfferAndHubPassiveWithEmptyClientICE(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	config := testRTCConfig()
	if len(config.Configuration.ICEServers) != 0 {
		t.Fatal("test client unexpectedly has ICE servers")
	}
	runner := &cancelRunner{started: make(chan string, 1), canceled: make(chan string, 1)}
	agent, offer, err := NewAgent(ctx, config, "agent-a", runner)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	if !strings.Contains(offer.Description.SDP, "a=setup:actpass") {
		t.Fatal("agent SDP offer is not a=setup:actpass")
	}
	peer, answer, err := NewHub(config).Answer(ctx, *offer)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if !strings.Contains(answer.Description.SDP, "a=setup:passive") {
		t.Fatal("hub SDP answer is not a=setup:passive")
	}
	if strings.Contains(answer.Description.SDP, "a=setup:active") {
		t.Fatal("hub SDP answer selected the DTLS client role")
	}
	if err := agent.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	trickleTestCandidates(t, ctx, agent, peer)
	if err := peer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if err := agent.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPeerUsesHubUDPMuxWithEmptyClientICE(t *testing.T) {
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := listener.LocalAddr().(*net.UDPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	hubSettings, mux, err := hubrtc.NewUDPMux(fmt.Sprintf("127.0.0.1:%d", port), []string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	hubConfig := testRTCConfig()
	hubConfig.SettingEngine = hubSettings
	clientConfig := testRTCConfig()
	if len(clientConfig.Configuration.ICEServers) != 0 {
		t.Fatal("test client unexpectedly has ICE servers")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	runner := &cancelRunner{started: make(chan string, 1), canceled: make(chan string, 1)}
	agent, offer, err := NewAgent(ctx, clientConfig, "agent-a", runner)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	peer, answer, err := NewHub(hubConfig).Answer(ctx, *offer)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := agent.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	trickleTestCandidates(t, ctx, agent, peer)
	if err := peer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if err := agent.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
}
