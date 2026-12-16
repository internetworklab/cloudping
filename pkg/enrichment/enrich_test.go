package enrichment

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/ipinfo"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/raw"
	"github.com/internetworklab/cloudping/pkg/tcping"
)

type adapterFunc struct {
	name   string
	calls  atomic.Int64
	lookup func(context.Context, string) (*ipinfo.BasicIPInfo, error)
}

func (adapter *adapterFunc) GetName() string {
	if adapter.name == "" {
		return "auto"
	}
	return adapter.name
}

func (adapter *adapterFunc) GetIPInfo(ctx context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
	adapter.calls.Add(1)
	return adapter.lookup(ctx, ip)
}

func testEntry(peers ...string) raw.ICMPTrackerEntry {
	entry := raw.ICMPTrackerEntry{Seq: 1, TTL: 64, RTTNanoSecs: []int64{1234567}}
	for _, peer := range peers {
		agentASN := "AS-agent"
		entry.Raw = append(entry.Raw, raw.ICMPReceiveReply{
			Peer: peer, TTL: 54, Size: 64, LastHop: true, PeerRDNS: []string{"agent-supplied.invalid"}, PeerASN: &agentASN,
		})
	}
	return entry
}

func TestEnricherUsesHubProviderAndDoesNotMutateAgentEvent(t *testing.T) {
	city, region, country, countryCode := "Vienna", "Vienna", "Austria", "AT"
	adapter := &adapterFunc{lookup: func(_ context.Context, ip string) (*ipinfo.BasicIPInfo, error) {
		if ip != "192.0.2.1" {
			t.Fatalf("queried IP = %q", ip)
		}
		return &ipinfo.BasicIPInfo{
			ASN: "AS64500", ISP: "Example Net", Location: "Vienna, Austria", City: &city, Region: &region,
			Country: &country, ISO3166Alpha2: &countryCode, Exact: &ipinfo.ExactLocation{Latitude: 48.2082, Longitude: 16.3738},
			RDNS: []string{"host.example"},
		}, nil
	}}
	entry := testEntry("192.0.2.1")
	event := (&Enricher{Provider: adapter, Timeout: time.Second, Logf: func(string, ...any) { t.Fatal("unexpected log") }}).Enrich(context.Background(), pinger.PingEvent{Data: entry})
	enriched := event.Data.(*raw.ICMPTrackerEntry)
	reply := enriched.Raw[0]
	if reply.PeerIPInfo == nil || reply.PeerIPInfo.Location != "Vienna, Austria" || reply.PeerIPInfo.Exact.Latitude != 48.2082 {
		t.Fatalf("missing Hub IPInfo: %+v", reply.PeerIPInfo)
	}
	if len(reply.PeerRDNS) != 1 || reply.PeerRDNS[0] != "host.example" || reply.PeerASN == nil || *reply.PeerASN != "AS64500" {
		t.Fatalf("missing Hub compatibility fields: %+v", reply)
	}
	if enriched.RTTNanoSecs[0] != 1234567 || !reply.LastHop || reply.Size != 64 {
		t.Fatal("network observation changed during enrichment")
	}
	if entry.Raw[0].PeerRDNS[0] != "agent-supplied.invalid" || *entry.Raw[0].PeerASN != "AS-agent" {
		t.Fatal("input event was mutated")
	}
}

func TestEnricherMissingAndUnavailableAreSilent(t *testing.T) {
	logs := 0
	for _, test := range []struct {
		name string
		err  error
		info *ipinfo.BasicIPInfo
	}{
		{name: "not-found"},
		{name: "unavailable", err: ipinfo.ErrUnavailable},
		{name: "partial", info: &ipinfo.BasicIPInfo{ISP: "partial"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter := &adapterFunc{lookup: func(context.Context, string) (*ipinfo.BasicIPInfo, error) { return test.info, test.err }}
			event := (&Enricher{Provider: adapter, Logf: func(string, ...any) { logs++ }}).Enrich(context.Background(), pinger.PingEvent{Data: testEntry("192.0.2.1")})
			reply := event.Data.(*raw.ICMPTrackerEntry).Raw[0]
			if len(reply.PeerRDNS) != 0 || reply.PeerASN != nil {
				t.Fatal("agent-supplied enrichment was not cleared")
			}
		})
	}
	if logs != 0 {
		t.Fatalf("ordinary missing outcomes produced %d logs", logs)
	}
}

