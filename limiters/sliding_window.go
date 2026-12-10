package limiters

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

// SlidingWindowLimiter allows roughly MaxCount requests per key in any
// period of length Window, using the sliding window counter algorithm: the
// previous fixed window's count is weighted by how much of it still overlaps
// the sliding window (see store.SlidingWindowStore). Unlike
// FixedWindowLimiter it does not let a client send 2*MaxCount requests around
// a window boundary. Denied requests are not counted. It is safe for
// concurrent use.
//
// Its Results report:
//   - Remaining: max(0, MaxCount - floor(E)), where E is the estimate after
//     this request (store.SlidingResult.Estimate). A further request is
//     allowed while E+j < MaxCount, so this is exactly the number of further
//     requests that would be allowed at this instant; e.g. with MaxCount 10
//     and E = 8.5, two more fit (at 8.5 and 9.5). It is 0 when denied.
//   - RetryAfter: when denied, the exact time until the estimate drops below
//     MaxCount; otherwise 0.
//   - ResetAfter: the time until neither counter contributes to the estimate:
//     the rest of the current window plus one full window if the current
//     window has requests; otherwise the rest of the current window if the
//     previous one had requests; otherwise 0.
type SlidingWindowLimiter struct {
	limit  int
	window time.Duration
	store  store.SlidingWindowStore
}

// NewSlidingWindowLimiter returns a limiter for cfg. cfg.Store must implement
// store.SlidingWindowStore; if nil, a new store.InMemoryStore is used. It
// returns an error wrapping ErrInvalidWindow, ErrInvalidLimit or
// ErrUnsupportedStore if cfg is invalid.
func NewSlidingWindowLimiter(cfg config.Config) (*SlidingWindowLimiter, error) {
	if err := validate(cfg); err != nil {
		return nil, err
	}
	var s store.SlidingWindowStore
	if cfg.Store == nil {
		s = store.NewInMemoryStore()
	} else {
		var ok bool
		if s, ok = cfg.Store.(store.SlidingWindowStore); !ok {
			return nil, fmt.Errorf("%w: %T does not implement store.SlidingWindowStore", ErrUnsupportedStore, cfg.Store)
		}
	}
	return &SlidingWindowLimiter{limit: cfg.MaxCount, window: cfg.Window, store: s}, nil
}

// Take implements Limiter.
func (l *SlidingWindowLimiter) Take(ctx context.Context, key string) (Result, error) {
	sr, err := l.store.TakeSliding(ctx, key, l.window, l.limit)
	if err != nil {
		return Result{Limit: l.limit}, err
	}
	res := Result{
		Allowed:    sr.Allowed,
		Limit:      l.limit,
		ResetAfter: sr.ResetAfter,
	}
	if sr.Allowed {
		res.Remaining = max(0, l.limit-int(math.Floor(sr.Estimate)))
	} else {
		res.RetryAfter = sr.RetryAfter
	}
	return res, nil
}

// Allow implements Limiter.
func (l *SlidingWindowLimiter) Allow(ctx context.Context, key string) bool {
	res, err := l.Take(ctx, key)
	return err == nil && res.Allowed
}

// Reset implements Limiter.
func (l *SlidingWindowLimiter) Reset(ctx context.Context, key string) error {
	return l.store.Reset(ctx, key)
}

// Close implements Limiter.
func (l *SlidingWindowLimiter) Close() error {
	return l.store.Close()
}
