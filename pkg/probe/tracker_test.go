package probe

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeTimer struct {
	clock *fakeClock
	id    uint64
}

func TestTrackerReturnsEarlyMatchedError(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := newFakeClock(start)
	tracker := NewTracker(context.Background(), TrackerConfig{Timeout: time.Second, EventBuffer: 2, Clock: clock})
	wantErr := errors.New("reset failed")
	if err := tracker.MarkSent(Request{Protocol: ProtocolTCPSYN, Seq: 1}, Prepared{Key: "syn"}); err != nil {
		t.Fatal(err)
	}
	if err := tracker.MarkReceived(Response{
		Key: "syn", Value: "early", ReceivedAt: start.Add(time.Millisecond),
		OnMatched: func(any) error { return wantErr },
	}); err != nil {
		t.Fatal(err)
	}
	if err := tracker.MarkSentAt("syn", start.Add(2*time.Millisecond)); !errors.Is(err, wantErr) {
		t.Fatalf("MarkSentAt error = %v, want %v", err, wantErr)
	}
	event := nextTrackEvent(t, tracker)
	if !event.First || event.Track.Replies[0].Value != "early" {
		t.Fatalf("early response order changed: %+v", event)
	}
	tracker.Close()
}

func TestTrackerFullEventBufferDoesNotDeadlockOrBlockClose(t *testing.T) {
	tracker := NewTracker(context.Background(), TrackerConfig{Timeout: time.Second, EventBuffer: 1})
	if err := tracker.MarkSent(Request{Protocol: ProtocolICMP, Seq: 1}, Prepared{Key: "one"}); err != nil {
		t.Fatal(err)
	}
	tracker.MarkSentAt("one", time.Now())
	done := make(chan error, 2)
	go func() { done <- tracker.MarkReceived(Response{Key: "one", Value: "first"}) }()
	go func() { done <- tracker.MarkReceived(Response{Key: "one", Value: "duplicate"}) }()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("response handling blocked on a full event buffer")
		}
	}
	closed := make(chan struct{})
	go func() {
		tracker.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close blocked behind a full event buffer")
	}
}

func (t fakeTimer) Stop() bool {
	return t.clock.stop(t.id)
}

type fakeScheduled struct {
	id      uint64
	at      time.Time
	fn      func()
	stopped bool
}

type fakeClock struct {
	mu        sync.Mutex
	now       time.Time
	nextID    uint64
	scheduled []*fakeScheduled
}

func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, fn func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	c.scheduled = append(c.scheduled, &fakeScheduled{id: id, at: c.now.Add(d), fn: fn})
	return fakeTimer{clock: c, id: id}
}

func (c *fakeClock) stop(id uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, scheduled := range c.scheduled {
		if scheduled.id == id && !scheduled.stopped {
			scheduled.stopped = true
			return true
		}
	}
	return false
}

func (c *fakeClock) Advance(d time.Duration) {
	target := c.Now().Add(d)
	for {
		c.mu.Lock()
		var next *fakeScheduled
		for _, scheduled := range c.scheduled {
			if scheduled.stopped || scheduled.at.After(target) {
				continue
			}
			if next == nil || scheduled.at.Before(next.at) {
				next = scheduled
			}
		}
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		c.now = next.at
		next.stopped = true
		fn := next.fn
		c.mu.Unlock()
		fn()
	}
}

func nextTrackEvent(t *testing.T, tracker *Tracker) Event {
	t.Helper()
	select {
	case event, ok := <-tracker.Events():
		if !ok {
			t.Fatal("tracker event stream closed unexpectedly")
		}
		return event
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for tracker event")
		return Event{}
	}
}

