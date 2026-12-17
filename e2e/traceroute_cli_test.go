package e2e

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/backhaul"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/enrichment"
	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/ipinfobackhaul"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/safemap"
	"github.com/internetworklab/cloudping/pkg/taskclient"
)

func TestTracerouteCLIECMPTimeoutAndDynamicIPInfo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	config := backhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}
	ipConfig := ipinfobackhaul.Config{SettingEngine: filteredWebRTCSettingEngine(nil), SignalingTimeout: 5 * time.Second}

	var providerCalls atomic.Int32
	provider, providerOffer, err := ipinfobackhaul.NewProvider(ctx, ipConfig, ipinfobackhaul.LookupHandlerFunc(func(_ context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
		providerCalls.Add(1)
		suffix := strings.TrimPrefix(ip, "192.0.2.")
		city, country, countryCode := "Vienna", "Austria", "AT"
		return &ipinfo.BasicIPInfo{
			ASN: "AS645" + suffix, ISP: "Example Net " + suffix, RDNS: []string{"edge-" + suffix + ".example"},
			Location: "Vienna, Austria", City: &city, Country: &country, ISO3166Alpha2: &countryCode,
		}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	ipHub := ipinfobackhaul.NewHub(ipConfig)
	ipPeer, providerAnswer, err := ipHub.Answer(ctx, *providerOffer)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.AcceptAnswer(*providerAnswer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, provider, ipPeer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, ipPeer, provider.AddCandidate) }()
	if err := provider.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ipPeer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	ipRegistry := ipinfobackhaul.NewRegistry()
	defer ipRegistry.Shutdown()
	if err := ipRegistry.Register("provider-e2e", "provider-e2e", "auto"); err != nil {
		t.Fatal(err)
	}
	if err := ipRegistry.Attach("provider-e2e", ipPeer); err != nil {
		t.Fatal(err)
	}
	providerAdapter, err := ipRegistry.GetAdapter("auto")
	if err != nil {
		t.Fatal(err)
	}

	agentHub := backhaul.NewHub(config)
	agentHub.SetEventEnricher((&enrichment.Enricher{Provider: providerAdapter, Timeout: time.Second}).Enrich)
	registry := nodereg.NewConnRegistry(safemap.NewSafeMap())
	var routeRequests atomic.Int32
	reply := func(peer string, lastHop bool) raw.ICMPReceiveReply {
		return raw.ICMPReceiveReply{Peer: peer, PeerRDNS: []string{"agent-supplied.invalid"}, TTL: 54, Size: 64, LastHop: lastHop, ReceivedAt: time.Now().UTC()}
	}
	entry := func(seq, ttl int, rtts []int64, replies ...raw.ICMPReceiveReply) pinger.PingEvent {
		return pinger.PingEvent{Data: raw.ICMPTrackerEntry{Seq: seq, TTL: ttl, SentAt: time.Now().UTC(), RTTNanoSecs: rtts, Raw: replies}}
	}
	runner := backhaulRunnerFunc(func(_ context.Context, request *pinger.SimplePingRequest) <-chan pinger.PingEvent {
		round := routeRequests.Add(1)
		if request.TTL.String() != "auto(1)" || request.TotalPkts == nil || *request.TotalPkts != 4 || request.From[0] != "agent-e2e" {
			t.Errorf("route agent request = %+v", request)
		}
		output := make(chan pinger.PingEvent, 5)
		if round == 1 {
			output <- entry(1, 1, []int64{1000000}, reply("192.0.2.10", false))
			output <- entry(1, 1, []int64{1000000, 2000000}, reply("192.0.2.10", false), reply("192.0.2.11", false))
			output <- entry(2, 2, nil)
			output <- entry(3, 3, nil)
			output <- entry(4, 4, []int64{4000000}, reply("192.0.2.20", true))
		} else {
			output <- entry(1, 1, []int64{3000000}, reply("192.0.2.12", false))
			output <- entry(2, 2, nil)
			output <- entry(3, 3, []int64{2000000}, reply("192.0.2.23", false))
			output <- entry(4, 4, []int64{4000000}, reply("192.0.2.20", true))
		}
		close(output)
		return output
	})
	agent, agentOffer, err := backhaul.NewAgent(ctx, config, "agent-e2e", runner)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	agentPeer, agentAnswer, err := agentHub.Answer(ctx, *agentOffer)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.AcceptAnswer(*agentAnswer); err != nil {
		t.Fatal(err)
	}
	go func() { _ = datachannel.ForwardCandidates(ctx, agent, agentPeer.AddCandidate) }()
	go func() { _ = datachannel.ForwardCandidates(ctx, agentPeer, agent.AddCandidate) }()
	if err := agentPeer.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	registry.OpenConnection("agent-e2e")
	if err := registry.Register("agent-e2e", nodereg.RegisterPayload{NodeName: "agent-e2e"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.SetAttributes("agent-e2e", &nodereg.AttributesAnnouncementPayload{Attributes: nodereg.ConnectionAttributes{
		nodereg.AttributeKeyNodeName: "agent-e2e", nodereg.AttributeKeyPingCapability: "true",
		nodereg.AttributeKeyBackhaulProtocol: backhaul.ProtocolVersion, nodereg.AttributeKeyLivenessCheck: "true",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachBackhaul("agent-e2e", agentPeer); err != nil {
		t.Fatal(err)
	}
	defer registry.CloseConnection("agent-e2e")

	environment := newTestEnvironmentWithOptions(t, testEnvironmentOptions{agentRegistry: registry})
	client := newTaskCLIClient(t, environment, nil)
	trace := &pkgcli.TaskTraceCmd{Count: 2, FirstTTL: 1, MaxHops: 4, Target: "192.0.2.20"}
	trace.Probe.Source = []string{"agent-e2e"}
	trace.Probe.Transport = taskclient.TransportNDJSON
	trace.Probe.Interval = time.Millisecond
	trace.Probe.Timeout = 100 * time.Millisecond
	var output bytes.Buffer
	if err := trace.RunWithClient(ctx, client, &output); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	t.Logf("traceroute output:\n%s", text)
	for _, expected := range []string{"edge-10.example", "edge-11.example", "edge-12.example", "edge-23.example", "AS64512", "Vienna,AT", "0/2/100%", "1/2/50%"} {
		if !strings.Contains(text, expected) {
			t.Errorf("traceroute E2E output missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "agent-supplied.invalid") {
		t.Fatalf("agent-supplied enrichment escaped into the CLI:\n%s", text)
	}
	if strings.Count(text, "[TIMEOUT]") != 1 || strings.Contains(text, "[TIMEOUT] x") {
		t.Fatalf("latest timeout must be one unnumbered indicator:\n%s", text)
	}
	latest, middle, oldest := strings.Index(text, "edge-12.example"), strings.Index(text, "edge-11.example"), strings.Index(text, "edge-10.example")
	if latest < 0 || middle < 0 || oldest < 0 || latest > middle || middle > oldest {
		t.Fatalf("ECMP peers are not in reverse recency order:\n%s", text)
	}
	// Enrichment sees each cumulative agent snapshot before agentexec slices new replies.
	// The second first-round snapshot therefore queries .10 again along with .11.
	if routeRequests.Load() != 2 || providerCalls.Load() != 7 {
		t.Fatalf("route requests = %d, provider calls = %d; want 2 and 7", routeRequests.Load(), providerCalls.Load())
	}
	assertPersistedCLIResults(t, environment, 1)
}
