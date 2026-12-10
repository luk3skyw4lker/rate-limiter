package store

import (
	"sync"
	"testing"
)

func TestInMemoryStore_ConcurrentIncrement(t *testing.T) {
	s := NewInMemoryStore()
	const n = 100
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.IncrementCount("client"); err != nil {
				t.Error(err)
			}
			if _, err := s.GetCurrentCount("client"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, _ := s.GetCurrentCount("client")
	if got != n {
		t.Fatalf("count = %d, want %d", got, n)
	}
}
