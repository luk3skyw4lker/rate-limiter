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

// InMemoryStore is a Store backed by a map. It is safe for concurrent use.
type InMemoryStore struct {
	mu      sync.Mutex
	entries map[string]*entry
	now     func() time.Time
}

// Option configures an InMemoryStore.
type Option func(*InMemoryStore)

// WithClock sets the function used to read the current time. It is mainly
// useful in tests. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *InMemoryStore) { s.now = now }
}

// NewInMemoryStore returns an empty InMemoryStore.
func NewInMemoryStore(opts ...Option) *InMemoryStore {
	s := &InMemoryStore{
		entries: make(map[string]*entry),
		now:     time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Increment implements Store.
func (s *InMemoryStore) Increment(clientId string, window time.Duration) (int, time.Time, error) {
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.entries[clientId]
	if !ok || !now.Before(e.resetAt) {
		e = &entry{resetAt: now.Add(window)}
		s.entries[clientId] = e
	}
	e.count++
	return e.count, e.resetAt, nil
}

// Reset implements Store.
func (s *InMemoryStore) Reset(clientId string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, clientId)
	return nil
}

// Close implements Store. The in-memory store holds no external resources.
func (s *InMemoryStore) Close() error {
	return nil
}
