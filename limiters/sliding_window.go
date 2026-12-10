package limiters

import (
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

// SlidingWindowLimiter allows roughly MaxCount requests per client in any
// period of length Window, using the sliding window counter algorithm: the
// previous fixed window's count is weighted by how much of it still overlaps
// the sliding window. Unlike FixedWindowLimiter it does not let a client send
// 2*MaxCount requests around a window boundary. Denied requests are not
// counted. It is safe for concurrent use.
type SlidingWindowLimiter struct {
	maxCount int
	window   time.Duration
	store    store.SlidingStore
	now      func() time.Time
}

// NewSlidingWindowLimiter returns a limiter for the given configuration.
// Store must implement store.SlidingStore; if nil, a new in-memory store is
// used. It panics if Window is not positive, MaxCount is negative, or Store
// does not implement store.SlidingStore.
func NewSlidingWindowLimiter(limiterConfig config.Config) *SlidingWindowLimiter {
	if limiterConfig.Window <= 0 {
		panic("limiters: non-positive Window")
	}
	if limiterConfig.MaxCount < 0 {
		panic("limiters: negative MaxCount")
	}
	var s store.SlidingStore
	if limiterConfig.Store == nil {
		s = store.NewInMemoryStore()
	} else {
		var ok bool
		s, ok = limiterConfig.Store.(store.SlidingStore)
		if !ok {
			panic("limiters: Store does not implement store.SlidingStore")
		}
	}
	return &SlidingWindowLimiter{
		maxCount: limiterConfig.MaxCount,
		window:   limiterConfig.Window,
		store:    s,
		now:      time.Now,
	}
}

// Allow records a request for clientId and reports whether it is within the
// limit. It returns false if the store fails.
func (l *SlidingWindowLimiter) Allow(clientId string) bool {
	allowed, _, err := l.Take(clientId)
	return err == nil && allowed
}

// Take records a request for clientId and reports whether it is within the
// limit. When it is not, retryAt is the earliest time a request from this
// client would be allowed, assuming it sends nothing in between.
func (l *SlidingWindowLimiter) Take(clientId string) (allowed bool, retryAt time.Time, err error) {
	allowed, retryAfter, err := l.TakeWithWait(clientId)
	if err != nil || allowed {
		return allowed, time.Time{}, err
	}
	return false, l.now().Add(retryAfter), nil
}

// TakeWithWait is like Take but reports how long the client must wait instead
// of the time it may retry.
func (l *SlidingWindowLimiter) TakeWithWait(clientId string) (allowed bool, retryAfter time.Duration, err error) {
	allowed, retryAfter, err = l.store.TakeSliding(clientId, l.window, l.maxCount)
	if err != nil {
		return false, 0, err
	}
	return allowed, retryAfter, nil
}

// Reset discards the client's state, allowing it again immediately.
func (l *SlidingWindowLimiter) Reset(clientId string) error {
	return l.store.Reset(clientId)
}

// Close closes the underlying store.
func (l *SlidingWindowLimiter) Close() error {
	return l.store.Close()
}
