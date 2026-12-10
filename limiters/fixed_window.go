// Package limiters provides rate limiting algorithms.
package limiters

import (
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

// FixedWindowLimiter allows up to MaxCount requests per client in each
// fixed window of length Window. It is safe for concurrent use.
type FixedWindowLimiter struct {
	maxCount int
	window   time.Duration
	store    store.Store
}

// NewFixedWindowLimiter returns a limiter for the given configuration.
// It panics if Window is not positive or MaxCount is negative.
func NewFixedWindowLimiter(limiterConfig config.Config) *FixedWindowLimiter {
	if limiterConfig.Window <= 0 {
		panic("limiters: non-positive Window")
	}
	if limiterConfig.MaxCount < 0 {
		panic("limiters: negative MaxCount")
	}
	s := limiterConfig.Store
	if s == nil {
		s = store.NewInMemoryStore()
	}
	return &FixedWindowLimiter{
		maxCount: limiterConfig.MaxCount,
		window:   limiterConfig.Window,
		store:    s,
	}
}

// Allow records a request for clientId and reports whether it is within the
// limit. It returns false if the store fails.
func (l *FixedWindowLimiter) Allow(clientId string) bool {
	allowed, _, err := l.Take(clientId)
	return err == nil && allowed
}

// Take records a request for clientId and reports whether it is within the
// limit, together with the time the client's current window ends.
func (l *FixedWindowLimiter) Take(clientId string) (allowed bool, resetAt time.Time, err error) {
	count, resetAt, err := l.store.Increment(clientId, l.window)
	if err != nil {
		return false, time.Time{}, err
	}
	return count <= l.maxCount, resetAt, nil
}

// Reset discards the client's current window, allowing it again immediately.
func (l *FixedWindowLimiter) Reset(clientId string) error {
	return l.store.Reset(clientId)
}

// Close closes the underlying store.
func (l *FixedWindowLimiter) Close() error {
	return l.store.Close()
}
