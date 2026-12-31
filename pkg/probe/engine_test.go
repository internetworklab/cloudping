package probe

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type engineTestDriver struct {
	mu        sync.Mutex
	sent      []Request
	releases  map[string]int
	sentCh    chan Request
	responses chan Response
	errors    chan error
	closed    int
	base      time.Time
}

func newEngineTestDriver() *engineTestDriver {
	return &engineTestDriver{
		releases: make(map[string]int), sentCh: make(chan Request, 16),
		responses: make(chan Response, 16), errors: make(chan error),
		base: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func engineTestKey(request Request) string {
	return fmt.Sprintf("%s/%d", request.Protocol, request.Seq)
}

func (d *engineTestDriver) Prepare(request Request) (Prepared, error) {
	key := engineTestKey(request)
	return Prepared{
		Key: key, State: request,
		Release: func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.releases[key]++
		},
	}, nil
}

func (d *engineTestDriver) Send(_ context.Context, prepared Prepared) (time.Time, error) {
	request := prepared.State.(Request)
	d.mu.Lock()
	d.sent = append(d.sent, request)
	d.mu.Unlock()
	d.sentCh <- request
	return d.base.Add(time.Duration(request.Seq) * time.Second), nil
}

func (d *engineTestDriver) Responses() <-chan Response { return d.responses }
func (d *engineTestDriver) Errors() <-chan error       { return d.errors }
func (d *engineTestDriver) Close() error {
	d.closed++
	return nil
}

func waitEngineSend(t *testing.T, driver *engineTestDriver) Request {
	t.Helper()
	select {
	case request := <-driver.sentCh:
		return request
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for probe send")
		return Request{}
	}
}

func TestEngineSharesLifecycleAcrossProtocols(t *testing.T) {
	for _, protocol := range []Protocol{ProtocolICMP, ProtocolUDP, ProtocolTCPSYN} {
		t.Run(string(protocol), func(t *testing.T) {
			driver := newEngineTestDriver()
			var mu sync.Mutex
			var events []Event
			sends := 0
			engine := Engine{Count: 2, Timeout: 30 * time.Millisecond, EventBuffer: 16, OnSend: func(Request) { sends++ }}
			next := func(_ *Track, seq int) (Request, bool) {
				return Request{Protocol: protocol, Seq: seq, TTL: 64}, true
			}
			done := make(chan error, 1)
			go func() {
				done <- engine.Run(context.Background(), driver, next, func(event Event) error {
					mu.Lock()
					events = append(events, event)
					mu.Unlock()
					return nil
				})
			}()

			first := waitEngineSend(t, driver)
			firstResponse := Response{
				Key: engineTestKey(first), Value: "reply", ReceivedAt: driver.base.Add(time.Second + 5*time.Millisecond), LastHop: true,
			}
			driver.responses <- firstResponse
			driver.responses <- firstResponse
			second := waitEngineSend(t, driver)
			if second.Seq != 2 {
				t.Fatalf("second request sequence = %d", second.Seq)
			}

			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("engine did not finish after second timeout")
			}

			mu.Lock()
			gotEvents := append([]Event(nil), events...)
			mu.Unlock()
			if len(gotEvents) != 3 {
				t.Fatalf("events = %d, want first reply + duplicate + timeout: %+v", len(gotEvents), gotEvents)
			}
			if !gotEvents[0].First || gotEvents[1].First || len(gotEvents[1].Track.Replies) != 2 {
				t.Fatalf("duplicate lifecycle is wrong: %+v", gotEvents)
			}
			if gotEvents[2].Kind != EventTimeout || gotEvents[2].Track.Request.Seq != 2 {
				t.Fatalf("second request did not time out: %+v", gotEvents[2])
			}
			if sends != 2 || driver.closed != 1 || len(driver.sent) != 2 {
				t.Fatalf("send/close counts: sends=%d closed=%d sent=%d", sends, driver.closed, len(driver.sent))
			}
			for _, request := range []Request{first, second} {
				if got := driver.releases[engineTestKey(request)]; got != 1 {
					t.Fatalf("release count for %s = %d", engineTestKey(request), got)
				}
			}
		})
	}
}

func TestEngineDrainsFinalResponseAfterTransportClose(t *testing.T) {
	for i := 0; i < 20; i++ {
		driver := newEngineTestDriver()
		var events []Event
		engine := Engine{Count: 1, Timeout: time.Second, EventBuffer: 4}
		next := func(_ *Track, seq int) (Request, bool) {
			return Request{Protocol: ProtocolICMP, Seq: seq, TTL: 64}, true
		}
		done := make(chan error, 1)
		go func() {
			done <- engine.Run(context.Background(), driver, next, func(event Event) error {
				events = append(events, event)
				return nil
			})
		}()
		first := waitEngineSend(t, driver)
		driver.responses <- Response{Key: engineTestKey(first), Value: "final", ReceivedAt: driver.base.Add(time.Second)}
		close(driver.responses)
		close(driver.errors)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("engine did not stop after transport close")
		}
		if len(events) != 1 || events[0].Track.Replies[0].Value != "final" {
			t.Fatalf("final response was dropped: %+v", events)
		}
	}
}

func TestWaitForIntervalStopsTimerOnCancel(t *testing.T) {
	clock := newFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- waitForInterval(ctx, clock, time.Hour) }()
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("wait error = %v", err)
	}
	for _, scheduled := range clock.scheduled {
		if !scheduled.stopped {
			t.Fatal("interval timer was not stopped")
		}
	}
}
