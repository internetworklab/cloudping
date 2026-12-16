package ipinfo

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countingAdapter struct {
	calls atomic.Int64
	info  *BasicIPInfo
}

func (adapter *countingAdapter) GetName() string { return "counting" }
func (adapter *countingAdapter) GetIPInfo(ctx context.Context, _ string) (*BasicIPInfo, error) {
	adapter.calls.Add(1)
	return adapter.info, nil
}

func TestCacheIsConcurrentAndReturnsIndependentValues(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	city := "Vienna"
	upstream := &countingAdapter{info: &BasicIPInfo{ISP: "shared", City: &city, Exact: &ExactLocation{Latitude: 1, Longitude: 2}}}
	cache := WithCache(ctx, upstream, time.Minute, nil)
	const readers = 64
	var wait sync.WaitGroup
	for index := 0; index < readers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := cache.GetIPInfo(ctx, "192.0.2.1")
			if err != nil || result == nil || result.ISP != "shared" {
				t.Errorf("concurrent cache result = %+v, %v", result, err)
			}
		}()
	}
	wait.Wait()
	first, err := cache.GetIPInfo(ctx, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	first.ISP = "mutated"
	*first.City = "mutated"
	first.Exact.Latitude = 99
	second, err := cache.GetIPInfo(ctx, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if second.ISP != "shared" || *second.City != "Vienna" || second.Exact.Latitude != 1 {
		t.Fatalf("caller mutated shared cache state: %+v", second)
	}
	if upstream.calls.Load() != 1 {
		t.Fatalf("sequential cache hits reached upstream %d times", upstream.calls.Load())
	}
}

func TestCacheExpiresEntries(t *testing.T) {
	upstream := &countingAdapter{info: &BasicIPInfo{ISP: "short"}}
	cache := NewCacheIPInfoProvider(upstream, 10*time.Millisecond, nil)
	if _, err := cache.GetIPInfo(context.Background(), "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := cache.GetIPInfo(context.Background(), "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if upstream.calls.Load() != 2 {
		t.Fatalf("expired entry was not refreshed: %d", upstream.calls.Load())
	}
}
