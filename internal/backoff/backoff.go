package backoff

import (
	"context"
	"math/rand/v2"
	"time"
)

type Policy struct {
	Base time.Duration
	Cap  time.Duration
}

// Delay returns a full-jitter delay for the given zero-based retry number.
func (p Policy) Delay(retry int, u float64) time.Duration {
	d := p.Base
	for i := 0; i < retry && d < p.Cap; i++ {
		d *= 2
	}
	d = min(d, p.Cap)
	return time.Duration(u * float64(d))
}

// Retry calls fn until it reports done, ctx ends, or the deadline passes.
func Retry(ctx context.Context, p Policy, giveUp time.Duration, fn func(ctx context.Context) (bool, error)) error {
	if giveUp > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, giveUp)
		defer cancel()
	}
	var lastErr error
	for retry := 0; ; retry++ {
		done, err := fn(ctx)
		if done {
			return err
		}
		lastErr = err
		t := time.NewTimer(p.Delay(retry, rand.Float64())) // #nosec G404 -- jitter, not security
		select {
		case <-ctx.Done():
			t.Stop()
			if lastErr != nil {
				return lastErr
			}
			return ctx.Err()
		case <-t.C:
		}
	}
}
