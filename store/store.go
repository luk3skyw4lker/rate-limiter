// Package store provides storage backends for rate limiters.
package store

import (
	"sync"
	"time"
)

// Store keeps per-client request counts for fixed windows.
//
// Implementations must be safe for concurrent use.
type Store interface {
	// Increment atomically records one request for clientId and returns the
	// number of requests seen in the client's current window (including this
	// one) and the time that window ends. If the client has no window, or its
	// window has elapsed, a new window of the given length starts now.
	Increment(clientId string, window time.Duration) (count int, resetAt time.Time, err error)
	// Reset discards the client's current window.
	Reset(clientId string) error
	// Close releases any resources held by the store.
	Close() error
}

type entry struct {
	count   int
	resetAt time.Time
}

// DefaultSweepInterval is how often an InMemoryStore evicts expired entries
// unless configured otherwise with WithSweepInterval.
const DefaultSweepInterval = time.Minute

// InMemoryStore is a Store backed by a map. It is safe for concurrent use.
//
// Expired entries are replaced lazily when their client is seen again, and
// at most once per sweep interval an Increment call also evicts every
// expired entry, so clients that stop sending do not accumulate in memory.
// No background goroutine is used.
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
	return func(s *InMemoryStore) { s.now = now }
}

// WithSweepInterval sets how often expired entries are evicted. A sweep is
// O(number of entries) and runs during an Increment or TakeSliding call once the interval
// has elapsed since the previous sweep. Zero sweeps on every call. The
// default is DefaultSweepInterval.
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

// Increment implements Store.
func (s *InMemoryStore) Increment(clientId string, window time.Duration) (int, time.Time, error) {
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	if !now.Before(s.nextSweep) {
		s.sweep(now)
	}

	e, ok := s.entries[clientId]
	if !ok || !now.Before(e.resetAt) {
		e = &entry{resetAt: now.Add(window)}
		s.entries[clientId] = e
	}
	e.count++
	return e.count, e.resetAt, nil
}

// sweep removes every expired entry. s.mu must be held.
func (s *InMemoryStore) sweep(now time.Time) {
	for id, e := range s.entries {
		if !now.Before(e.resetAt) {
			delete(s.entries, id)
		}
	}
	// A sliding entry two or more windows old no longer affects any estimate.
	for id, e := range s.sliding {
		if index, _ := windowPosition(now, e.window); e.index < index-1 {
			delete(s.sliding, id)
		}
	}
	s.nextSweep = now.Add(s.sweepInterval)
}

// Reset implements Store. It clears both fixed and sliding window state.
func (s *InMemoryStore) Reset(clientId string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, clientId)
	delete(s.sliding, clientId)
	return nil
}

// Close implements Store. The in-memory store holds no external resources.
func (s *InMemoryStore) Close() error {
	return nil
}
