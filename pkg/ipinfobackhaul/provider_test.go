package ipinfobackhaul

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

func testRTCConfig() Config {
	settings := webrtc.SettingEngine{}
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	return Config{SettingEngine: settings, SignalingTimeout: 5 * time.Second}
}

type testLookup struct {
	name       string
	calls      atomic.Int64
	canceled   chan struct{}
	cancelOnce sync.Once
}

func (lookup *testLookup) Lookup(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	lookup.calls.Add(1)
	switch ip {
	case "192.0.2.248":
		<-ctx.Done()
		lookup.cancelOnce.Do(func() { close(lookup.canceled) })
		return nil, ctx.Err()
	case "192.0.2.249":
		return nil, nil
	case "192.0.2.250":
		return nil, fmt.Errorf("upstream failed")
	default:
		return &ipinfo.BasicIPInfo{ASN: "AS64500", ISP: lookup.name, RDNS: []string{"ptr.example"}}, nil
	}
}

func connectTestProvider(ctx context.Context, hub *Hub, config Config, handler LookupHandler) (*Provider, *Peer, *Signal, *Signal, error) {
	provider, offer, err := NewProvider(ctx, config, handler)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	peer, answer, err := hub.Answer(ctx, *offer)
	if err != nil {
		provider.Close()
		return nil, nil, nil, nil, err
	}
	if err := provider.AcceptAnswer(*answer); err != nil {
		provider.Close()
		peer.Close()
		return nil, nil, nil, nil, err
	}
	go func() {
		_ = datachannel.ForwardCandidates(ctx, provider, peer.AddCandidate)
	}()
	go func() {
		_ = datachannel.ForwardCandidates(ctx, peer, provider.AddCandidate)
	}()
	if err := provider.WaitReady(ctx); err != nil {
		provider.Close()
		peer.Close()
		return nil, nil, nil, nil, err
	}
	if err := peer.WaitReady(ctx); err != nil {
		provider.Close()
		peer.Close()
		return nil, nil, nil, nil, err
	}
	return provider, peer, offer, answer, nil
}

func TestProviderRPCRolesErrorsAndIndependentCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	config := testRTCConfig()
	if len(config.Configuration.ICEServers) != 0 {
		t.Fatal("test provider unexpectedly has client ICE servers")
	}
	handler := &testLookup{name: "provider-a", canceled: make(chan struct{})}
	provider, peer, offer, answer, err := connectTestProvider(ctx, NewHub(config), config, handler)
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	defer peer.Close()
	if !strings.Contains(offer.Description.SDP, "a=setup:actpass") {
		t.Fatal("provider offer is not a=setup:actpass")
	}
	if !strings.Contains(answer.Description.SDP, "a=setup:passive") || strings.Contains(answer.Description.SDP, "a=setup:active") {
		t.Fatal("hub answer did not select the DTLS server role")
	}
	result, err := peer.Query(ctx, "192.0.2.1")
	if err != nil || result == nil || result.ISP != "provider-a" || len(result.RDNS) != 1 {
		t.Fatalf("unexpected RPC result: %+v, %v", result, err)
	}
	result, err = peer.Query(ctx, "192.0.2.249")
	if err != nil || result != nil {
		t.Fatalf("not-found must be a normal empty result: %+v, %v", result, err)
	}
	if _, err = peer.Query(ctx, "192.0.2.250"); !ipinfo.IsProviderError(err) {
		t.Fatalf("provider error was not preserved: %v", err)
	}
	queryCtx, cancelQuery := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelQuery()
	if _, err = peer.Query(queryCtx, "192.0.2.248"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked query error = %v", err)
	}
	select {
	case <-handler.canceled:
	case <-ctx.Done():
		t.Fatal("provider did not receive RPC cancellation")
	}
	if !peer.Connected() {
		t.Fatal("single query timeout closed the data channel")
	}
	if _, err = peer.Query(ctx, "192.0.2.2"); err != nil {
		t.Fatalf("independent query after timeout failed: %v", err)
	}
	peer.Close()
	if _, err = peer.Query(ctx, "192.0.2.3"); !errors.Is(err, ipinfo.ErrUnavailable) {
		t.Fatalf("closed peer error = %v", err)
	}
}

