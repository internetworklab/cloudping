package rawtransport

import (
	"context"
	"fmt"

	"github.com/internetworklab/cloudping/pkg/ratelimit"
)

type sendGate struct {
	input  chan<- interface{}
	output <-chan interface{}
}

func newSendGate(ctx context.Context, limiter ratelimit.RateLimiter) *sendGate {
	if limiter == nil {
		return nil
	}
	input, output := limiter.GetIO(ctx)
	return &sendGate{input: input, output: output}
}

func (g *sendGate) wait(ctx context.Context, value interface{}) error {
	if g == nil {
		return nil
	}
	select {
	case g.input <- value:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case _, ok := <-g.output:
		if !ok {
			return fmt.Errorf("rate limiter closed")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *sendGate) close() {
	if g != nil {
		close(g.input)
	}
}
