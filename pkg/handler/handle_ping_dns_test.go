package handler

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/internetworklab/cloudping/pkg/dnsprobe"
	"github.com/internetworklab/cloudping/pkg/myprom"
	"github.com/internetworklab/cloudping/pkg/pinger"
)

const dnsTestAnswer = "192.0.2.55"

var dnsTestCounterStore = myprom.NewCounterStore()

func startLocalDNSServer(t *testing.T, network string, respond bool) (string, <-chan struct{}) {
	t.Helper()

	queries := make(chan struct{}, 4)
	handler := dns.HandlerFunc(func(_ context.Context, writer dns.ResponseWriter, request *dns.Msg) {
		select {
		case queries <- struct{}{}:
		default:
		}
		if !respond {
			return
		}
		if len(request.Question) != 1 {
			t.Errorf("local DNS server received %d questions", len(request.Question))
			return
		}
		answer, err := dns.New(fmt.Sprintf("%s 60 IN A %s", request.Question[0].Header().Name, dnsTestAnswer))
		if err != nil {
			t.Errorf("construct local DNS answer: %v", err)
			return
		}
		response := &dns.Msg{
			MsgHeader: request.MsgHeader,
			Question:  request.Question,
			Answer:    []dns.RR{answer},
		}
		response.Response = true
		response.Authoritative = true
		response.Rcode = dns.RcodeSuccess
		if err := response.Pack(); err != nil {
			t.Errorf("pack local DNS response: %v", err)
			return
		}
		if _, err := response.WriteTo(writer); err != nil {
			t.Errorf("write local DNS response: %v", err)
		}
	})

	started := make(chan struct{})
	server := &dns.Server{
		Net:     network,
		Handler: handler,
		NotifyStartedFunc: func(context.Context) {
			close(started)
		},
	}
	var address string
	switch network {
	case "udp":
		connection, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen for local UDP DNS server: %v", err)
		}
		server.PacketConn = connection
		address = connection.LocalAddr().String()
	case "tcp":
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen for local TCP DNS server: %v", err)
		}
		server.Listener = listener
		address = listener.Addr().String()
	default:
		t.Fatalf("unsupported local DNS test network %q", network)
	}
	server.Addr = address
	serveError := make(chan error, 1)
	go func() {
		serveError <- server.ListenAndServe()
	}()
	select {
	case <-started:
	case err := <-serveError:
		t.Fatalf("start local %s DNS server: %v", network, err)
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out starting local %s DNS server", network)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		server.Shutdown(ctx)
		select {
		case err := <-serveError:
			if err != nil && !errors.Is(err, net.ErrClosed) {
				t.Errorf("local %s DNS server stopped with error: %v", network, err)
			}
		case <-ctx.Done():
			t.Errorf("local %s DNS server did not stop: %v", network, ctx.Err())
		}
	})
	return address, queries
}

func dnsTestRange(t *testing.T, cidr string) []net.IPNet {
	t.Helper()
	_, network, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatalf("parse test respond range: %v", err)
	}
	return []net.IPNet{*network}
}

func collectDNSPingEvents(t *testing.T, events <-chan pinger.PingEvent) []pinger.PingEvent {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	var collected []pinger.PingEvent
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return collected
			}
			collected = append(collected, event)
		case <-timer.C:
			t.Fatal("timed out waiting for DNS probe events")
		}
	}
}

