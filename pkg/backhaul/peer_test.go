package backhaul

import (
	"context"
	"net"
	"testing"
	"time"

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
	return Config{WebRTCAPI: webrtc.NewAPI(webrtc.WithSettingEngine(settings)), SignalingTimeout: 5 * time.Second}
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
