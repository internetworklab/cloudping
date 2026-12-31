package ipinfo

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type IPInfoRequestStats struct {
	IP         string
	CacheHit   bool
	HasError   bool
	DurationMs float64
}

type RequestLoggerHook func(ctx context.Context, stats IPInfoRequestStats)

type cacheEntry struct {
	value     *BasicIPInfo
	expiresAt time.Time
}

type CacheIPInfoProvider struct {
	Upstream      GeneralIPInfoAdapter
	maxExpireTime time.Duration
	hook          RequestLoggerHook

	mu      sync.RWMutex
	entries map[string]cacheEntry
	runOnce sync.Once
	queries singleflight.Group
}

func WithCache(ctx context.Context, upstream GeneralIPInfoAdapter, maxExpireTime time.Duration, hook RequestLoggerHook) GeneralIPInfoAdapter {
	provider := NewCacheIPInfoProvider(upstream, maxExpireTime, hook)
	provider.Run(ctx)
	return provider
}

func NewCacheIPInfoProvider(upstream GeneralIPInfoAdapter, maxExpireTime time.Duration, hook RequestLoggerHook) *CacheIPInfoProvider {
	if hook == nil {
		hook = func(context.Context, IPInfoRequestStats) {}
	}
	return &CacheIPInfoProvider{
		Upstream: upstream, maxExpireTime: maxExpireTime, hook: hook, entries: make(map[string]cacheEntry),
	}
}

// Run starts lazy-expiry maintenance once. Cache reads remain safe and correct
// without this goroutine because expiration is also checked on every lookup.
func (provider *CacheIPInfoProvider) Run(ctx context.Context) {
	provider.runOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					provider.mu.Lock()
					for key, entry := range provider.entries {
						if !entry.expiresAt.After(now) {
							delete(provider.entries, key)
						}
					}
					provider.mu.Unlock()
				}
			}
		}()
	})
}

func (provider *CacheIPInfoProvider) GetName() string {
	return provider.Upstream.GetName()
}

func cloneCachedInfo(info *BasicIPInfo) *BasicIPInfo {
	if info == nil {
		return nil
	}
	cloned := *info
	if info.Country != nil {
		value := *info.Country
		cloned.Country = &value
	}
	if info.Region != nil {
		value := *info.Region
		cloned.Region = &value
	}
	if info.City != nil {
		value := *info.City
		cloned.City = &value
	}
	if info.ISO3166Alpha2 != nil {
		value := *info.ISO3166Alpha2
		cloned.ISO3166Alpha2 = &value
	}
	if info.Exact != nil {
		value := *info.Exact
		cloned.Exact = &value
	}
	cloned.RDNS = append([]string(nil), info.RDNS...)
	return &cloned
}

func (provider *CacheIPInfoProvider) cached(ip string, now time.Time) (*BasicIPInfo, bool) {
	provider.mu.RLock()
	entry, found := provider.entries[ip]
	provider.mu.RUnlock()
	if !found {
		return nil, false
	}
	if !entry.expiresAt.After(now) {
		provider.mu.Lock()
		if current, ok := provider.entries[ip]; ok && !current.expiresAt.After(now) {
			delete(provider.entries, ip)
		}
		provider.mu.Unlock()
		return nil, false
	}
	return cloneCachedInfo(entry.value), true
}

func (provider *CacheIPInfoProvider) GetIPInfo(ctx context.Context, ip string) (*BasicIPInfo, error) {
	startedAt := time.Now()
	stats := IPInfoRequestStats{IP: ip}
	defer func() {
		stats.DurationMs = float64(time.Since(startedAt)) / float64(time.Millisecond)
		provider.hook(ctx, stats)
	}()
	if provider.maxExpireTime > 0 {
		if cached, ok := provider.cached(ip, time.Now()); ok {
			stats.CacheHit = true
			return cached, nil
		}
	}
	result, err, shared := provider.queries.Do(ip, func() (any, error) {
		if provider.maxExpireTime > 0 {
			if cached, ok := provider.cached(ip, time.Now()); ok {
				stats.CacheHit = true
				return cached, nil
			}
		}
		if err := ctx.Err(); err != nil {
			stats.HasError = true
			return nil, err
		}
		result, err := provider.Upstream.GetIPInfo(ctx, ip)
		if err != nil {
			stats.HasError = true
			return nil, err
		}
		if result == nil {
			return nil, nil
		}
		if provider.maxExpireTime > 0 {
			provider.mu.Lock()
			provider.entries[ip] = cacheEntry{value: cloneCachedInfo(result), expiresAt: time.Now().Add(provider.maxExpireTime)}
			provider.mu.Unlock()
		}
		return result, nil
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}
	if shared {
		stats.CacheHit = true
	}
	// singleflight deduplicates upstream work, not ownership of the mutable result.
	return cloneCachedInfo(result.(*BasicIPInfo)), nil
}
