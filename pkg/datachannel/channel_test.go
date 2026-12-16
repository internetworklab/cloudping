package datachannel

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

func loopbackTestConfig() Config {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return Config{SettingEngine: settings, SignalingTimeout: 5 * time.Second}
}

func newTestOffer(t *testing.T, ctx context.Context, config Config) (*Channel, *Signal) {
	t.Helper()
	offerer, offer, err := NewOffer(ctx, config, "test.v1", "cloudping.test.v1", func(webrtc.DataChannelMessage) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(offerer.Close)
	return offerer, offer
}

func newTestAnswer(t *testing.T, ctx context.Context, config Config, offer *Signal) (*Channel, *Signal) {
	t.Helper()
	answerer, answer, err := NewAnswer(ctx, config, *offer, "cloudping.test.v1", func(webrtc.DataChannelMessage) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(answerer.Close)
	return answerer, answer
}

func forwardTestCandidates(ctx context.Context, source CandidateSource, add func(CandidateSignal) error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- ForwardCandidates(ctx, source, add) }()
	return done
}

func waitTestReady(t *testing.T, ctx context.Context, channels ...*Channel) {
	t.Helper()
	for _, channel := range channels {
		if err := channel.WaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTrickleOpensBeforeSlowSTUNGatheringCompletes(t *testing.T) {
	blackhole, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer blackhole.Close()
	config := loopbackTestConfig()
	config.Configuration.ICEServers = []webrtc.ICEServer{{URLs: []string{fmt.Sprintf("stun:%s", blackhole.LocalAddr())}}}
	config.SettingEngine.SetSTUNGatherTimeout(4 * time.Second)
	var observerMu sync.Mutex
	gatheringComplete := false
	config.TimingObserver = func(event TimingEvent) {
		if event.Role == "offerer" && event.Stage == "ice_gathering_complete" {
			observerMu.Lock()
			gatheringComplete = true
			observerMu.Unlock()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	started := time.Now()
	offerer, offer := newTestOffer(t, ctx, config)
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("initial offer waited for gathering: %v", elapsed)
	}
	if strings.Contains(offer.Description.SDP, "a=candidate:") {
		t.Fatal("initial trickle offer already contains gathered candidates")
	}
	answerer, answer := newTestAnswer(t, ctx, loopbackTestConfig(), offer)
	if err := offerer.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	forwardTestCandidates(ctx, offerer, answerer.AddCandidate)
	forwardTestCandidates(ctx, answerer, offerer.AddCandidate)
	waitTestReady(t, ctx, offerer, answerer)
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("DataChannel waited for slow STUN gathering: %v", elapsed)
	}
	observerMu.Lock()
	complete := gatheringComplete
	observerMu.Unlock()
	if complete {
		t.Fatal("test did not keep STUN gathering pending until after DataChannel open")
	}
}

func TestRemoteCandidateIsBufferedUntilAnswerArrives(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	offerer, offer := newTestOffer(t, ctx, loopbackTestConfig())
	answerer, answer := newTestAnswer(t, ctx, loopbackTestConfig(), offer)
	early, err := answerer.NextCandidate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if early.EndOfCandidates {
		t.Fatal("test expected a concrete early candidate")
	}
	if err := offerer.AddCandidate(early); err != nil {
		t.Fatalf("buffer early candidate: %v", err)
	}
	if err := offerer.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	agentDone := forwardTestCandidates(ctx, offerer, answerer.AddCandidate)
	hubDone := forwardTestCandidates(ctx, answerer, offerer.AddCandidate)
	waitTestReady(t, ctx, offerer, answerer)
	for name, done := range map[string]<-chan error{"offerer": agentDone, "answerer": hubDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s candidate forwarding: %v", name, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not receive end-of-candidates: %v", name, ctx.Err())
		}
	}
	stale := early
	stale.SessionID = "stale-session"
	if err := offerer.AddCandidate(stale); err == nil {
		t.Fatal("stale candidate was accepted")
	}
	if err := offerer.AddCandidate(early); err == nil {
		t.Fatal("candidate after end-of-candidates was accepted")
	}
}

func TestTimingObserverExcludesCredentialsAndMarksOpen(t *testing.T) {
	events := make(chan TimingEvent, 64)
	config := loopbackTestConfig()
	config.TimingObserver = func(event TimingEvent) { events <- event }
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	offerer, offer := newTestOffer(t, ctx, config)
	answerer, answer := newTestAnswer(t, ctx, config, offer)
	if err := offerer.AcceptAnswer(*answer); err != nil {
		t.Fatal(err)
	}
	forwardTestCandidates(ctx, offerer, answerer.AddCandidate)
	forwardTestCandidates(ctx, answerer, offerer.AddCandidate)
	waitTestReady(t, ctx, offerer, answerer)
	stages := make(map[string]bool)
	for {
		select {
		case event := <-events:
			if event.SessionID == "" || event.At.IsZero() || event.Elapsed < 0 {
				t.Fatalf("invalid timing event: %+v", event)
			}
			stages[event.Stage] = true
		default:
			for _, required := range []string{"peer_connection_created", "local_description_set", "remote_description_set", "ice_state", "datachannel_open"} {
				if !stages[required] {
					t.Fatalf("missing %s timing event; got %v", required, stages)
				}
			}
			return
		}
	}
}
