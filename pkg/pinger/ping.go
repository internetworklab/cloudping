package pinger

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"net"
	"sync"
	"time"

	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	"github.com/internetworklab/cloudping/pkg/probe"
	"github.com/internetworklab/cloudping/pkg/probe/rawtransport"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
	pkgraw "github.com/internetworklab/cloudping/pkg/raw"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"github.com/google/gopacket/layers"
)

type pingTransceiver interface {
	pkgraw.GeneralICMPTransceiver
}

type pingTransceiverFactory func(dst net.IPAddr, useUDP bool, udpPort *int) (pingTransceiver, error)

type SimplePinger struct {
	PingRequest  *SimplePingRequest
	RespondRange []net.IPNet
	OnSent       pkgraw.ICMPTransceiverHook
	OnReceived   pkgraw.ICMPTransceiverHook
	RateLimiter  pkgratelimit.RateLimiter
	CommonLabels *prometheus.Labels
	CounterStore *pkgmyprom.CounterStore

	newTransceiver pingTransceiverFactory
}

func (sp *SimplePinger) transceiverFor(dst net.IPAddr, useUDP bool, udpPort *int) (pingTransceiver, error) {
	if sp.newTransceiver != nil {
		return sp.newTransceiver(dst, useUDP, udpPort)
	}
	if dst.IP.To4() != nil {
		return pkgraw.NewICMP4Transceiver(pkgraw.ICMP4TransceiverConfig{
			UDPBasePort: udpPort, UseUDP: useUDP, OnSent: sp.OnSent, OnReceived: sp.OnReceived,
		})
	}
	return pkgraw.NewICMP6Transceiver(pkgraw.ICMP6TransceiverConfig{
		UseUDP: useUDP, UDPBasePort: udpPort, OnSent: sp.OnSent, OnReceived: sp.OnReceived,
	})
}

type requestPlanner struct {
	protocol probe.Protocol
	ttl      TTLGenerator
	dst      net.IPAddr
	dstPort  int
	payload  []byte
	timeout  time.Duration
	pmtu     int
}

func newRequestPlanner(protocol probe.Protocol, pingRequest *SimplePingRequest, dst net.IPAddr, dstPort int, payload []byte, timeout time.Duration) *requestPlanner {
	ttl := pingRequest.TTL
	if ttl == nil {
		ttl = &RangeTTL{TTLs: []int{defaultTTL}}
	}
	return &requestPlanner{protocol: protocol, ttl: ttl, dst: dst, dstPort: dstPort, payload: payload, timeout: timeout, pmtu: pkgutils.MaxIPPacketLen}
}

func (p *requestPlanner) next(previous *probe.Track, seq int) (probe.Request, bool) {
	request := probe.Request{
		Protocol: p.protocol, Seq: seq, Dst: p.dst, DstPort: p.dstPort, Data: p.payload,
		MTUCap: pkgutils.MaxIPPacketLen, Timeout: p.timeout,
	}
	if previous == nil {
		request.TTL = p.ttl.Get()
		p.ttl.Forward()
		return request, true
	}
	if previous.FoundLastHop() {
		if autoTTL, ok := p.ttl.(*AutoTTL); ok {
			autoTTL.Reset()
			p.pmtu = pkgutils.MaxIPPacketLen
		}
	}
	nextTTL := p.ttl.Get()
	if setMTUTo := previous.PMTU(); setMTUTo != nil {
		p.pmtu = *setMTUTo
		if previous.Request.TTL > 1 {
			nextTTL = previous.Request.TTL
		}
	} else {
		p.ttl.Forward()
	}
	request.TTL = nextTTL
	request.PMTU = &p.pmtu
	return request, true
}

func rawEntryFromTrack(track probe.Track) (*pkgraw.ICMPTrackerEntry, error) {
	entry := &pkgraw.ICMPTrackerEntry{
		Seq: track.Request.Seq, TTL: track.Request.TTL, OriginDstAddr: &track.Request.Dst, SentAt: track.SentAt,
	}
	for _, reply := range track.Replies {
		rawReply, ok := reply.Value.(pkgraw.ICMPReceiveReply)
		if !ok {
			return nil, fmt.Errorf("unexpected ICMP reply type %T", reply.Value)
		}
		entry.Raw = append(entry.Raw, rawReply)
		entry.ReceivedAt = append(entry.ReceivedAt, reply.ReceivedAt)
		entry.RTTNanoSecs = append(entry.RTTNanoSecs, reply.RTT.Nanoseconds())
		entry.RTTMilliSecs = append(entry.RTTMilliSecs, reply.RTT.Milliseconds())
	}
	return entry, nil
}

