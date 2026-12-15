package pinger

import (
	"context"
	"fmt"
	"log"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	cryptoRand "crypto/rand"

	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
	pkgraw "github.com/internetworklab/cloudping/pkg/raw"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"github.com/google/gopacket/layers"
	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	"github.com/prometheus/client_golang/prometheus"
)

func rateLimitIO(ctx context.Context, inC chan<- pkgraw.ICMPSendRequest, rl pkgratelimit.RateLimiter) chan<- pkgraw.ICMPSendRequest {
	rlIn, rlOut := rl.GetIO(ctx)

	go func() {
		for item := range rlOut {
			inC <- item.(pkgraw.ICMPSendRequest)
		}
	}()

	wrappedInC := make(chan pkgraw.ICMPSendRequest)
	go func() {
		defer close(rlIn)
		for item := range wrappedInC {
			rlIn <- item
		}
	}()

	return wrappedInC
}

type pingTransceiver interface {
	pkgraw.GeneralICMPTransceiver
	Run(context.Context) <-chan error
}

type pingTransceiverFactory func(dst net.IPAddr, useUDP bool, udpPort *int) (pingTransceiver, error)

type SimplePinger struct {
	PingRequest   *SimplePingRequest
	IPInfoAdapter pkgipinfo.GeneralIPInfoAdapter
	RespondRange  []net.IPNet
	OnSent        pkgraw.ICMPTransceiverHook
	OnReceived    pkgraw.ICMPTransceiverHook
	RateLimiter   pkgratelimit.RateLimiter
	CommonLabels  *prometheus.Labels
	CounterStore  *pkgmyprom.CounterStore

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

func (sp *SimplePinger) Ping(ctx context.Context) <-chan PingEvent {
	commonLabels := sp.CommonLabels
	counterStore := sp.CounterStore

	outputEVChan := make(chan PingEvent)

	go func() {
		wg := &sync.WaitGroup{}
		defer func() {
			wg.Wait()
			close(outputEVChan)
		}()

		for _, destHostName := range sp.PingRequest.Targets {
			wg.Add(1)
			go func(destHostName string) {
				defer wg.Done()
				emitError := func(err error) {
					select {
					case outputEVChan <- PingEvent{Error: err}:
					case <-ctx.Done():
					}
				}

				pingRequest := sp.PingRequest
				var err error

				buffRedundancyFactor := 2
				pkgTimeout := time.Duration(sp.PingRequest.PktTimeoutMilliseconds) * time.Millisecond
				pkgInterval := time.Duration(sp.PingRequest.IntvMilliseconds) * time.Millisecond
				trackerConfig := &pkgraw.ICMPTrackerConfig{
					PacketTimeout:                 pkgTimeout,
					TimeoutChannelEventBufferSize: buffRedundancyFactor * int(pkgTimeout.Seconds()/math.Max(1, pkgInterval.Seconds())),
				}
				tracker, err := pkgraw.NewICMPTracker(trackerConfig)
				if err != nil {
					emitError(fmt.Errorf("failed to create ICMP tracker: %w", err))
					return
				}
				tracker.Run(ctx)

				resolveTimeout := 10 * time.Second
				if sp.PingRequest.ResolveTimeoutMilliseconds != nil {
					resolveTimeout = time.Duration(*sp.PingRequest.ResolveTimeoutMilliseconds) * time.Millisecond
				}
				resolver := pkgutils.NewCustomResolver(pingRequest.Resolver, resolveTimeout)

				if destHostName == "" {
					if len(pingRequest.Targets) == 0 {
						outputEVChan <- PingEvent{Error: fmt.Errorf("destination or targets are required")}
						return
					}
					destHostName = strings.TrimSpace(pingRequest.Targets[0])
				}
				if destHostName == "" {
					outputEVChan <- PingEvent{Error: fmt.Errorf("target is empty")}
					return
				}

				dstPtr, err := pkgutils.SelectDstIP(ctx, resolver, destHostName, pingRequest.PreferV4, pingRequest.PreferV6, sp.RespondRange)
				if err != nil {
					outputEVChan <- PingEvent{Error: err}
					return
				}

				if dstPtr == nil {
					outputEVChan <- PingEvent{Error: fmt.Errorf("no destination IP found")}
					return
				}
				dst := *dstPtr

				useUDP := sp.PingRequest.L4PacketType != nil && *sp.PingRequest.L4PacketType == "udp"
				udpPort := sp.PingRequest.UDPDstPort

				transceiver, err := sp.transceiverFor(dst, useUDP, udpPort)
				if err != nil {
					emitError(fmt.Errorf("failed to create ICMP transceiver: %w", err))
					return
				}
				transceiverErrCh := transceiver.Run(ctx)

				payloadLen := 0
				if pingRequest.RandomPayloadSize != nil && *pingRequest.RandomPayloadSize > 0 {
					payloadLen = *pingRequest.RandomPayloadSize
				}

				// the initial guess of PMTU is the maximum size of an IP (or IPv6) packet
				// (header included); it will be refined by ICMP feedback as probing goes.
				initialMTUGuess := pkgutils.MaxIPPacketLen
				var payload []byte = nil
				if payloadLen > 0 {
					ipVersion := ipv4.Version
					ipProtoNum := int(layers.IPProtocolICMPv4)
					if dst.IP.To4() == nil {
						ipVersion = ipv6.Version
						ipProtoNum = int(layers.IPProtocolICMPv6)
					}
					if useUDP {
						ipProtoNum = int(layers.IPProtocolUDP)
					}
					maxPayloadLen := pkgraw.GetMaxPayloadLen(ipVersion, ipProtoNum, nil, initialMTUGuess)
					if payloadLen > maxPayloadLen {
						payloadLen = maxPayloadLen
						log.Printf("truncated payload length to %d bytes", payloadLen)
					}
					payload = make([]byte, payloadLen)
					if len(payload) > 0 {
						cryptoRand.Read(payload)
					}
				}

				type SendControl struct {
					PMTU *int
					TTL  int
					Seq  int
				}

				var numPktsSent *int = new(int)
				*numPktsSent = 0
				ctrlSignals := make(chan SendControl, 1)
				ctrlSignals <- SendControl{
					Seq:  *numPktsSent + 1,
					PMTU: nil,
					TTL:  pingRequest.TTL.Get(),
				}
				pingRequest.TTL.Forward()

				waitForEVGenCh := make(chan interface{})
				go func() {
					log.Printf("ICMP Event-generating goroutine for %s is started", dst.String())
					defer close(waitForEVGenCh)
					defer close(ctrlSignals)
					defer log.Printf("ICMP Event-generating goroutine for %s is exitting", dst.String())

					var pmtu *int = new(int)
					*pmtu = initialMTUGuess

					for {
						select {
						case <-ctx.Done():
							log.Printf("In ICMP Event-generating goroutine for %s, got context done", dst.String())
							return
						case ev, ok := <-tracker.RecvEvC:
							if !ok {
								// means that the tracker is no longer usable
								log.Printf("the ICMP event tracker is confirmed to be closed")
								return
							}

							var wrappedEV *pkgraw.ICMPTrackerEntry = &ev

							if wrappedEV.FoundLastHop() {
								if autoTTL, ok := pingRequest.TTL.(*AutoTTL); ok {
									autoTTL.Reset()

									// after the last hop is met, we reset the probing MTU, allow it
									// to probe the PMTU of other paths as well as the next packet will start at TTL=1
									*pmtu = initialMTUGuess
								}
							}

							if sp.IPInfoAdapter != nil {
								wrappedEV, err = wrappedEV.ResolveIPInfo(ctx, sp.IPInfoAdapter)
								if err != nil {
									log.Printf("failed to resolve IP info: %v", err)
									err = nil
								}
							}

							wrappedEV, err = wrappedEV.ResolveRDNS(ctx, resolver)
							if err != nil {
								log.Printf("failed to resolve RDNS: %v", err)
								err = nil
							}

							nextTTL := pingRequest.TTL.Get()
							if setMTUTo := wrappedEV.GetPMTU(); setMTUTo != nil {
								*pmtu = *setMTUTo
								if wrappedEV != nil && wrappedEV.TTL > 1 {
									nextTTL = wrappedEV.TTL
									wrappedEV.TTL = wrappedEV.TTL - 1
								}
							} else {
								pingRequest.TTL.Forward()
							}

							outputEVChan <- PingEvent{Data: wrappedEV}
							*numPktsSent++

							if pingRequest.TotalPkts != nil && tracker.GetUnAcked() == 0 && tracker.GetAckedSeq() == *pingRequest.TotalPkts {
								// the SEQ of reply packet is un-reliable, since the order of reply packets is not guaranteed.
								log.Printf("Max number of packets to send: %d, received ev of seq %d, no more icmp events will be generated", *pingRequest.TotalPkts, ev.Seq)
								return
							}

							<-time.After(time.Duration(pingRequest.IntvMilliseconds) * time.Millisecond)

							ctrlSignals <- SendControl{
								Seq:  *numPktsSent + 1,
								PMTU: pmtu,
								TTL:  nextTTL,
							}
						}
					}
				}()

				inRawC, outC, errC := transceiver.GetIO(ctx)
				inC := inRawC
				if ratelimiter := sp.RateLimiter; ratelimiter != nil {
					inC = rateLimitIO(ctx, inRawC, ratelimiter)
				}

				go func() {
					log.Printf("ICMPSending goroutine for %s is started", dst.String())
					defer log.Printf("ICMPSending goroutine for %s is exitting", dst.String())
					defer func() {
						_ = transceiver.Close()
						_ = tracker.ForgetAllAndClose()
					}()

					for {
						select {
						case <-ctx.Done():
							log.Printf("In ICMPSending goroutine for %s, got context done", dst.String())
							return
						case rxPkt, ok := <-outC:
							if !ok {
								return
							}

							if err := tracker.MarkReceived(rxPkt.Seq, rxPkt); err != nil {
								log.Printf("In ICMPReceiving goroutine for %s, failed to mark received: %v", dst.String(), err)
								return
							}
							counterStore.LogPktReceive(commonLabels)

						case rxErr, ok := <-errC:
							if ok && rxErr != nil {
								log.Printf("In ICMPSending goroutine for %s, got transceiver error: %v", dst.String(), rxErr)
								return
							}

						case err := <-transceiverErrCh:
							log.Printf("In ICMPSending goroutine for %s, got transceiver error: %v", dst.String(), err)
							return
						case ctrlSignal, ok := <-ctrlSignals:
							if !ok {
								log.Printf("In ICMPSending goroutine for %s, no more sending requests will be generated", dst.String())
								return
							}

							req := pkgraw.ICMPSendRequest{
								Seq:    ctrlSignal.Seq,
								TTL:    ctrlSignal.TTL,
								Dst:    dst,
								Data:   payload,
								PMTU:   ctrlSignal.PMTU,
								MTUCap: initialMTUGuess,
							}

							// MarkSent first, then actually send it.
							// otherwise, if send it before marking sent, and if the reply is received too early,
							// there would be a race condition (the reply packet can't find the corresponding sent entry)
							if err := tracker.MarkSent(req.Seq, req.TTL, &dst); err != nil {
								log.Printf("In ICMPSending goroutine for %s, failed to mark sent: %v", dst.String(), err)
								return
							}
							select {
							case inC <- req:
								counterStore.LogPktSent(commonLabels)
							case <-ctx.Done():
								return
							case rxErr, ok := <-errC:
								if ok && rxErr != nil {
									log.Printf("In ICMPSending goroutine for %s, got transceiver error while sending: %v", dst.String(), rxErr)
								}
								return
							case err := <-transceiverErrCh:
								log.Printf("In ICMPSending goroutine for %s, got transceiver error while sending: %v", dst.String(), err)
								return
							}
						}
					}
				}()

				<-waitForEVGenCh
			}(destHostName)
		}
	}()

	return outputEVChan
}
