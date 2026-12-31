package rawtransport

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/internetworklab/cloudping/pkg/probe"
	"github.com/internetworklab/cloudping/pkg/ratelimit"
	"github.com/internetworklab/cloudping/pkg/raw"
)

// ICMPDriver adapts the shared ICMP/UDP raw transceiver to probe.Driver.
type ICMPDriver struct {
	transceiver raw.GeneralICMPTransceiver
	input       chan<- raw.ICMPSendRequest
	ctx         context.Context
	cancel      context.CancelFunc
	responses   chan probe.Response
	errors      chan error
	done        chan struct{}
	closeOnce   sync.Once
	closeErr    error
}

func NewICMP(ctx context.Context, transceiver raw.GeneralICMPTransceiver, limiter ratelimit.RateLimiter) *ICMPDriver {
	driverCtx, cancel := context.WithCancel(ctx)
	input, output, transportErrors := transceiver.GetIO(driverCtx)
	d := &ICMPDriver{
		transceiver: transceiver,
		input:       input,
		ctx:         driverCtx,
		cancel:      cancel,
		responses:   make(chan probe.Response, 16),
		errors:      make(chan error, 1),
		done:        make(chan struct{}),
	}
	if limiter != nil {
		d.input = throttleICMP(driverCtx, input, limiter)
	}
	go d.forward(output, transportErrors)
	return d
}

func throttleICMP(ctx context.Context, input chan<- raw.ICMPSendRequest, limiter ratelimit.RateLimiter) chan<- raw.ICMPSendRequest {
	limitIn, limitOut := limiter.GetIO(ctx)
	output := make(chan raw.ICMPSendRequest)
	go func() {
		defer close(limitIn)
		for {
			select {
			case request, ok := <-output:
				if !ok {
					return
				}
				select {
				case limitIn <- request:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case value, ok := <-limitOut:
				if !ok {
					return
				}
				select {
				case input <- value.(raw.ICMPSendRequest):
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return output
}

func (d *ICMPDriver) forward(output <-chan raw.ICMPReceiveReply, transportErrors <-chan error) {
	defer d.cancel()
	defer close(d.done)
	defer close(d.responses)
	defer close(d.errors)
	for {
		select {
		case <-d.ctx.Done():
			return
		case reply, ok := <-output:
			if !ok {
				return
			}
			response := probe.Response{
				Key: strconv.Itoa(reply.Seq), Value: reply, ReceivedAt: reply.ReceivedAt,
				Peer: reply.Peer, LastHop: reply.LastHop, PMTU: reply.SetMTUTo,
			}
			select {
			case d.responses <- response:
			case <-d.ctx.Done():
				return
			}
		case err, ok := <-transportErrors:
			if ok && err != nil {
				d.errors <- err
			}
			return
		}
	}
}

func (d *ICMPDriver) Prepare(request probe.Request) (probe.Prepared, error) {
	rawRequest := raw.ICMPSendRequest{
		Seq: request.Seq, TTL: request.TTL, Dst: request.Dst,
		Data: append([]byte(nil), request.Data...), PMTU: request.PMTU, MTUCap: request.MTUCap,
		WireSent: make(chan time.Time, 1),
	}
	return probe.Prepared{Key: strconv.Itoa(request.Seq), State: rawRequest}, nil
}

func (d *ICMPDriver) Send(ctx context.Context, prepared probe.Prepared) (time.Time, error) {
	request, ok := prepared.State.(raw.ICMPSendRequest)
	if !ok {
		return time.Time{}, fmt.Errorf("invalid ICMP prepared state %T", prepared.State)
	}
	request.Context = ctx
	select {
	case d.input <- request:
	case err, ok := <-d.errors:
		if ok && err != nil {
			return time.Time{}, err
		}
		return time.Time{}, fmt.Errorf("icmp transport closed")
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	case <-d.ctx.Done():
		return time.Time{}, d.ctx.Err()
	}
	select {
	case sentAt := <-request.WireSent:
		return sentAt, nil
	case err, ok := <-d.errors:
		if ok && err != nil {
			return time.Time{}, err
		}
		return time.Time{}, fmt.Errorf("icmp transport closed")
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	case <-d.ctx.Done():
		return time.Time{}, d.ctx.Err()
	}
}

func (d *ICMPDriver) Responses() <-chan probe.Response { return d.responses }
func (d *ICMPDriver) Errors() <-chan error             { return d.errors }

func (d *ICMPDriver) Close() error {
	d.closeOnce.Do(func() {
		d.cancel()
		d.closeErr = d.transceiver.Close()
		<-d.done
	})
	return d.closeErr
}