func (sp *SimplePinger) pingTarget(ctx context.Context, destHostName string, outputEVChan chan<- PingEvent) {
	pingRequest := sp.PingRequest
	commonLabels := sp.CommonLabels
	counterStore := sp.CounterStore
	emitError := func(err error) {
		select {
		case outputEVChan <- PingEvent{Error: err}:
		case <-ctx.Done():
		}
	}
	if destHostName == "" {
		if len(pingRequest.Targets) == 0 {
			emitError(fmt.Errorf("destination or targets are required"))
			return
		}
		destHostName = pingRequest.Targets[0]
	}
	resolveTimeout := 10 * time.Second
	if pingRequest.ResolveTimeoutMilliseconds != nil {
		resolveTimeout = time.Duration(*pingRequest.ResolveTimeoutMilliseconds) * time.Millisecond
	}
	resolver := pkgutils.NewCustomResolver(pingRequest.Resolver, resolveTimeout)
	dstPtr, err := pkgutils.SelectDstIP(ctx, resolver, destHostName, pingRequest.PreferV4, pingRequest.PreferV6, sp.RespondRange)
	if err != nil {
		emitError(err)
		return
	}
	if dstPtr == nil {
		emitError(fmt.Errorf("no destination IP found"))
		return
	}
	dst := *dstPtr
	useUDP := pingRequest.L4PacketType != nil && *pingRequest.L4PacketType == "udp"
	transceiver, err := sp.transceiverFor(dst, useUDP, pingRequest.UDPDstPort)
	if err != nil {
		emitError(fmt.Errorf("failed to create ICMP transceiver: %w", err))
		return
	}
	driver := rawtransport.NewICMP(ctx, transceiver, sp.RateLimiter)

	pkgTimeout := time.Duration(pingRequest.PktTimeoutMilliseconds) * time.Millisecond
	pkgInterval := time.Duration(pingRequest.IntvMilliseconds) * time.Millisecond
	payloadLen := 0
	if pingRequest.RandomPayloadSize != nil && *pingRequest.RandomPayloadSize > 0 {
		payloadLen = *pingRequest.RandomPayloadSize
	}
	var payload []byte
	if payloadLen > 0 {
		ipVersion, ipProtoNum := ipv4.Version, int(layers.IPProtocolICMPv4)
		if dst.IP.To4() == nil {
			ipVersion, ipProtoNum = ipv6.Version, int(layers.IPProtocolICMPv6)
		}
		if useUDP {
			ipProtoNum = int(layers.IPProtocolUDP)
		}
		maxPayloadLen := pkgraw.GetMaxPayloadLen(ipVersion, ipProtoNum, nil, pkgutils.MaxIPPacketLen)
		if payloadLen > maxPayloadLen {
			payloadLen = maxPayloadLen
		}
		payload = make([]byte, payloadLen)
		if len(payload) > 0 {
			_, _ = rand.Read(payload)
		}
	}
	protocol := probe.ProtocolICMP
	if useUDP {
		protocol = probe.ProtocolUDP
	}
	planner := newRequestPlanner(protocol, pingRequest, dst, 0, payload, pkgTimeout)
	count := -1
	if pingRequest.TotalPkts != nil {
		count = *pingRequest.TotalPkts
	}
	eventBuffer := 2 * int(pkgTimeout.Seconds()/math.Max(1, pkgInterval.Seconds()))
	engine := probe.Engine{
		Count: count, Interval: pkgInterval, Timeout: pkgTimeout, EventBuffer: eventBuffer,
		OnSend: func(probe.Request) { counterStore.LogPktSent(commonLabels) },
	}
	err = engine.Run(ctx, driver, planner.next, func(event probe.Event) error {
		entry, err := rawEntryFromTrack(event.Track)
		if err != nil {
			return err
		}
		if event.Kind == probe.EventReceived {
			counterStore.LogPktReceive(commonLabels)
		}
		select {
		case outputEVChan <- PingEvent{Data: entry}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		emitError(err)
	}
}

func (sp *SimplePinger) Ping(ctx context.Context) <-chan PingEvent {
	outputEVChan := make(chan PingEvent)
	go func() {
		wg := &sync.WaitGroup{}
		defer func() {
			wg.Wait()
			close(outputEVChan)
		}()
		for _, destHostName := range sp.PingRequest.Targets {
			wg.Add(1)
			go func(destination string) {
				defer wg.Done()
				sp.pingTarget(ctx, destination, outputEVChan)
			}(destHostName)
		}
	}()
	return outputEVChan
}
