package rawtransport

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/internetworklab/cloudping/pkg/probe"
	"github.com/internetworklab/cloudping/pkg/ratelimit"
	"github.com/internetworklab/cloudping/pkg/tcping"
)

// TCPDriver adapts raw SYN packet I/O to probe.Driver.
type TCPDriver struct {
	sender    tcping.Sender
	gate      *sendGate
	ctx       context.Context
	cancel    context.CancelFunc
	responses chan probe.Response
	errors    chan error
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
	filter    tcping.FilterRequirements
}

func NewTCP(ctx context.Context, sender tcping.Sender, destinationPort int, limiter ratelimit.RateLimiter) *TCPDriver {
	driverCtx, cancel := context.WithCancel(ctx)
	d := &TCPDriver{
		sender: sender, gate: newSendGate(driverCtx, limiter), ctx: driverCtx, cancel: cancel,
		responses: make(chan probe.Response, 16), errors: make(chan error, 1), done: make(chan struct{}),
	}
	requireSYN, requireACK := true, true
	d.filter = tcping.FilterRequirements{SYN: &requireSYN, ACK: &requireACK, SrcPort: &destinationPort}
	go d.forward(sender.GetPackets())
	return d
}

func (d *TCPDriver) forward(packets <-chan *tcping.PacketInfo) {
	defer d.cancel()
	defer close(d.done)
	defer close(d.responses)
	defer close(d.errors)
	for {
		select {
		case <-d.ctx.Done():
			return
		case pkt, ok := <-packets:
			if !ok {
				return
			}
			pkt, ok = tcping.MatchPacket(pkt, &d.filter)
			if !ok {
				continue
			}
			key, ok := tcping.SYNResponseKey(pkt)
			if !ok {
				continue
			}
			response := probe.Response{
				Key: key, Value: pkt, ReceivedAt: time.Now(), Peer: pkt.SrcIP.String(), LastHop: true,
				OnMatched: func(state any) error {
					receipt, ok := state.(*tcping.TCPSYNSentReceipt)
					if !ok {
						return fmt.Errorf("invalid TCP prepared state %T", state)
					}
					return d.sender.Reset(d.ctx, receipt, pkt)
				},
			}
			select {
			case d.responses <- response:
			case <-d.ctx.Done():
				return
			}
		}
	}
}

func (d *TCPDriver) Prepare(request probe.Request) (probe.Prepared, error) {
	ttl := request.TTL
	receipt, err := d.sender.Prepare(&tcping.TCPSYNRequest{
		DstIP: request.Dst.IP, DstPort: request.DstPort, Timeout: request.Timeout,
		TTL: &ttl, Seq: rand.Uint32(), Window: 0xffff,
	})
	if err != nil {
		return probe.Prepared{}, err
	}
	key := tcping.SYNRequestKey(receipt)
	if key == "" {
		receipt.Release()
		return probe.Prepared{}, fmt.Errorf("failed to correlate tcp syn request")
	}
	return probe.Prepared{Key: key, State: receipt, Release: receipt.Release}, nil
}

func (d *TCPDriver) Send(ctx context.Context, prepared probe.Prepared) (time.Time, error) {
	receipt, ok := prepared.State.(*tcping.TCPSYNSentReceipt)
	if !ok {
		return time.Time{}, fmt.Errorf("invalid TCP prepared state %T", prepared.State)
	}
	if err := d.gate.wait(ctx, time.Now()); err != nil {
		return time.Time{}, err
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	return d.sender.SendPrepared(ctx, receipt)
}

func (d *TCPDriver) Responses() <-chan probe.Response { return d.responses }
func (d *TCPDriver) Errors() <-chan error             { return d.errors }

func (d *TCPDriver) Close() error {
	d.closeOnce.Do(func() {
		d.cancel()
		if d.gate != nil {
			d.gate.close()
		}
		d.closeErr = d.sender.Close()
		<-d.done
	})
	return d.closeErr
}
