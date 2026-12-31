package probe

import (
	"context"
	"fmt"
	"time"
)

// Engine serializes probe scheduling for one target. Multiple targets still run
// in independent Engines, while all protocols share this lifecycle.
type Engine struct {
	Count        int
	InitialDelay time.Duration
	Interval     time.Duration
	Timeout      time.Duration
	EventBuffer  int
	Clock        Clock
	OnSend       func(Request)
}

func waitForInterval(ctx context.Context, clock Clock, interval time.Duration) error {
	if interval <= 0 {
		return nil
	}
	fired := make(chan struct{})
	timer := clock.AfterFunc(interval, func() { close(fired) })
	select {
	case <-fired:
		return nil
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	}
}

// Run drives requests until Count unique probes resolve, NextRequest stops, a
// driver fails, or ctx is cancelled. Duplicate replies are emitted but never
// advance the schedule or completion count.
func (e Engine) Run(ctx context.Context, driver Driver, next NextRequest, emit func(Event) error) error {
	if driver == nil {
		return fmt.Errorf("probe driver is required")
	}
	if next == nil {
		return fmt.Errorf("probe request planner is required")
	}
	if emit == nil {
		return fmt.Errorf("probe event consumer is required")
	}
	clock := clockOrReal(e.Clock)
	tracker := NewTracker(ctx, TrackerConfig{Timeout: e.Timeout, EventBuffer: e.EventBuffer, Clock: clock})
	defer tracker.Close()
	defer driver.Close()

	count := e.Count
	if count == 0 {
		count = 1
	}
	responses := driver.Responses()
	errors := driver.Errors()

	send := func(request Request) error {
		prepared, err := driver.Prepare(request)
		if err != nil {
			return fmt.Errorf("prepare probe %d: %w", request.Seq, err)
		}
		if err := tracker.MarkSent(request, prepared); err != nil {
			if prepared.Release != nil {
				prepared.Release()
			}
			return fmt.Errorf("track probe %d: %w", request.Seq, err)
		}
		timeout := request.Timeout
		if timeout <= 0 {
			timeout = e.Timeout
		}
		if timeout <= 0 {
			timeout = 3 * time.Second
		}
		sendCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		sentAt, err := driver.Send(sendCtx, prepared)
		if err != nil {
			tracker.Cancel(prepared.Key)
			return fmt.Errorf("send probe %d: %w", request.Seq, err)
		}
		if sentAt.IsZero() {
			tracker.Cancel(prepared.Key)
			return fmt.Errorf("send probe %d: driver returned an empty wire timestamp", request.Seq)
		}
		if err := tracker.MarkSentAt(prepared.Key, sentAt); err != nil {
			return fmt.Errorf("handle early probe response for probe %d: %w", request.Seq, err)
		}
		if e.OnSend != nil {
			e.OnSend(request)
		}
		return nil
	}

	seq := 1
	request, ok := next(nil, seq)
	if !ok {
		return nil
	}
	if err := waitForInterval(ctx, clock, e.InitialDelay); err != nil {
		return err
	}
	if err := send(request); err != nil {
		return err
	}
	drain := func() error {
		for {
			if tracker.Pending() == 0 {
				select {
				case event, open := <-tracker.Events():
					if !open {
						return nil
					}
					if err := emit(event); err != nil {
						return fmt.Errorf("emit probe event: %w", err)
					}
					continue
				default:
					return nil
				}
			}
			event, open := <-tracker.Events()
			if !open {
				return nil
			}
			if err := emit(event); err != nil {
				return fmt.Errorf("emit probe event: %w", err)
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case response, open := <-responses:
			if !open {
				responses = nil
				if errors == nil {
					return drain()
				}
				continue
			}
			if err := tracker.MarkReceived(response); err != nil {
				return fmt.Errorf("handle probe response: %w", err)
			}
		case err, open := <-errors:
			if !open {
				errors = nil
				if responses == nil {
					return drain()
				}
				continue
			}
			if err != nil {
				return fmt.Errorf("probe transport: %w", err)
			}
		case event, open := <-tracker.Events():
			if !open {
				return nil
			}
			if err := emit(event); err != nil {
				return fmt.Errorf("emit probe event: %w", err)
			}
			if !event.First {
				continue
			}
			if count > 0 && tracker.Resolved() >= count {
				return nil
			}
			seq++
			request, ok = next(&event.Track, seq)
			if !ok {
				return nil
			}
			if err := waitForInterval(ctx, clock, e.Interval); err != nil {
				return err
			}
			if err := send(request); err != nil {
				return err
			}
		}
	}
}
