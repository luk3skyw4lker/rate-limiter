package store

import (
	"sync"
	"testing"
	"time"
)

// fakeClock is a manually advanced clock, safe for concurrent use.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestInMemoryStore_ConcurrentIncrement(t *testing.T) {
	s := NewInMemoryStore()
	defer s.Close()
	const n = 100
	var wg sync.WaitGroup
	seen := make([]bool, n+1)
	var mu sync.Mutex
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			count, _, err := s.Increment("client", time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if count < 1 || count > n || seen[count] {
				t.Errorf("unexpected or duplicate count %d", count)
				return
			}
			seen[count] = true
		}()
	}
	wg.Wait()
}

func TestInMemoryStore_WindowExpiry(t *testing.T) {
	clk := newFakeClock()
	s := NewInMemoryStore(WithClock(clk.Now))
	defer s.Close()
	start := clk.Now()

	for i := 1; i <= 3; i++ {
		count, resetAt, err := s.Increment("a", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if count != i {
			t.Fatalf("count = %d, want %d", count, i)
		}
		if want := start.Add(time.Minute); !resetAt.Equal(want) {
			t.Fatalf("resetAt = %v, want %v", resetAt, want)
		}
		clk.Advance(10 * time.Second)
	}

	// Just before the window ends the count keeps growing.
	clk.Advance(29 * time.Second) // start+59s
	if count, _, _ := s.Increment("a", time.Minute); count != 4 {
		t.Fatalf("count before window end = %d, want 4", count)
	}

	// Once the window elapses the count starts over in a new window.
	clk.Advance(time.Second) // start+60s
	count, resetAt, _ := s.Increment("a", time.Minute)
	if count != 1 {
		t.Fatalf("count after window end = %d, want 1", count)
	}
	if want := clk.Now().Add(time.Minute); !resetAt.Equal(want) {
		t.Fatalf("resetAt = %v, want %v", resetAt, want)
	}
}

func TestInMemoryStore_ClientsAreIndependent(t *testing.T) {
	s := NewInMemoryStore()
	defer s.Close()
	s.Increment("a", time.Minute)
	s.Increment("a", time.Minute)
	if count, _, _ := s.Increment("b", time.Minute); count != 1 {
		t.Fatalf("count for b = %d, want 1", count)
	}
}

func TestInMemoryStore_Reset(t *testing.T) {
	s := NewInMemoryStore()
	defer s.Close()
	s.Increment("a", time.Minute)
	s.Increment("a", time.Minute)
	if err := s.Reset("a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset("missing"); err != nil {
		t.Fatal(err)
	}
	if count, _, _ := s.Increment("a", time.Minute); count != 1 {
		t.Fatalf("count after reset = %d, want 1", count)
	}
}

func (s *InMemoryStore) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

func TestInMemoryStore_EvictsExpiredEntries(t *testing.T) {
	clk := newFakeClock()
	s := NewInMemoryStore(WithClock(clk.Now), WithSweepInterval(time.Minute))
	defer s.Close()

	for _, id := range []string{"a", "b", "c"} {
		s.Increment(id, time.Minute)
	}
	// "long" has a window that outlives the sweep.
	s.Increment("long", time.Hour)
	if got := s.len(); got != 4 {
		t.Fatalf("entries = %d, want 4", got)
	}

	// Before the sweep interval elapses nothing is swept.
	clk.Advance(30 * time.Second)
	s.Increment("d", time.Minute)
	if got := s.len(); got != 5 {
		t.Fatalf("entries before sweep = %d, want 5", got)
	}

	// After it elapses, the next Increment evicts every expired entry.
	clk.Advance(31 * time.Second) // a, b, c expired; d and long still live
	s.Increment("e", time.Minute)
	if got := s.len(); got != 3 { // d, long, e
		t.Fatalf("entries after sweep = %d, want 3", got)
	}
}

func TestInMemoryStore_SweepIntervalZeroSweepsEveryCall(t *testing.T) {
	clk := newFakeClock()
	s := NewInMemoryStore(WithClock(clk.Now), WithSweepInterval(0))
	defer s.Close()
	s.Increment("a", time.Second)
	clk.Advance(time.Second)
	s.Increment("b", time.Second)
	if got := s.len(); got != 1 {
		t.Fatalf("entries = %d, want 1", got)
	}
}
