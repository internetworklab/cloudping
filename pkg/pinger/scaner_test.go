package pinger

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestFlightCounterWaitCanBeCancelled(t *testing.T) {
	counter := newFlightCounter()
	counter.Add()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		counter.Wait(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("flight counter wait did not cancel")
	}
	counter.Done()
	counter.Wait(context.Background())
}

type scannerTestRateLimiter struct {
	input  chan interface{}
	output chan interface{}
}

func (l *scannerTestRateLimiter) GetIO(context.Context) (chan<- interface{}, <-chan interface{}) {
	return l.input, l.output
}

func TestScannerRateLimiterStopsOnCancel(t *testing.T) {
	scanner := &SimpleBlockScanner{}
	ctx, cancel := context.WithCancel(context.Background())
	limiter := &scannerTestRateLimiter{input: make(chan interface{}), output: make(chan interface{})}
	unthrottled := make(chan net.IP)
	throttled := scanner.withRateLimiter(ctx, unthrottled, limiter)
	cancel()
	select {
	case _, ok := <-throttled:
		if ok {
			t.Fatal("throttled channel remained active after cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("rate limiter output did not close after cancellation")
	}
}
