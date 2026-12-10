package limiters

import (
	"context"
	"fmt"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

// FixedWindowLimiter allows up to MaxCount requests per key in each fixed
// window of length Window. Where a window starts depends on the store; the
// in-memory store starts a key's window at its first request. Every request
// is counted, including denied ones. It is safe for concurrent use.
//
// Its Results report:
//   - Remaining: max(0, MaxCount - count), where count is the number of
//     requests in the current window including this one.
//   - ResetAfter: the time left in the current window.
//   - RetryAfter: when denied, the same as ResetAfter; otherwise 0.
type FixedWindowLimiter struct {
	limit  int
	window time.Duration
	store  store.FixedWindowStore
}

// NewFixedWindowLimiter returns a limiter for cfg. cfg.Store must implement
// store.FixedWindowStore; if nil, a new store.InMemoryStore is used. It
// returns an error wrapping ErrInvalidWindow, ErrInvalidLimit or
// ErrUnsupportedStore if cfg is invalid.
func NewFixedWindowLimiter(cfg config.Config) (*FixedWindowLimiter, error) {
	if err := validate(cfg); err != nil {
		return nil, err
	}
	var s store.FixedWindowStore
	if cfg.Store == nil {
		s = store.NewInMemoryStore()
	} else {
		var ok bool
		if s, ok = cfg.Store.(store.FixedWindowStore); !ok {
			return nil, fmt.Errorf("%w: %T does not implement store.FixedWindowStore", ErrUnsupportedStore, cfg.Store)
		}
	}
	return &FixedWindowLimiter{limit: cfg.MaxCount, window: cfg.Window, store: s}, nil
}

// Take implements Limiter.
func (l *FixedWindowLimiter) Take(ctx context.Context, key string) (Result, error) {
	count, resetAfter, err := l.store.Increment(ctx, key, l.window)
	if err != nil {
		return Result{Limit: l.limit}, err
	}
	res := Result{
		Allowed:    count <= l.limit,
		Limit:      l.limit,
		Remaining:  max(0, l.limit-count),
		ResetAfter: resetAfter,
	}
	if !res.Allowed {
		res.RetryAfter = resetAfter
	}
	return res, nil
}

// Allow implements Limiter.
func (l *FixedWindowLimiter) Allow(ctx context.Context, key string) bool {
	res, err := l.Take(ctx, key)
	return err == nil && res.Allowed
}

// Reset implements Limiter.
func (l *FixedWindowLimiter) Reset(ctx context.Context, key string) error {
	return l.store.Reset(ctx, key)
}

// Close implements Limiter.
func (l *FixedWindowLimiter) Close() error {
	return l.store.Close()
}
