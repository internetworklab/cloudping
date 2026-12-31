package probe

import "time"

// Timer is the subset of time.Timer used by Tracker.
type Timer interface {
	Stop() bool
}

// Clock permits deterministic Tracker and Engine tests.
type Clock interface {
	Now() time.Time
	AfterFunc(time.Duration, func()) Timer
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) AfterFunc(d time.Duration, fn func()) Timer {
	return time.AfterFunc(d, fn)
}

func clockOrReal(clock Clock) Clock {
	if clock == nil {
		return realClock{}
	}
	return clock
}
