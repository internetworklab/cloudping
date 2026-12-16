package pinger

import (
	"context"
	"errors"
	"sync"

	pkgdnsprobe "github.com/internetworklab/cloudping/pkg/dnsprobe"
	pkgratelimit "github.com/internetworklab/cloudping/pkg/ratelimit"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type DNSPinger struct {
	Requests    []pkgdnsprobe.LookupParameter
	RateLimiter pkgratelimit.RateLimiter
}

func (dp *DNSPinger) Ping(ctx context.Context) <-chan PingEvent {
	evChan := make(chan PingEvent)
	go func() {
		defer close(evChan)
		certPool, err := pkgutils.LoadSystemCAPool()
		if err != nil {
			evChan <- PingEvent{Error: errors.New("can't load system CA store")}
			return
		}

		wg := &sync.WaitGroup{}
		defer wg.Wait()

		for request := range pkgratelimit.GetThrottledRequests(ctx, dp.Requests, dp.RateLimiter) {
			wg.Add(1)
			go func(req pkgdnsprobe.LookupParameter) {
				defer wg.Done()
				queryResult, err := pkgdnsprobe.LookupDNS(ctx, req, certPool)
				if err != nil {
					evChan <- PingEvent{Error: err}
					return
				}
				queryResult, err = queryResult.PreStringify()
				if err != nil {
					evChan <- PingEvent{Error: err}
					return
				}
				evChan <- PingEvent{Data: queryResult}
			}(request)
		}
	}()
	return evChan
}
