package store

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Compile-time check that InMemoryStore supports the sliding window counter.
var _ SlidingStore = (*InMemoryStore)(nil)

// alignedClock returns a fake clock positioned exactly at the start of a
// window of the given length.
func alignedClock(window time.Duration) *fakeClock {
	c := newFakeClock()
	c.t = c.t.Truncate(window).Add(window)
	return c
}

func TestTakeSliding_AllowsUpToMaxInFirstWindow(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	for i := 1; i <= 5; i++ {
		allowed, _, err := s.TakeSliding("c", time.Minute, 5)
		if err != nil || !allowed {
			t.Fatalf("request %d: allowed=%v err=%v, want allowed", i, allowed, err)
		}
	}
	allowed, retry, err := s.TakeSliding("c", time.Minute, 5)
	if err != nil || allowed {
		t.Fatalf("6th request: allowed=%v err=%v, want denied", allowed, err)
	}
	// curr == max at the very start of the window, so the client must wait
	// for the whole window: at the boundary itself the previous window still
	// weighs 1, so the wait is just over one window.
	if retry <= time.Minute || retry > time.Minute+time.Millisecond {
		t.Fatalf("retryAfter = %v, want just over 1m", retry)
	}
}

func TestTakeSliding_PreviousWindowIsWeighted(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	// Use the full allowance of 10 in window 0.
	for i := 0; i < 10; i++ {
		if ok, _, _ := s.TakeSliding("c", time.Minute, 10); !ok {
			t.Fatalf("setup request %d denied", i)
		}
	}

	// 15s into window 1 the previous window still weighs 0.75, so the
	// estimate starts at 7.5 and a request is allowed while it is below 10:
	// at 7.5, 8.5 and 9.5, but not at 10.5.
	clock.Advance(time.Minute + 15*time.Second)
	allowedCount := 0
	for i := 0; i < 10; i++ {
		if ok, _, _ := s.TakeSliding("c", time.Minute, 10); ok {
			allowedCount++
		}
	}
	if allowedCount != 3 {
		t.Fatalf("allowed %d requests 15s into the next window, want 3 (7.5, 8.5, 9.5 < 10)", allowedCount)
	}
}

func TestTakeSliding_DeniedRequestsAreNotCounted(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	for i := 0; i < 5; i++ {
		s.TakeSliding("c", time.Minute, 5)
	}
	// A flood of denied requests in window 0...
	for i := 0; i < 1000; i++ {
		s.TakeSliding("c", time.Minute, 5)
	}
	// ...must not stop the client getting its share two windows later.
	clock.Advance(2 * time.Minute)
	allowedCount := 0
	for i := 0; i < 10; i++ {
		if ok, _, _ := s.TakeSliding("c", time.Minute, 5); ok {
			allowedCount++
		}
	}
	if allowedCount != 5 {
		t.Fatalf("allowed %d after the flood, want 5", allowedCount)
	}
}

func TestTakeSliding_RetryAfterIsAccurate(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	for i := 0; i < 4; i++ {
		s.TakeSliding("c", time.Minute, 4)
	}
	clock.Advance(30 * time.Second)
	_, retry, _ := s.TakeSliding("c", time.Minute, 4)

	// Waiting exactly retryAfter must be enough to be allowed again, and
	// waiting noticeably less must not.
	clock.Advance(retry - time.Second)
	if ok, _, _ := s.TakeSliding("c", time.Minute, 4); ok {
		t.Fatalf("allowed 1s before retryAfter (%v)", retry)
	}
	clock.Advance(time.Second)
	if ok, _, _ := s.TakeSliding("c", time.Minute, 4); !ok {
		t.Fatalf("denied after waiting retryAfter (%v)", retry)
	}
}

func TestTakeSliding_ZeroMaxCountNeverAllows(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	allowed, retry, err := s.TakeSliding("c", time.Minute, 0)
	if err != nil || allowed {
		t.Fatalf("allowed=%v err=%v, want denied", allowed, err)
	}
	if retry <= 0 {
		t.Fatalf("retryAfter = %v, want positive", retry)
	}
}

func TestTakeSliding_ClientsAreIndependent(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	s.TakeSliding("a", time.Minute, 1)
	if ok, _, _ := s.TakeSliding("b", time.Minute, 1); !ok {
		t.Fatal("client b denied because of client a")
	}
}

func TestTakeSliding_ResetClearsState(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	s.TakeSliding("c", time.Minute, 1)
	if err := s.Reset("c"); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := s.TakeSliding("c", time.Minute, 1); !ok {
		t.Fatal("denied after Reset")
	}
}

func TestTakeSliding_Concurrent(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _, _ := s.TakeSliding("c", time.Minute, 10); ok {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != 10 {
		t.Fatalf("allowed %d of 100 concurrent requests, want exactly 10", got)
	}
}

func TestTakeSliding_ExpiredEntriesAreEvicted(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now), WithSweepInterval(time.Minute))
	s.TakeSliding("gone", time.Minute, 5)

	// Two full windows later "gone" no longer affects any estimate; the next
	// sweep (triggered by any call) must drop it.
	clock.Advance(3 * time.Minute)
	s.TakeSliding("other", time.Minute, 5)

	s.mu.Lock()
	_, stillThere := s.sliding["gone"]
	s.mu.Unlock()
	if stillThere {
		t.Fatal("expired sliding entry was not evicted")
	}
}
