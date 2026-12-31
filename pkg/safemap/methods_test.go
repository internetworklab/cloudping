package safemap

import (
	"errors"
	"testing"
)

func TestOperationsAfterCloseAreSafe(t *testing.T) {
	sm := NewSafeMap()
	sm.Set("key", "value")
	sm.Close()
	sm.Close()
	if err, _ := sm.Get("key", func(interface{}) error { return nil }); !errors.Is(err, ErrMapClosed) {
		t.Fatalf("Get after Close error = %v", err)
	}
	if err := sm.Walk(func(string, interface{}) (bool, error) { return true, nil }); !errors.Is(err, ErrMapClosed) {
		t.Fatalf("Walk after Close error = %v", err)
	}
	if got := sm.Dump(nil); got != nil {
		t.Fatalf("Dump after Close = %v", got)
	}
	if got := sm.Len(); got != 0 {
		t.Fatalf("Len after Close = %d", got)
	}
	sm.Set("key", "new")
	sm.Delete("key")
}

func TestCloseDuringOperationsDoesNotPanic(t *testing.T) {
	sm := NewSafeMap()
	for index := 0; index < 100; index++ {
		sm.Set("key", "value")
		go sm.Close()
		sm.Dump(nil)
	}
	sm.Close()
}
