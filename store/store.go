package store

import "sync"

type Store interface {
	GetCurrentCount(clientId string) (int, error)
	IncrementCount(clientId string) (int, error)
	ResetCount(clientId string) error
	Close() error
}

// InMemoryStore is a Store backed by a map. It is safe for concurrent use.
type InMemoryStore struct {
	mu     sync.Mutex
	counts map[string]int
}

func NewInMemoryStore() *InMemoryStore {
	return &InMemoryStore{
		counts: make(map[string]int),
	}
}

func (s *InMemoryStore) GetCurrentCount(clientId string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	count, exists := s.counts[clientId]
	if !exists {
		return 0, nil // No count found for clientId
	}
	return count, nil
}

func (s *InMemoryStore) IncrementCount(clientId string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	count, exists := s.counts[clientId]
	if !exists {
		count = 0
	}
	count++
	s.counts[clientId] = count
	return count, nil
}

func (s *InMemoryStore) ResetCount(clientId string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.counts[clientId]; !exists {
		return nil // No count to reset for clientId
	}
	delete(s.counts, clientId)
	return nil
}

func (s *InMemoryStore) Close() error {
	// In-memory store does not require any cleanup
	return nil
}
