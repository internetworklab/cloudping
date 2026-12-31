package pinger

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/internetworklab/cloudping/pkg/probe"
	"github.com/internetworklab/cloudping/pkg/probe/rawtransport"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
	pkgtcping "github.com/internetworklab/cloudping/pkg/tcping"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type TCPSYNPinger struct {
	PingRequest  *SimplePingRequest
	OnSent       pkgtcping.TCPSYNSenderHook
	OnReceived   pkgtcping.TCPSYNSenderHook
	RespondRange []net.IPNet
	RateLimiter  pkgratelimit.RateLimiter

	newSender func(context.Context, net.IP) (pkgtcping.Sender, error)
}

func (pinger *TCPSYNPinger) getHostAndPort(ctx context.Context, destination string) (net.IP, int, error) {
	destination = strings.TrimSpace(destination)
	if destination == "" {
		return nil, 0, fmt.Errorf("destination is required")
	}
	host, port, err := net.SplitHostPort(destination)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to split host and port from destination %s: %v", destination, err)
	}
	resolver := pkgutils.NewCustomResolver(pinger.PingRequest.Resolver, 10*time.Second)
	dstIPAddr, err := pkgutils.SelectDstIP(ctx, resolver, host, pinger.PingRequest.PreferV4, pinger.PingRequest.PreferV6, pinger.RespondRange)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to select dst ip: %v", err)
	}
	if dstIPAddr == nil {
		return nil, 0, fmt.Errorf("no dst ip available for %s", host)
	}
	dstPort, err := strconv.Atoi(port)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to convert port to int: %v", err)
	}
	return dstIPAddr.IP, dstPort, nil
}

func (pinger *TCPSYNPinger) senderFor(ctx context.Context, dstIP net.IP) (pkgtcping.Sender, error) {
	if pinger.newSender != nil {
		return pinger.newSender(ctx, dstIP)
	}
	config := &pkgtcping.TCPSYNSenderConfig{OnSent: pinger.OnSent}
	if dstIP.To4() == nil {
		return pkgtcping.NewTCPSYNSender6(ctx, config)
	}
	return pkgtcping.NewTCPSYNSender(ctx, config)
}

func tcpEventFromTrack(track probe.Track) (pkgtcping.TrackerEvent, error) {
	receipt, ok := track.State.(*pkgtcping.TCPSYNSentReceipt)
	if !ok {
		return pkgtcping.TrackerEvent{}, fmt.Errorf("unexpected TCP probe state %T", track.State)
	}
	snapshot := &pkgtcping.TCPSYNSentReceipt{
		Seq: track.Request.Seq - 1, SrcIP: receipt.SrcIP, SrcPort: receipt.SrcPort,
		Request: receipt.Request, SentAt: track.SentAt, SentTTL: track.Request.TTL,
	}
	eventType := pkgtcping.TrackerEVTimeout
	if len(track.Replies) > 0 {
		last := track.Replies[len(track.Replies)-1]
		pkt, ok := last.Value.(*pkgtcping.PacketInfo)
		if !ok {
			return pkgtcping.TrackerEvent{}, fmt.Errorf("unexpected TCP reply type %T", last.Value)
		}
		snapshot.ReceivedAt = last.ReceivedAt
		snapshot.ReceivedPkt = pkt
		snapshot.RTT = last.RTT
		eventType = pkgtcping.TrackerEVReceived
	}
	return pkgtcping.TrackerEvent{Type: eventType, Details: snapshot}, nil
}

func (pinger *TCPSYNPinger) pingTarget(ctx context.Context, destination string, evCh chan<- PingEvent) {
	dstIP, dstPort, err := pinger.getHostAndPort(ctx, destination)
	if err != nil {
		select {
		case evCh <- PingEvent{Error: err}:
		case <-ctx.Done():
		}
		return
	}
	sender, err := pinger.senderFor(ctx, dstIP)
	if err != nil {
		select {
		case evCh <- PingEvent{Error: fmt.Errorf("failed to create tcp syn sender: %w", err)}:
		case <-ctx.Done():
		}
		return
	}
	driver := rawtransport.NewTCP(ctx, sender, dstPort, pinger.RateLimiter)
	timeout := time.Duration(pinger.PingRequest.PktTimeoutMilliseconds) * time.Millisecond
	interval := time.Duration(pinger.PingRequest.IntvMilliseconds) * time.Millisecond
	planner := newRequestPlanner(probe.ProtocolTCPSYN, pinger.PingRequest, net.IPAddr{IP: dstIP}, dstPort, nil, timeout)
	count := -1
	if pinger.PingRequest.TotalPkts != nil {
		count = *pinger.PingRequest.TotalPkts
	}
	engine := probe.Engine{Count: count, InitialDelay: interval, Interval: interval, Timeout: timeout, EventBuffer: 16}
	err = engine.Run(ctx, driver, planner.next, func(event probe.Event) error {
		tcpEvent, err := tcpEventFromTrack(event.Track)
		if err != nil {
			return err
		}
		if event.Kind == probe.EventReceived && pinger.OnReceived != nil && tcpEvent.Details.ReceivedPkt != nil {
			pkt := tcpEvent.Details.ReceivedPkt
			pinger.OnReceived(ctx, pkt.SrcIP, int(pkt.TCP.SrcPort), pkt.DstIP, int(pkt.TCP.DstPort), pkt.Size)
		}
		select {
		case evCh <- PingEvent{Data: tcpEvent}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		select {
		case evCh <- PingEvent{Error: err}:
		case <-ctx.Done():
		}
	}
}

func (pinger *TCPSYNPinger) Ping(ctx context.Context) <-chan PingEvent {
	evCh := make(chan PingEvent, 1)
	go func() {
		wg := &sync.WaitGroup{}
		defer func() {
			wg.Wait()
			close(evCh)
		}()
		for _, destination := range pinger.PingRequest.Targets {
			wg.Add(1)
			go func(target string) {
				defer wg.Done()
				pinger.pingTarget(ctx, target, evCh)
			}(destination)
		}
	}()
	return evCh
}