func TestEnricherLogsProviderErrorOncePerEvent(t *testing.T) {
	logs := 0
	adapter := &adapterFunc{lookup: func(context.Context, string) (*ipinfo.BasicIPInfo, error) {
		return nil, ipinfo.ProviderError{}
	}}
	entry := testEntry("192.0.2.1", "192.0.2.2")
	event := (&Enricher{Provider: adapter, Logf: func(string, ...any) { logs++ }}).Enrich(context.Background(), pinger.PingEvent{Data: entry})
	if logs != 1 {
		t.Fatalf("provider error logs = %d", logs)
	}
	if adapter.calls.Load() != 2 {
		t.Fatalf("independent replies were not attempted: %d", adapter.calls.Load())
	}
	enriched := event.Data.(*raw.ICMPTrackerEntry)
	if enriched.RTTNanoSecs[0] != entry.RTTNanoSecs[0] || len(enriched.Raw) != 2 {
		t.Fatal("provider error discarded probe observations")
	}
}

func TestEnricherDeadlineReturnsUnenrichedObservation(t *testing.T) {
	adapter := &adapterFunc{lookup: func(ctx context.Context, _ string) (*ipinfo.BasicIPInfo, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	started := time.Now()
	event := (&Enricher{Provider: adapter, Timeout: 20 * time.Millisecond, Logf: func(string, ...any) { t.Fatal("timeout logged") }}).Enrich(context.Background(), pinger.PingEvent{Data: testEntry("192.0.2.1")})
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("enrichment exceeded its budget: %s", elapsed)
	}
	reply := event.Data.(*raw.ICMPTrackerEntry).Raw[0]
	if reply.PeerIPInfo != nil || len(reply.PeerRDNS) != 0 || reply.PeerASN != nil {
		t.Fatal("timeout produced partial or agent-supplied enrichment")
	}
	if reply.Peer != "192.0.2.1" || reply.TTL != 54 {
		t.Fatal("timeout discarded the raw reply")
	}
}

func TestEnricherHandlesLegacyTCPEvents(t *testing.T) {
	adapter := &adapterFunc{lookup: func(context.Context, string) (*ipinfo.BasicIPInfo, error) {
		return &ipinfo.BasicIPInfo{ISP: "tcp-provider", RDNS: []string{"tcp.example"}}, nil
	}}
	event := pinger.PingEvent{Data: tcping.TrackerEvent{
		Type:    tcping.TrackerEVReceived,
		Details: &tcping.TCPSYNSentReceipt{ReceivedPkt: &tcping.PacketInfo{SrcIP: net.ParseIP("192.0.2.8")}},
	}}
	enriched := (&Enricher{Provider: adapter}).Enrich(context.Background(), event)
	packet := enriched.Data.(*tcping.TrackerEvent).Details.ReceivedPkt
	if packet.PeerIPInfo == nil || packet.PeerIPInfo.ISP != "tcp-provider" || len(packet.PeerRDNS) != 1 {
		t.Fatalf("TCP event was not enriched: %+v", packet)
	}
}

func TestEnricherPropagatesParentCancellation(t *testing.T) {
	adapter := &adapterFunc{lookup: func(ctx context.Context, _ string) (*ipinfo.BasicIPInfo, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	event := (&Enricher{Provider: adapter, Logf: func(string, ...any) { t.Fatal("cancellation logged") }}).Enrich(ctx, pinger.PingEvent{Data: testEntry("192.0.2.1")})
	if event.Data == nil || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("parent cancellation was not respected")
	}
}
