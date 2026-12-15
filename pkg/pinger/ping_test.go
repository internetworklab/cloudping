package pinger

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	pkgmyprom "github.com/internetworklab/cloudping/pkg/myprom"
	pkgraw "github.com/internetworklab/cloudping/pkg/raw"
)

var getIOFailTestCounterStore = pkgmyprom.NewCounterStore()

type getIOFailTransceiver struct {
	closeCalls atomic.Int32
}

func (t *getIOFailTransceiver) Run(context.Context) <-chan error {
	return make(chan error)
}

func (t *getIOFailTransceiver) GetIO(context.Context) (chan<- pkgraw.ICMPSendRequest, <-chan pkgraw.ICMPReceiveReply, <-chan error) {
	input := make(chan pkgraw.ICMPSendRequest)
	output := make(chan pkgraw.ICMPReceiveReply)
	errs := make(chan error, 1)
	errs <- errors.New("intentional GetIO failure")
	return input, output, errs
}

func (t *getIOFailTransceiver) Close() error {
	t.closeCalls.Add(1)
	return nil
}

func TestSimplePingerGetIOFailureAlwaysStops(t *testing.T) {
	transceiver := &getIOFailTransceiver{}
	count := 1
	pinger := &SimplePinger{
		PingRequest: &SimplePingRequest{
			Targets: []string{"192.0.2.1"}, TotalPkts: &count, IntvMilliseconds: 1, PktTimeoutMilliseconds: 10,
			TTL: &RangeTTL{TTLs: []int{64}},
		},
		CounterStore: getIOFailTestCounterStore,
		newTransceiver: func(dst net.IPAddr, _ bool, _ *int) (pingTransceiver, error) {
			if dst.IP.String() != "192.0.2.1" {
				t.Fatalf("destination = %s", dst.IP.String())
			}
			return transceiver, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		for range pinger.Ping(ctx) {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Ping did not stop after GetIO failed")
	}
	if transceiver.closeCalls.Load() == 0 {
		t.Fatal("transceiver was not closed after GetIO failure")
	}
}
