package probe

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var ErrTrackerClosed = errors.New("probe tracker is closed")

// TrackerConfig controls timeout, duplicate retention and event delivery.
type TrackerConfig struct {
	Timeout     time.Duration
	Retention   time.Duration
	EventBuffer int
	Clock       Clock
}

type trackedProbe struct {
	id       uint64
	track    Track
	prepared Prepared
	timeout  time.Duration
	timer    Timer
	cleanup  Timer
	resolved bool
	early    []Response
}

// Tracker owns request correlation, RTT, timeout and duplicate handling for all
// protocols. Its methods are safe for concurrent packet receivers and timers.
type Tracker struct {
	mu        sync.Mutex
	processMu sync.Mutex
	entries   map[string]*trackedProbe
	nextID    uint64
	resolved  int
	timeout   time.Duration
	retention time.Duration
	clock     Clock
	ctx       context.Context
	cancel    context.CancelFunc
	events    chan Event
	queueMu   sync.Mutex
	queue     []Event
	ready     chan struct{}
	closedQ   bool
	sending   bool
	done      chan struct{}
	closed    bool
	closeOnce sync.Once
}

func NewTracker(ctx context.Context, config TrackerConfig) *Tracker {
	if ctx == nil {
		ctx = context.Background()
	}
	trackerCtx, cancel := context.WithCancel(ctx)
	timeout := config.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	retention := config.Retention
	if retention <= 0 {
		retention = timeout
	}
	buffer := config.EventBuffer
	if buffer < 1 {
		buffer = 1
	}
	t := &Tracker{
		entries:   make(map[string]*trackedProbe),
		timeout:   timeout,
		retention: retention,
		clock:     clockOrReal(config.Clock),
		ctx:       trackerCtx,
		cancel:    cancel,
		events:    make(chan Event, buffer),
		ready:     make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
	go t.dispatch()
	go func() {
		<-trackerCtx.Done()
		t.Close()
	}()
	return t
}

func cloneRequest(request Request) Request {
	clone := request
	clone.Data = append([]byte(nil), request.Data...)
	if request.PMTU != nil {
		value := *request.PMTU
		clone.PMTU = &value
	}
	return clone
}

func cloneTrack(track Track) Track {
	clone := track
	clone.Request = cloneRequest(track.Request)
	clone.Replies = append([]Reply(nil), track.Replies...)
	return clone
}

func (t *Tracker) emit(event Event) {
	t.queueMu.Lock()
	defer t.queueMu.Unlock()
	if t.closedQ {
		return
	}
	t.queue = append(t.queue, event)
	select {
	case t.ready <- struct{}{}:
	default:
	}
}

// dispatch delivers events in FIFO order without ever blocking the state
// machine. Cancellation always releases an in-flight send to the bounded
// consumer channel.
func (t *Tracker) dispatch() {
	defer close(t.done)
	defer close(t.events)
	for {
		t.queueMu.Lock()
		if len(t.queue) > 0 {
			event := t.queue[0]
			t.queue = t.queue[1:]
			t.sending = true
			t.queueMu.Unlock()
			select {
			case t.events <- event:
			case <-t.ctx.Done():
				return
			}
			t.queueMu.Lock()
			t.sending = false
			t.queueMu.Unlock()
			continue
		}
		if t.closedQ {
			t.queueMu.Unlock()
			return
		}
		t.queueMu.Unlock()
		select {
		case <-t.ready:
		case <-t.ctx.Done():
			return
		}
	}
}

// MarkSent registers a prepared request before the driver transmits it.
func (t *Tracker) MarkSent(request Request, prepared Prepared) error {
	if prepared.Key == "" {
		return fmt.Errorf("probe correlation key is required")
	}
	timeout := request.Timeout
	if timeout <= 0 {
		timeout = t.timeout
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return ErrTrackerClosed
	}
	if _, exists := t.entries[prepared.Key]; exists {
		t.mu.Unlock()
		return fmt.Errorf("duplicate probe correlation key %q", prepared.Key)
	}
	t.nextID++
	entry := &trackedProbe{
		id: t.nextID,
		track: Track{
			Key: prepared.Key, Request: cloneRequest(request), State: prepared.State,
		},
		prepared: prepared,
		timeout:  timeout,
	}
	t.entries[prepared.Key] = entry
	t.mu.Unlock()
	return nil
}

// MarkSentAt records the driver's actual wire-send timestamp and starts the
// timeout clock. Responses racing ahead of it are held until this point so RTT
// never includes queueing or rate-limit waits.
func (t *Tracker) MarkSentAt(key string, sentAt time.Time) error {
	if sentAt.IsZero() {
		return nil
	}
	t.processMu.Lock()
	defer t.processMu.Unlock()
	t.mu.Lock()
	var early []Response
	if entry := t.entries[key]; entry != nil && entry.track.SentAt.IsZero() {
		entry.track.SentAt = sentAt
		early = entry.early
		entry.early = nil
	}
	t.mu.Unlock()
	var firstErr error
	for _, response := range early {
		if err := t.markReceived(response); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	t.mu.Lock()
	if entry := t.entries[key]; entry != nil && !entry.resolved && entry.timer == nil {
		entry.timer = t.clock.AfterFunc(entry.timeout, func() { t.expire(key, entry.id) })
	}
	t.mu.Unlock()
	return firstErr
}

func (t *Tracker) scheduleCleanupLocked(entry *trackedProbe) {
	retention := t.retention
	if entry.timeout > retention {
		retention = entry.timeout
	}
	entry.cleanup = t.clock.AfterFunc(retention, func() {
		t.mu.Lock()
		if current := t.entries[entry.track.Key]; current != nil && current.id == entry.id {
			delete(t.entries, entry.track.Key)
		}
		t.mu.Unlock()
	})
}

// MarkReceived correlates a response and emits a snapshot. Unknown and late
// keys are ignored; duplicate replies are emitted without resolving twice.
func (t *Tracker) MarkReceived(response Response) error {
	t.processMu.Lock()
	defer t.processMu.Unlock()
	return t.markReceived(response)
}

func (t *Tracker) markReceived(response Response) error {
	now := response.ReceivedAt
	if now.IsZero() {
		now = t.clock.Now()
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return ErrTrackerClosed
	}
	entry := t.entries[response.Key]
	if entry == nil {
		t.mu.Unlock()
		return nil
	}
	if entry.track.SentAt.IsZero() {
		entry.early = append(entry.early, response)
		t.mu.Unlock()
		return nil
	}
	rtt := now.Sub(entry.track.SentAt)
	if rtt < 0 {
		rtt = 0
	}
	entry.track.Replies = append(entry.track.Replies, Reply{
		Value: response.Value, ReceivedAt: now, RTT: rtt, Peer: response.Peer,
		LastHop: response.LastHop, PMTU: response.PMTU,
	})
	first := !entry.resolved
	var onMatched func(any) error
	var release func()
	if first {
		entry.resolved = true
		t.resolved++
		if entry.timer != nil {
			entry.timer.Stop()
			entry.timer = nil
		}
		t.scheduleCleanupLocked(entry)
		onMatched = response.OnMatched
		release = entry.prepared.Release
		entry.prepared.Release = nil
	}
	event := Event{Kind: EventReceived, Track: cloneTrack(entry.track), First: first}
	t.mu.Unlock()

	var actionErr error
	if onMatched != nil {
		actionErr = onMatched(entry.prepared.State)
	}
	if release != nil {
		release()
	}
	t.emit(event)
	return actionErr
}

func (t *Tracker) expire(key string, id uint64) {
	t.processMu.Lock()
	defer t.processMu.Unlock()
	t.mu.Lock()
	entry := t.entries[key]
	if t.closed || entry == nil || entry.id != id || entry.resolved {
		t.mu.Unlock()
		return
	}
	entry.resolved = true
	entry.track.TimedOut = true
	t.resolved++
	entry.timer = nil
	t.scheduleCleanupLocked(entry)
	release := entry.prepared.Release
	entry.prepared.Release = nil
	event := Event{Kind: EventTimeout, Track: cloneTrack(entry.track), First: true}
	t.mu.Unlock()

	if release != nil {
		release()
	}
	t.emit(event)
}

// Cancel abandons a request whose transmission failed.
func (t *Tracker) Cancel(key string) {
	t.processMu.Lock()
	defer t.processMu.Unlock()
	t.mu.Lock()
	entry := t.entries[key]
	var release func()
	if entry != nil {
		delete(t.entries, key)
		if entry.timer != nil {
			entry.timer.Stop()
		}
		if entry.cleanup != nil {
			entry.cleanup.Stop()
		}
		release = entry.prepared.Release
		entry.prepared.Release = nil
	}
	t.mu.Unlock()
	if release != nil {
		release()
	}
}

// Pending returns the number of unresolved requests.
func (t *Tracker) Pending() int {
	t.processMu.Lock()
	defer t.processMu.Unlock()
	t.mu.Lock()
	count := 0
	for _, entry := range t.entries {
		if !entry.resolved {
			count++
		}
	}
	t.mu.Unlock()
	t.queueMu.Lock()
	defer t.queueMu.Unlock()
	if len(t.queue) > 0 || t.sending || len(t.events) > 0 {
		count++
	}
	return count
}

// Resolved returns the number of requests resolved by a reply or timeout.
func (t *Tracker) Resolved() int {
	t.processMu.Lock()
	defer t.processMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.resolved
}

func (t *Tracker) Events() <-chan Event { return t.events }

// Close stops timers, releases all resources and closes the event stream. It is
// safe to call more than once.
func (t *Tracker) Close() {
	t.processMu.Lock()
	defer t.processMu.Unlock()
	t.closeOnce.Do(func() {
		t.queueMu.Lock()
		t.closedQ = true
		t.queueMu.Unlock()
		t.cancel()
		t.mu.Lock()
		t.closed = true
		entries := make([]*trackedProbe, 0, len(t.entries))
		for key, entry := range t.entries {
			delete(t.entries, key)
			entries = append(entries, entry)
			if entry.timer != nil {
				entry.timer.Stop()
			}
			if entry.cleanup != nil {
				entry.cleanup.Stop()
			}
		}
		t.mu.Unlock()

		for _, entry := range entries {
			if entry.prepared.Release != nil {
				entry.prepared.Release()
			}
		}
		<-t.done
	})
}