func TestTrackerRTTAndDuplicateLifecycle(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := newFakeClock(start)
	tracker := NewTracker(context.Background(), TrackerConfig{Timeout: 10 * time.Millisecond, Retention: 20 * time.Millisecond, EventBuffer: 8, Clock: clock})
	releases := 0
	request := Request{Protocol: ProtocolICMP, Seq: 1, TTL: 64, Timeout: 10 * time.Millisecond}
	if err := tracker.MarkSent(request, Prepared{Key: "one", Release: func() { releases++ }}); err != nil {
		t.Fatal(err)
	}
	tracker.MarkSentAt("one", start)
	clock.Advance(2 * time.Millisecond)
	if err := tracker.MarkReceived(Response{Key: "one", Value: "reply", ReceivedAt: clock.Now(), LastHop: true}); err != nil {
		t.Fatal(err)
	}
	event := nextTrackEvent(t, tracker)
	if !event.First || event.Kind != EventReceived || len(event.Track.Replies) != 1 {
		t.Fatalf("unexpected first event: %+v", event)
	}
	if got := event.Track.Replies[0].RTT; got != 2*time.Millisecond {
		t.Fatalf("RTT = %s", got)
	}
	if tracker.Resolved() != 1 || tracker.Pending() != 0 || releases != 1 {
		t.Fatalf("unexpected resolution state: resolved=%d pending=%d releases=%d", tracker.Resolved(), tracker.Pending(), releases)
	}

	clock.Advance(10 * time.Millisecond)
	select {
	case event := <-tracker.Events():
		t.Fatalf("stopped timeout fired: %+v", event)
	default:
	}
	if err := tracker.MarkReceived(Response{Key: "one", Value: "duplicate", ReceivedAt: clock.Now()}); err != nil {
		t.Fatal(err)
	}
	event = nextTrackEvent(t, tracker)
	if event.First || len(event.Track.Replies) != 2 || tracker.Resolved() != 1 || releases != 1 {
		t.Fatalf("duplicate changed resolution: %+v", event)
	}

	clock.Advance(25 * time.Millisecond)
	if err := tracker.MarkReceived(Response{Key: "one", Value: "late"}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-tracker.Events():
		t.Fatalf("retained entry was not cleaned: %+v", event)
	default:
	}
	tracker.Close()
	if _, open := <-tracker.Events(); open {
		t.Fatal("tracker event stream remained open")
	}
}

func TestTrackerTimeoutReleasesResources(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := newFakeClock(start)
	tracker := NewTracker(context.Background(), TrackerConfig{Timeout: 10 * time.Millisecond, EventBuffer: 1, Clock: clock})
	releases := 0
	if err := tracker.MarkSent(Request{Protocol: ProtocolTCPSYN, Seq: 1}, Prepared{Key: "syn", Release: func() { releases++ }}); err != nil {
		t.Fatal(err)
	}
	tracker.MarkSentAt("syn", start)
	clock.Advance(11 * time.Millisecond)
	event := nextTrackEvent(t, tracker)
	if !event.First || event.Kind != EventTimeout || !event.Track.TimedOut {
		t.Fatalf("unexpected timeout: %+v", event)
	}
	if releases != 1 || tracker.Resolved() != 1 || tracker.Pending() != 0 {
		t.Fatalf("timeout did not settle request: releases=%d resolved=%d pending=%d", releases, tracker.Resolved(), tracker.Pending())
	}
	tracker.Close()
}

func TestTrackerWaitsForWireTimestampBeforeTimingOut(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := newFakeClock(start)
	tracker := NewTracker(context.Background(), TrackerConfig{Timeout: 10 * time.Millisecond, EventBuffer: 4, Clock: clock})
	releases := 0
	if err := tracker.MarkSent(Request{Protocol: ProtocolUDP, Seq: 1, Timeout: 10 * time.Millisecond}, Prepared{Key: "udp", Release: func() { releases++ }}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(20 * time.Millisecond)
	select {
	case event := <-tracker.Events():
		t.Fatalf("timeout started before wire send: %+v", event)
	default:
	}
	receivedAt := start.Add(6 * time.Millisecond)
	if err := tracker.MarkReceived(Response{Key: "udp", Value: "reply", ReceivedAt: receivedAt}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-tracker.Events():
		t.Fatalf("early reply escaped before wire timestamp: %+v", event)
	default:
	}
	tracker.MarkSentAt("udp", start.Add(5*time.Millisecond))
	event := nextTrackEvent(t, tracker)
	if !event.First || len(event.Track.Replies) != 1 || event.Track.Replies[0].RTT != time.Millisecond {
		t.Fatalf("wire-time RTT is wrong: %+v", event)
	}
	if releases != 1 {
		t.Fatalf("release calls = %d", releases)
	}
	tracker.Close()
}
