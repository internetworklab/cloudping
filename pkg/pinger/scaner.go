package pinger

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	"github.com/internetworklab/cloudping/pkg/probe"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
	pkgraw "github.com/internetworklab/cloudping/pkg/raw"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"github.com/prometheus/client_golang/prometheus"
)

type SimpleBlockScanner struct {
	PingRequest  *SimplePingRequest
	RespondRange []net.IPNet
	OnSent       pkgraw.ICMPTransceiverHook
	OnReceived   pkgraw.ICMPTransceiverHook
	RateLimiter  pkgratelimit.RateLimiter
	CommonLabels *prometheus.Labels
	CounterStore *pkgmyprom.CounterStore
}

type IPProbeEvent struct {
	RTT  int64
	Peer string
}

func (sp *SimpleBlockScanner) withRateLimiter(ctx context.Context, unthrottled <-chan net.IP, rateLimiter pkgratelimit.RateLimiter) <-chan net.IP {
	rlIn, rlOut := rateLimiter.GetIO(context.Background())

	throttled := make(chan net.IP)

	go func() {
		defer close(throttled)
		for {
			select {
			case item, ok := <-rlOut:
				if !ok {
					return
				}
				select {
				case throttled <- item.(net.IP):
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		defer close(rlIn)
		for {
			select {
			case ip, ok := <-unthrottled:
				if !ok {
					return
				}
				select {
				case rlIn <- ip:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	return throttled
}

// flightCounter provides context-aware waiting without leaving a goroutine
// blocked in sync.WaitGroup.Wait after cancellation.
type flightCounter struct {
	mu    sync.Mutex
	count int
	zero  chan struct{}
}

func newFlightCounter() *flightCounter {
	zero := make(chan struct{})
	close(zero)
	return &flightCounter{zero: zero}
}

func (c *flightCounter) Add() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.count == 0 {
		c.zero = make(chan struct{})
	}
	c.count++
}

func (c *flightCounter) Done() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.count == 0 {
		return
	}
	c.count--
	if c.count == 0 {
		close(c.zero)
	}
}

func (c *flightCounter) Wait(ctx context.Context) {
	c.mu.Lock()
	zero, count := c.zero, c.count
	c.mu.Unlock()
	if count == 0 {
		return
	}
	select {
	case <-zero:
	case <-ctx.Done():
	}
}

func waitScannerInterval(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (sp *SimpleBlockScanner) Ping(ctx context.Context) <-chan PingEvent {
	outputEVChan := make(chan PingEvent)

	go func() {
		defer close(outputEVChan)

		var wg sync.WaitGroup
		for _, ipCidrStr := range sp.PingRequest.Targets {
			ch := sp.pingCIDR(ctx, ipCidrStr)
			wg.Add(1)
			go func(ch <-chan PingEvent) {
				defer wg.Done()
				for ev := range ch {
					outputEVChan <- ev
				}
			}(ch)
		}
		wg.Wait()
	}()

	return outputEVChan
}

func (sp *SimpleBlockScanner) pingCIDR(ctx context.Context, ipCidrStr string) <-chan PingEvent {
	ch := make(chan PingEvent)

	commonLabels := sp.CommonLabels
	counterStore := sp.CounterStore

	go func() {
		var goroutineWG sync.WaitGroup
		inFlight := newFlightCounter()
		var tracker *probe.Tracker
		var transceiver pkgraw.GeneralICMPTransceiver
		defer close(ch)
		defer goroutineWG.Wait()
		defer func() {
			inFlight.Wait(ctx)
			if tracker != nil {
				tracker.Close()
			}
			if transceiver != nil {
				_ = transceiver.Close()
			}
		}()

		pingRequest := sp.PingRequest

		pkgTimeout := time.Duration(pingRequest.PktTimeoutMilliseconds) * time.Millisecond
		pkgInterval := time.Duration(pingRequest.IntvMilliseconds) * time.Millisecond
		tracker = probe.NewTracker(ctx, probe.TrackerConfig{Timeout: pkgTimeout, EventBuffer: 16})

		nwAddr, ipNet, err := net.ParseCIDR(ipCidrStr)
		if err != nil {
			ch <- PingEvent{Error: fmt.Errorf("invalid cidr %w: %s", err, ipCidrStr)}
			return
		}

		if ipNet == nil {
			ch <- PingEvent{Error: fmt.Errorf("invalid cidr: %s", ipCidrStr)}
			return
		}

		if len(sp.RespondRange) > 0 && !pkgutils.IsSubset(*ipNet, sp.RespondRange) {
			ch <- PingEvent{Error: fmt.Errorf("invalid cidr: %s, it does not fall within the allowed set.", ipNet.String())}
			return
		}

		if nwAddr.IsLinkLocalUnicast() || nwAddr.IsLinkLocalMulticast() {
			ch <- PingEvent{Error: fmt.Errorf("link-local addresses are not supported: %s", ipCidrStr)}
			return
		}

		ones, bits := ipNet.Mask.Size()
		hostBits := bits - ones
		if hostBits > 32 {
			ch <- PingEvent{Error: fmt.Errorf("too many host bits (%d) in cidr: %s (maximum 32)", hostBits, ipCidrStr)}
			return
		}

		useUDP := pingRequest.L4PacketType != nil && *pingRequest.L4PacketType == "udp"
		udpPort := pingRequest.UDPDstPort

		if nwAddr.To4() != nil {
			icmp4tr, err := pkgraw.NewICMP4Transceiver(pkgraw.ICMP4TransceiverConfig{
				UDPBasePort: udpPort,
				UseUDP:      useUDP,
				OnSent:      sp.OnSent,
				OnReceived:  sp.OnReceived,
			})
			if err != nil {
				log.Fatalf("failed to create ICMP4 transceiver: %v", err)
			}
			transceiver = icmp4tr
		} else {
			icmp6tr, err := pkgraw.NewICMP6Transceiver(pkgraw.ICMP6TransceiverConfig{
				UseUDP:      useUDP,
				UDPBasePort: udpPort,
				OnSent:      sp.OnSent,
				OnReceived:  sp.OnReceived,
			})
			if err != nil {
				log.Fatalf("failed to create ICMP6 transceiver: %v", err)
			}
			transceiver = icmp6tr
		}

		// GetIO creates its own goroutine for send/receive — no need to call Run().
		inC, outC, errC := transceiver.GetIO(ctx)

		// Receiving goroutine: drain ICMP replies from the transceiver and feed
		// them to the tracker.  This runs independently so that outC is always
		// drained, which keeps the transceiver goroutine unblocked and able to
		// accept our sends on inC.
		goroutineWG.Add(1)
		go func() {
			defer goroutineWG.Done()

			for {
				select {
				case <-ctx.Done():
					return
				case rxPkt, ok := <-outC:
					if !ok {
						return
					}
					if err := tracker.MarkReceived(probe.Response{
						Key: strconv.Itoa(rxPkt.Seq), Value: rxPkt, ReceivedAt: rxPkt.ReceivedAt,
						Peer: rxPkt.Peer, LastHop: rxPkt.LastHop, PMTU: rxPkt.SetMTUTo,
					}); err != nil {
						log.Printf("failed to mark received for seq %d: %v", rxPkt.Seq, err)
						return
					}
					counterStore.LogPktReceive(commonLabels)
				case rxErr, ok := <-errC:
					if ok && rxErr != nil {
						log.Printf("transceiver error: %v", rxErr)
					}
					return
				}
			}
		}()

		// Tracker event drain goroutine: consume events from the shared tracker
		// and forward them as PingEvents, keeping the receive path unblocked.
		goroutineWG.Add(1)
		go func() {
			defer goroutineWG.Done()
			for ev := range tracker.Events() {
				select {
				case ch <- PingEvent{Data: sp.newProbeEvent(ev.Track)}:
					if ev.First {
						inFlight.Done()
					}
				case <-ctx.Done():
					// Context cancelled — stop draining. The defer in the
					// parent goroutine handles the context-aware in-flight wait.
					return
				}
			}
		}()

		// Main loop: iterate addresses and send pings.
		addressesChRaw := pkgutils.GetMemberAddresses32(ctx, *ipNet)
		var addressesCh <-chan net.IP
		if sp.RateLimiter != nil {
			addressesCh = sp.withRateLimiter(ctx, addressesChRaw, sp.RateLimiter)
		} else {
			addressesCh = addressesChRaw
		}
		numPktsSent := 0

		for {
			select {
			case <-ctx.Done():
				return
			case dstIP, ok := <-addressesCh:
				if !ok {
					// All addresses have been sent.  The deferred in-flight
					// wait will ensure every outstanding ping settles (via
					// pong or timeout) before ch is closed, unless the
					// context is cancelled first.
					return
				}

				dstIPAddr := net.IPAddr{IP: dstIP}
				nextTTL := pingRequest.TTL.Get()
				pingRequest.TTL.Forward()

				seq := numPktsSent + 1
				sendCtx, cancelSend := context.WithTimeout(ctx, pkgTimeout)
				req := pkgraw.ICMPSendRequest{
					Seq:      seq,
					TTL:      nextTTL,
					Dst:      dstIPAddr,
					Context:  sendCtx,
					WireSent: make(chan time.Time, 1),
				}

				// MarkSent first, then actually send it.
				// If we send before marking, and the reply arrives too early,
				// the reply packet can't find the corresponding sent entry.
				protocol := probe.ProtocolICMP
				if useUDP {
					protocol = probe.ProtocolUDP
				}
				trackRequest := probe.Request{Protocol: protocol, Seq: seq, TTL: nextTTL, Dst: dstIPAddr, Timeout: pkgTimeout}
				if err := tracker.MarkSent(trackRequest, probe.Prepared{Key: strconv.Itoa(seq), State: req}); err != nil {
					log.Printf("failed to mark sent for %s: %v", dstIPAddr, err)
					cancelSend()
					return
				}
				inFlight.Add()

				select {
				case inC <- req:
				case <-sendCtx.Done():
					tracker.Cancel(strconv.Itoa(seq))
					inFlight.Done()
					cancelSend()
					return
				}

				select {
				case sentAt := <-req.WireSent:
					if err := tracker.MarkSentAt(strconv.Itoa(seq), sentAt); err != nil {
						log.Printf("failed to handle early response for %s: %v", dstIPAddr, err)
						cancelSend()
						return
					}
				case <-sendCtx.Done():
					tracker.Cancel(strconv.Itoa(seq))
					inFlight.Done()
					cancelSend()
					return
				}
				cancelSend()
				numPktsSent++
				counterStore.LogPktSent(commonLabels)
				if !waitScannerInterval(ctx, pkgInterval) {
					return
				}
			}
		}
	}()

	return ch
}

func (sp *SimpleBlockScanner) newProbeEvent(track probe.Track) *IPProbeEvent {
	outEv := &IPProbeEvent{
		RTT: -1,
	}
	if len(track.Replies) > 0 {
		outEv.RTT = track.Replies[len(track.Replies)-1].RTT.Milliseconds()
	}
	outEv.Peer = track.Request.Dst.String()
	return outEv
}
