package store

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// alignedClock returns a fake clock positioned exactly at the start of a
// window of the given length.
func alignedClock(window time.Duration) *fakeClock {
	c := newFakeClock()
	c.t = c.t.Truncate(window).Add(window)
	return c
}

func take(t *testing.T, s *InMemoryStore, key string, limit int) SlidingResult {
	t.Helper()
	res, err := s.TakeSliding(ctx, key, time.Minute, limit)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestTakeSliding_AllowsUpToLimitInFirstWindow(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	for i := 1; i <= 5; i++ {
		res := take(t, s, "c", 5)
		if !res.Allowed {
			t.Fatalf("request %d denied", i)
		}
		// The estimate includes the request just allowed.
		if res.Estimate != float64(i) {
			t.Fatalf("request %d: Estimate = %v, want %d", i, res.Estimate, i)
		}
		if res.RetryAfter != 0 {
			t.Fatalf("request %d: RetryAfter = %v on an allowed request, want 0", i, res.RetryAfter)
		}
		// curr > 0 at the start of the window: it contributes for the rest of
		// this window and, weighted, for the whole next one.
		if res.ResetAfter != 2*time.Minute {
			t.Fatalf("request %d: ResetAfter = %v, want 2m", i, res.ResetAfter)
		}
	}
	res := take(t, s, "c", 5)
	if res.Allowed {
		t.Fatal("6th request allowed")
	}
	// A denied request is not recorded, so the estimate is unchanged.
	if res.Estimate != 5 {
		t.Fatalf("denied Estimate = %v, want 5", res.Estimate)
	}
	// curr == limit at the very start of the window, so the client must wait
	// for the whole window: at the boundary itself the previous window still
	// weighs 1, so the wait is just over one window.
	if res.RetryAfter <= time.Minute || res.RetryAfter > time.Minute+time.Millisecond {
		t.Fatalf("RetryAfter = %v, want just over 1m", res.RetryAfter)
	}
	if res.ResetAfter != 2*time.Minute {
		t.Fatalf("denied ResetAfter = %v, want 2m", res.ResetAfter)
	}
}

func TestTakeSliding_PreviousWindowIsWeighted(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	// Use the full allowance of 10 in window 0.
	for i := 0; i < 10; i++ {
		if !take(t, s, "c", 10).Allowed {
			t.Fatalf("setup request %d denied", i)
		}
	}

	// 15s into window 1 the previous window still weighs 0.75, so the
	// estimate starts at 7.5 and a request is allowed while it is below 10:
	// at 7.5, 8.5 and 9.5, but not at 10.5.
	clock.Advance(time.Minute + 15*time.Second)
	wantEstimates := []float64{8.5, 9.5, 10.5}
	allowedCount := 0
	for i := 0; i < 10; i++ {
		res := take(t, s, "c", 10)
		if res.Allowed {
			if res.Estimate != wantEstimates[allowedCount] {
				t.Fatalf("allowed request %d: Estimate = %v, want %v", allowedCount+1, res.Estimate, wantEstimates[allowedCount])
			}
			// 45s left in this window, then one more full window.
			if res.ResetAfter != 45*time.Second+time.Minute {
				t.Fatalf("ResetAfter = %v, want 1m45s", res.ResetAfter)
			}
			allowedCount++
		}
	}
	if allowedCount != 3 {
		t.Fatalf("allowed %d requests 15s into the next window, want 3 (7.5, 8.5, 9.5 < 10)", allowedCount)
	}
}

func TestTakeSliding_ResetAfterWithOnlyPreviousWindow(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))
	for i := 0; i < 10; i++ {
		take(t, s, "c", 10)
	}
	// At the very start of window 1 the previous window weighs 1, so the
	// estimate is 10 and the request is denied with curr == 0. Only prev
	// contributes, and it stops at the end of this window.
	clock.Advance(time.Minute)
	res := take(t, s, "c", 10)
	if res.Allowed {
		t.Fatal("allowed at the boundary")
	}
	if res.Estimate != 10 {
		t.Fatalf("Estimate = %v, want 10", res.Estimate)
	}
	if res.ResetAfter != time.Minute {
		t.Fatalf("ResetAfter = %v, want 1m", res.ResetAfter)
	}
}

func TestTakeSliding_DeniedRequestsAreNotCounted(t *testing.T) {
	clock := alignedClock(time.Minute)
	s := NewInMemoryStore(WithClock(clock.Now))

	for i := 0; i < 5; i++ {
		take(t, s, "c", 5)
	}
	// A flood of denied requests in window 0...
	for i := 0; i < 1000; i++ {
		take(t, s, "c", 5)
	}
	// ...must not stop the client getting its share two windows later.
	clock.Advance(2 * time.Minute)
	allowedCount := 0
	for i := 0; i < 10; i++ {
		if take(t, s, "c", 5).Allowed {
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
		take(t, s, "c", 4)
	}
	clock.Advance(30 * time.Second)
	retry := take(t, s, "c", 4).RetryAfter

	// Waiting exactly RetryAfter must be enough to be allowed again, and
	// waiting noticeably less must not.
	clock.Advance(retry - time.Second)
	if take(t, s, "c", 4).Allowed {
		t.Fatalf("allowed 1s before RetryAfter (%v)", retry)
	}
	clock.Advance(time.Second)
	if !take(t, s, "c", 4).Allowed {
		t.Fatalf("denied after waiting RetryAfter (%v)", retry)
	}
}

func TestTakeSliding_ZeroLimitNeverAllows(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	res := take(t, s, "c", 0)
	if res.Allowed {
		t.Fatal("allowed with limit 0")
	}
	if res.RetryAfter <= 0 {
		t.Fatalf("RetryAfter = %v, want positive", res.RetryAfter)
	}
	if res.Estimate != 0 || res.ResetAfter != 0 {
		t.Fatalf("Estimate=%v ResetAfter=%v, want 0 and 0 (nothing recorded)", res.Estimate, res.ResetAfter)
	}
}

func TestTakeSliding_ClientsAreIndependent(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	take(t, s, "a", 1)
	if !take(t, s, "b", 1).Allowed {
		t.Fatal("client b denied because of client a")
	}
}

func TestTakeSliding_ResetClearsState(t *testing.T) {
	s := NewInMemoryStore(WithClock(alignedClock(time.Minute).Now))
	take(t, s, "c", 1)
	if err := s.Reset(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if !take(t, s, "c", 1).Allowed {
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
			res, err := s.TakeSliding(ctx, "c", time.Minute, 10)
			if err != nil {
				t.Error(err)
				return
			}
			if res.Allowed {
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
	take(t, s, "gone", 5)

	// Two full windows later "gone" no longer affects any estimate; the next
	// sweep (triggered by any call) must drop it.
	clock.Advance(3 * time.Minute)
	take(t, s, "other", 5)

	s.mu.Lock()
	_, stillThere := s.sliding["gone"]
	s.mu.Unlock()
	if stillThere {
		t.Fatal("expired sliding entry was not evicted")
	}
}
