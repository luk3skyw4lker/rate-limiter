// Package limiters provides the fixed window and sliding window rate
// limiting algorithms. Both implement Limiter and report a Result.
package limiters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
)

// Errors returned by NewFixedWindowLimiter and NewSlidingWindowLimiter. They
// are wrapped with details, so test for them with errors.Is.
var (
	// ErrInvalidWindow means Config.Window is not positive.
	ErrInvalidWindow = errors.New("limiters: window must be positive")
	// ErrInvalidLimit means Config.MaxCount is negative.
	ErrInvalidLimit = errors.New("limiters: limit must not be negative")
	// ErrUnsupportedStore means Config.Store does not implement the store
	// interface the algorithm needs (store.FixedWindowStore or
	// store.SlidingWindowStore).
	ErrUnsupportedStore = errors.New("limiters: store does not support this algorithm")
)

// Result is the outcome of Limiter.Take.
type Result struct {
	// Allowed reports whether the request is within the limit.
	Allowed bool
	// Limit is the configured MaxCount.
	Limit int
	// Remaining is how many more requests from the same key would be allowed
	// right now, after this one. It is never negative and is 0 whenever the
	// request was denied.
	Remaining int
	// RetryAfter is, when the request was denied, how long the client must
	// wait before a request would be allowed, assuming it sends nothing in
	// between. It is 0 when the request was allowed.
	RetryAfter time.Duration
	// ResetAfter is how long until the key's usage fully resets (as if it
	// had never sent a request), assuming it sends nothing more.
	ResetAfter time.Duration
}

// Limiter is a rate limiter keyed by an arbitrary string, such as a client IP
// or API key. Implementations are safe for concurrent use.
type Limiter interface {
	// Take records a request for key, unless the algorithm does not count
	// denied requests, and reports the outcome. If the store fails, it
	// returns the error and a Result whose Allowed is false.
	Take(ctx context.Context, key string) (Result, error)
	// Allow is like Take but reports only whether the request is allowed. It
	// returns false (fails closed) if the store fails.
	Allow(ctx context.Context, key string) bool
	// Reset discards key's state, allowing it again immediately.
	Reset(ctx context.Context, key string) error
	// Close closes the underlying store.
	Close() error
}

// Compile-time checks that both algorithms implement Limiter.
var (
	_ Limiter = (*FixedWindowLimiter)(nil)
	_ Limiter = (*SlidingWindowLimiter)(nil)
)

// validate checks the parts of cfg common to every algorithm.
func validate(cfg config.Config) error {
	if cfg.Window <= 0 {
		return fmt.Errorf("%w: got %v", ErrInvalidWindow, cfg.Window)
	}
	if cfg.MaxCount < 0 {
		return fmt.Errorf("%w: got %d", ErrInvalidLimit, cfg.MaxCount)
	}
	return nil
}