func TestRegistryBalancesConnectedProvidersWithoutRetryOrDeregistration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	config := testRTCConfig()
	hub := NewHub(config)
	registry := NewRegistry()
	defer registry.Shutdown()
	handlers := []*testLookup{{name: "provider-a"}, {name: "provider-b"}}
	peers := make([]*Peer, 0, len(handlers))
	for index, handler := range handlers {
		provider, peer, _, _, err := connectTestProvider(ctx, hub, config, handler)
		if err != nil {
			t.Fatal(err)
		}
		defer provider.Close()
		defer peer.Close()
		key := fmt.Sprintf("connection-%d", index)
		if err := registry.Register(key, fmt.Sprintf("instance-%d", index), "auto"); err != nil {
			t.Fatal(err)
		}
		if err := registry.Attach(key, peer); err != nil {
			t.Fatal(err)
		}
		peers = append(peers, peer)
	}
	adapter, err := registry.GetAdapter("auto")
	if err != nil {
		t.Fatal(err)
	}
	const queries = 128
	for index := 0; index < queries; index++ {
		ip := fmt.Sprintf("192.0.2.%d", index+1)
		if _, err := adapter.GetIPInfo(ctx, ip); err != nil {
			t.Fatalf("balanced query %d failed: %v", index, err)
		}
	}
	countA, countB := handlers[0].calls.Load(), handlers[1].calls.Load()
	if countA+countB != queries {
		t.Fatalf("queries were retried or dropped: a=%d b=%d", countA, countB)
	}
	if countA < 16 || countB < 16 {
		t.Fatalf("providers were not reasonably distributed: a=%d b=%d", countA, countB)
	}
	callsBeforeError := handlers[0].calls.Load() + handlers[1].calls.Load()
	if _, err := adapter.GetIPInfo(ctx, "192.0.2.250"); !ipinfo.IsProviderError(err) {
		t.Fatalf("balanced provider error = %v", err)
	}
	if registry.Count() != 2 || handlers[0].calls.Load()+handlers[1].calls.Load() != callsBeforeError+1 {
		t.Fatal("provider error caused a retry or deregistration")
	}
	first, err := adapter.GetIPInfo(ctx, "198.51.100.7")
	if err != nil {
		t.Fatal(err)
	}
	second, err := adapter.GetIPInfo(ctx, "198.51.100.7")
	if err != nil || first.ISP != second.ISP {
		t.Fatalf("same IP did not have stable routing: %+v / %+v, %v", first, second, err)
	}
	peers[0].Close()
	if registry.Count() != 2 {
		t.Fatal("data channel failure deregistered the provider")
	}
	for index := 0; index < 16; index++ {
		result, err := adapter.GetIPInfo(ctx, fmt.Sprintf("198.51.100.%d", index+1))
		if err != nil || result.ISP != "provider-b" {
			t.Fatalf("remaining connected provider was not selected: %+v, %v", result, err)
		}
	}
	peers[1].Close()
	if _, err := adapter.GetIPInfo(ctx, "203.0.113.1"); !errors.Is(err, ipinfo.ErrUnavailable) {
		t.Fatalf("no connected provider error = %v", err)
	}
	if registry.Count() != 2 {
		t.Fatal("unavailable lookups changed registration state")
	}
	registry.CloseConnection("connection-0")
	if registry.Count() != 1 {
		t.Fatal("closing the actual control connection did not remove its instance")
	}
}

func TestRegistrySerializesConcurrentSnapshots(t *testing.T) {
	registry := NewRegistry()
	var wait sync.WaitGroup
	for index := 0; index < 32; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			key := fmt.Sprintf("key-%d", index)
			if err := registry.Register(key, fmt.Sprintf("instance-%d", index), "auto"); err != nil {
				t.Errorf("register: %v", err)
			}
			_, _ = registry.GetAdapter("auto")
			_ = registry.GetRegisteredAdapterNames()
		}(index)
	}
	wait.Wait()
	if registry.Count() != 32 {
		t.Fatalf("registered instances = %d", registry.Count())
	}
}
