// Package store provides storage backends for rate limiters.
//
// A store keeps per-key state for one or both of the algorithms in package
// limiters: FixedWindowStore for the fixed window and SlidingWindowStore for
// the sliding window counter. Every method that touches state takes a
// context.Context so that networked stores can honour deadlines and
// cancellation. Results are reported as durations rather than absolute times,
// so a networked store can compute them from its own clock without being
// affected by clock skew between it and the application.
package store

import (
	"context"
	"sync"
	"time"
)

// Store is the part common to every store. A store must also implement
// FixedWindowStore, SlidingWindowStore, or both, to be usable by a limiter.
//
// Implementations must be safe for concurrent use.
type Store interface {
	// Reset discards all state held for key, for every algorithm.
	Reset(ctx context.Context, key string) error
	// Close releases any resources held by the store.
	Close() error
}

// FixedWindowStore is a Store that supports the fixed window algorithm used
// by limiters.FixedWindowLimiter.
type FixedWindowStore interface {
	Store
	// Increment atomically records one request for key and returns the
	// number of requests seen in the key's current window (including this
	// one) and the time left until that window ends. If the key has no
	// window, or its window has elapsed, a new window of the given length
	// starts now.
	Increment(ctx context.Context, key string, window time.Duration) (count int, resetAfter time.Duration, err error)
}

type entry struct {
	count   int
	resetAt time.Time
}

// DefaultSweepInterval is how often an InMemoryStore evicts expired entries
// unless configured otherwise with WithSweepInterval.
const DefaultSweepInterval = time.Minute

// InMemoryStore is a FixedWindowStore and SlidingWindowStore backed by maps.
// It is safe for concurrent use.
//
// Expired entries are replaced lazily when their key is seen again, and at
// most once per sweep interval an Increment or TakeSliding call also evicts
// every expired entry, so keys that stop sending do not accumulate in
// memory. No background goroutine is used.
//
// The context passed to its methods is only checked for cancellation before
// any work is done; the operations themselves never block on I/O.
type InMemoryStore struct {
	mu            sync.Mutex
	entries       map[string]*entry
	sliding       map[string]*slidingEntry
	now           func() time.Time
	sweepInterval time.Duration
	nextSweep     time.Time
}

// Option configures an InMemoryStore.
type Option func(*InMemoryStore)

// WithClock sets the function used to read the current time. It is mainly
// useful in tests. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *InMemoryStore) {
		if now != nil {
			s.now = now
		}
	}
}

// WithSweepInterval sets how often expired entries are evicted. A sweep is
// O(number of entries) and runs during an Increment or TakeSliding call once
// the interval has elapsed since the previous sweep. Zero sweeps on every
// call. The default is DefaultSweepInterval.
func WithSweepInterval(d time.Duration) Option {
	return func(s *InMemoryStore) { s.sweepInterval = d }
}

// NewInMemoryStore returns an empty InMemoryStore.
func NewInMemoryStore(opts ...Option) *InMemoryStore {
	s := &InMemoryStore{
		entries:       make(map[string]*entry),
		sliding:       make(map[string]*slidingEntry),
		now:           time.Now,
		sweepInterval: DefaultSweepInterval,
	}
	for _, opt := range opts {
		opt(s)
	}
	s.nextSweep = s.now().Add(s.sweepInterval)
	return s
}

// Increment implements FixedWindowStore. A key's window starts at its first
// request (windows are not aligned to the clock). It returns ctx.Err() without
// recording anything if ctx is already done.
func (s *InMemoryStore) Increment(ctx context.Context, key string, window time.Duration) (int, time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	s.maybeSweep(now)

	e, ok := s.entries[key]
	if !ok || !now.Before(e.resetAt) {
		e = &entry{resetAt: now.Add(window)}
		s.entries[key] = e
	}
	e.count++
	return e.count, e.resetAt.Sub(now), nil
}

// maybeSweep sweeps if the sweep interval has elapsed. s.mu must be held.
func (s *InMemoryStore) maybeSweep(now time.Time) {
	if !now.Before(s.nextSweep) {
		s.sweep(now)
	}
}

// sweep removes every expired entry. s.mu must be held.
func (s *InMemoryStore) sweep(now time.Time) {
	for key, e := range s.entries {
		if !now.Before(e.resetAt) {
			delete(s.entries, key)
		}
	}
	// A sliding entry two or more windows old no longer affects any estimate.
	for key, e := range s.sliding {
		if index, _ := windowPosition(now, e.window); e.index < index-1 {
			delete(s.sliding, key)
		}
	}
	s.nextSweep = now.Add(s.sweepInterval)
}

// Reset implements Store. It clears both fixed and sliding window state. It
// returns ctx.Err() without clearing anything if ctx is already done.
func (s *InMemoryStore) Reset(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, key)
	delete(s.sliding, key)
	return nil
}

// Close implements Store. The in-memory store holds no external resources.
func (s *InMemoryStore) Close() error {
	return nil
}