func TestPingHandlerDNSDispatchesUDPAndTCP(t *testing.T) {
	for _, transport := range []dnsprobe.Transport{dnsprobe.TransportUDP, dnsprobe.TransportTCP} {
		t.Run(string(transport), func(t *testing.T) {
			address, queries := startLocalDNSServer(t, string(transport), true)
			timeout := int64(2000)
			l7 := pinger.L7ProtoDNS
			handler := &PingHandler{RespondRange: dnsTestRange(t, "127.0.0.0/8"), CounterStore: dnsTestCounterStore}
			events := collectDNSPingEvents(t, handler.Probe(context.Background(), &pinger.SimplePingRequest{
				From:         []string{"agent-a"},
				L7PacketType: &l7,
				DNSTargets: []dnsprobe.LookupParameter{{
					CorrelationID: "dns-real-dispatch",
					AddrPort:      address,
					Target:        "outside-range.test",
					TimeoutMs:     &timeout,
					Transport:     &transport,
					QueryType:     dnsprobe.DNSQueryTypeA,
				}},
			}))

			if len(events) != 1 {
				t.Fatalf("DNS probe returned %d events: %+v", len(events), events)
			}
			if events[0].Error != nil || events[0].Err != nil {
				t.Fatalf("DNS probe returned an error: %+v", events[0])
			}
			result, ok := events[0].Data.(*dnsprobe.QueryResult)
			if !ok {
				t.Fatalf("DNS probe event data has type %T, want *dnsprobe.QueryResult", events[0].Data)
			}
			if result.CorrelationID != "dns-real-dispatch" || result.Server != address || result.Target != "outside-range.test" || result.QueryType != dnsprobe.DNSQueryTypeA || result.TransportUsed != transport || result.Rcode != "NOERROR" {
				t.Fatalf("DNS result lost request or response fields: %+v", result)
			}
			if !reflect.DeepEqual(result.AnswerStrings, []string{dnsTestAnswer}) {
				t.Fatalf("DNS answer strings = %q, want [%s]", result.AnswerStrings, dnsTestAnswer)
			}
			select {
			case <-queries:
			default:
				t.Fatal("local DNS server did not observe the query")
			}
		})
	}
}

func TestPingHandlerDNSRespondRangeRejectsResolverBeforeQuery(t *testing.T) {
	address, queries := startLocalDNSServer(t, "udp", true)
	l7 := pinger.L7ProtoDNS
	transport := dnsprobe.TransportUDP
	handler := &PingHandler{RespondRange: dnsTestRange(t, "192.0.2.0/24"), CounterStore: dnsTestCounterStore}
	events := collectDNSPingEvents(t, handler.Probe(context.Background(), &pinger.SimplePingRequest{
		L7PacketType: &l7,
		DNSTargets: []dnsprobe.LookupParameter{{
			AddrPort:  address,
			Target:    "outside-range.test",
			Transport: &transport,
			QueryType: dnsprobe.DNSQueryTypeA,
		}},
	}))
	if len(events) != 1 || events[0].Err == nil || !strings.Contains(*events[0].Err, "DNS server IP 127.0.0.1 is not in the respond range") {
		t.Fatalf("DNS respond-range rejection events = %+v", events)
	}
	select {
	case <-queries:
		t.Fatal("DNS query was sent before the resolver was rejected")
	default:
	}
}

func TestPingHandlerDNSPropagatesLookupErrors(t *testing.T) {
	l7 := pinger.L7ProtoDNS
	handler := &PingHandler{CounterStore: dnsTestCounterStore}
	events := collectDNSPingEvents(t, handler.Probe(context.Background(), &pinger.SimplePingRequest{
		L7PacketType: &l7,
		DNSTargets: []dnsprobe.LookupParameter{{
			AddrPort:  "127.0.0.1:53",
			Target:    "example.test",
			QueryType: dnsprobe.DNSQueryType("invalid"),
		}},
	}))
	if len(events) != 1 || events[0].Error == nil || events[0].Err == nil || !strings.Contains(*events[0].Err, "query type") {
		t.Fatalf("DNS lookup error was not propagated in both error fields: %+v", events)
	}
}

func TestPingHandlerDNSCancellationClosesProbe(t *testing.T) {
	address, queries := startLocalDNSServer(t, "udp", false)
	timeout := int64(10000)
	l7 := pinger.L7ProtoDNS
	transport := dnsprobe.TransportUDP
	handler := &PingHandler{CounterStore: dnsTestCounterStore}
	ctx, cancel := context.WithCancel(context.Background())
	events := handler.Probe(ctx, &pinger.SimplePingRequest{
		L7PacketType: &l7,
		DNSTargets: []dnsprobe.LookupParameter{{
			AddrPort:  address,
			Target:    "cancellation.test",
			TimeoutMs: &timeout,
			Transport: &transport,
			QueryType: dnsprobe.DNSQueryTypeA,
		}},
	})
	select {
	case <-queries:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("DNS query did not reach the local server")
	}
	cancel()

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-timer.C:
			t.Fatal("DNS probe did not stop after context cancellation")
		}
	}
}
