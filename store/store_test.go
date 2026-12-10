package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// Compile-time checks that InMemoryStore supports both algorithms.
var (
	_ FixedWindowStore   = (*InMemoryStore)(nil)
	_ SlidingWindowStore = (*InMemoryStore)(nil)
)

var ctx = context.Background()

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
			count, _, err := s.Increment(ctx, "client", time.Minute)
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

	// The window starts at the client's first request, not at an epoch-aligned
	// boundary, so resetAfter counts down from the full window.
	for i := 1; i <= 3; i++ {
		count, resetAfter, err := s.Increment(ctx, "a", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if count != i {
			t.Fatalf("count = %d, want %d", count, i)
		}
		if want := time.Minute - time.Duration(i-1)*10*time.Second; resetAfter != want {
			t.Fatalf("request %d: resetAfter = %v, want %v", i, resetAfter, want)
		}
		clk.Advance(10 * time.Second)
	}

	// Just before the window ends the count keeps growing.
	clk.Advance(29 * time.Second) // start+59s
	count, resetAfter, _ := s.Increment(ctx, "a", time.Minute)
	if count != 4 || resetAfter != time.Second {
		t.Fatalf("before window end: count=%d resetAfter=%v, want 4 and 1s", count, resetAfter)
	}

	// Once the window elapses the count starts over in a new window.
	clk.Advance(time.Second) // start+60s
	count, resetAfter, _ = s.Increment(ctx, "a", time.Minute)
	if count != 1 || resetAfter != time.Minute {
		t.Fatalf("after window end: count=%d resetAfter=%v, want 1 and 1m", count, resetAfter)
	}
}

func TestInMemoryStore_ClientsAreIndependent(t *testing.T) {
	s := NewInMemoryStore()
	defer s.Close()
	s.Increment(ctx, "a", time.Minute)
	s.Increment(ctx, "a", time.Minute)
	if count, _, _ := s.Increment(ctx, "b", time.Minute); count != 1 {
		t.Fatalf("count for b = %d, want 1", count)
	}
}

func TestInMemoryStore_Reset(t *testing.T) {
	s := NewInMemoryStore()
	defer s.Close()
	s.Increment(ctx, "a", time.Minute)
	s.Increment(ctx, "a", time.Minute)
	if err := s.Reset(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset(ctx, "missing"); err != nil {
		t.Fatal(err)
	}
	if count, _, _ := s.Increment(ctx, "a", time.Minute); count != 1 {
		t.Fatalf("count after reset = %d, want 1", count)
	}
}

func TestInMemoryStore_CancelledContext(t *testing.T) {
	s := NewInMemoryStore()
	defer s.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := s.Increment(cancelled, "a", time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("Increment err = %v, want context.Canceled", err)
	}
	if _, err := s.TakeSliding(cancelled, "a", time.Minute, 5); !errors.Is(err, context.Canceled) {
		t.Errorf("TakeSliding err = %v, want context.Canceled", err)
	}
	if err := s.Reset(cancelled, "a"); !errors.Is(err, context.Canceled) {
		t.Errorf("Reset err = %v, want context.Canceled", err)
	}

	// Nothing was recorded by the cancelled calls.
	if count, _, _ := s.Increment(ctx, "a", time.Minute); count != 1 {
		t.Fatalf("count after cancelled Increment = %d, want 1", count)
	}
	if res, _ := s.TakeSliding(ctx, "a", time.Minute, 5); res.Estimate != 1 {
		t.Fatalf("estimate after cancelled TakeSliding = %v, want 1", res.Estimate)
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
		s.Increment(ctx, id, time.Minute)
	}
	// "long" has a window that outlives the sweep.
	s.Increment(ctx, "long", time.Hour)
	if got := s.len(); got != 4 {
		t.Fatalf("entries = %d, want 4", got)
	}

	// Before the sweep interval elapses nothing is swept.
	clk.Advance(30 * time.Second)
	s.Increment(ctx, "d", time.Minute)
	if got := s.len(); got != 5 {
		t.Fatalf("entries before sweep = %d, want 5", got)
	}

	// After it elapses, the next Increment evicts every expired entry.
	clk.Advance(31 * time.Second) // a, b, c expired; d and long still live
	s.Increment(ctx, "e", time.Minute)
	if got := s.len(); got != 3 { // d, long, e
		t.Fatalf("entries after sweep = %d, want 3", got)
	}
}

func TestInMemoryStore_SweepIntervalZeroSweepsEveryCall(t *testing.T) {
	clk := newFakeClock()
	s := NewInMemoryStore(WithClock(clk.Now), WithSweepInterval(0))
	defer s.Close()
	s.Increment(ctx, "a", time.Second)
	clk.Advance(time.Second)
	s.Increment(ctx, "b", time.Second)
	if got := s.len(); got != 1 {
		t.Fatalf("entries = %d, want 1", got)
	}
}
