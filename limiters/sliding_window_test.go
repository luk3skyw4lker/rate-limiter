package limiters

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

func newSlidingTestLimiter(t *testing.T, limit int) (*SlidingWindowLimiter, *fakeClock) {
	t.Helper()
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0).Truncate(time.Minute)}
	l, err := NewSlidingWindowLimiter(config.Config{
		MaxCount: limit,
		Window:   time.Minute,
		Store:    store.NewInMemoryStore(store.WithClock(clock.Now)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, clock
}

func mustTake(t *testing.T, l Limiter, key string) Result {
	t.Helper()
	res, err := l.Take(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSlidingWindow_AllowsMaxThenDenies(t *testing.T) {
	l, _ := newSlidingTestLimiter(t, 3)
	for i := 0; i < 3; i++ {
		if !l.Allow(ctx, "c") {
			t.Fatalf("request %d denied", i+1)
		}
	}
	if l.Allow(ctx, "c") {
		t.Fatal("4th request allowed")
	}
}

func TestSlidingWindow_TakeResultInFirstWindow(t *testing.T) {
	l, clock := newSlidingTestLimiter(t, 3)
	for _, wantRemaining := range []int{2, 1, 0} {
		res := mustTake(t, l, "c")
		want := Result{Allowed: true, Limit: 3, Remaining: wantRemaining, ResetAfter: 2 * time.Minute}
		if res != want {
			t.Fatalf("Take = %+v, want %+v", res, want)
		}
	}

	clock.Advance(20 * time.Second)
	res := mustTake(t, l, "c")
	if res.Allowed || res.Limit != 3 || res.Remaining != 0 {
		t.Fatalf("Take = %+v, want denied with Limit 3, Remaining 0", res)
	}
	// curr == limit 20s into the window: wait for the next window to start.
	if res.RetryAfter <= 40*time.Second || res.RetryAfter > 41*time.Second {
		t.Fatalf("RetryAfter = %v, want just over 40s", res.RetryAfter)
	}
	// curr contributes for the 40s left and, weighted, one more window.
	if res.ResetAfter != 40*time.Second+time.Minute {
		t.Fatalf("ResetAfter = %v, want 1m40s", res.ResetAfter)
	}
}

// TestSlidingWindow_RemainingWithFractionalEstimate pins down the
// off-by-one: with a fractional estimate E after a request, a further request
// is allowed while E+j < limit, so exactly limit-floor(E) more fit, not
// limit-ceil(E).
func TestSlidingWindow_RemainingWithFractionalEstimate(t *testing.T) {
	l, clock := newSlidingTestLimiter(t, 10)
	for i := 0; i < 10; i++ {
		mustTake(t, l, "c")
	}
	// 15s into the next window the previous 10 weigh 7.5.
	clock.Advance(time.Minute + 15*time.Second)

	// The estimate before each request is 7.5, 8.5, 9.5 (all < 10, allowed)
	// and then 10.5 (denied). After the first request E = 8.5 and two more
	// fit, so Remaining is 2 (limit-ceil(E) would wrongly say 1), then 1,
	// then 0.
	for _, wantRemaining := range []int{2, 1, 0} {
		res := mustTake(t, l, "c")
		if !res.Allowed || res.Remaining != wantRemaining {
			t.Fatalf("Take = %+v, want allowed with Remaining %d", res, wantRemaining)
		}
		if res.ResetAfter != 45*time.Second+time.Minute {
			t.Fatalf("ResetAfter = %v, want 1m45s", res.ResetAfter)
		}
	}
	if res := mustTake(t, l, "c"); res.Allowed || res.Remaining != 0 {
		t.Fatalf("Take = %+v, want denied with Remaining 0", res)
	}
}

// TestSlidingWindow_RemainingMatchesWhatIsAllowed checks Remaining against
// the limiter's own decisions at many points in time: after any allowed
// request, exactly Remaining further requests at the same instant succeed.
func TestSlidingWindow_RemainingMatchesWhatIsAllowed(t *testing.T) {
	const limit = 7
	for _, prev := range []int{0, 1, 3, 7} {
		for _, offset := range []time.Duration{0, time.Nanosecond, 7 * time.Second, 20 * time.Second, 30 * time.Second, 59 * time.Second} {
			l, clock := newSlidingTestLimiter(t, limit)
			for i := 0; i < prev; i++ {
				mustTake(t, l, "c")
			}
			clock.Advance(time.Minute + offset)

			res := mustTake(t, l, "c")
			if !res.Allowed {
				continue // nothing to check: the window is still full
			}
			further := 0
			for mustTake(t, l, "c").Allowed {
				further++
			}
			if res.Remaining != further {
				t.Errorf("prev=%d offset=%v: Remaining = %d, but %d more requests were allowed", prev, offset, res.Remaining, further)
			}
		}
	}
}

func TestSlidingWindow_ResetAfterWithOnlyPreviousWindow(t *testing.T) {
	l, clock := newSlidingTestLimiter(t, 2)
	mustTake(t, l, "c")
	mustTake(t, l, "c")
	// At the start of the next window the previous one weighs 1: denied with
	// nothing in the current window, so only the 60s left in it remain.
	clock.Advance(time.Minute)
	res := mustTake(t, l, "c")
	if res.Allowed || res.Remaining != 0 || res.ResetAfter != time.Minute {
		t.Fatalf("Take = %+v, want denied, Remaining 0, ResetAfter 1m", res)
	}
	// Waiting ResetAfter fully resets the client.
	clock.Advance(res.ResetAfter)
	if res := mustTake(t, l, "c"); !res.Allowed || res.Remaining != 1 {
		t.Fatalf("after ResetAfter: %+v, want allowed with Remaining 1", res)
	}
}

func TestSlidingWindow_SmoothsWindowBoundary(t *testing.T) {
	// A fixed window allows 2*max around a boundary (max at the end of one
	// window, max at the start of the next). The sliding counter must not.
	l, clock := newSlidingTestLimiter(t, 10)
	clock.Advance(59 * time.Second)
	for i := 0; i < 10; i++ {
		l.Allow(ctx, "c")
	}
	clock.Advance(2 * time.Second) // 1s into the next window
	allowed := 0
	for i := 0; i < 10; i++ {
		if l.Allow(ctx, "c") {
			allowed++
		}
	}
	if allowed > 1 {
		t.Fatalf("allowed %d requests right after the boundary, want at most 1", allowed)
	}
}

func TestSlidingWindow_Concurrent(t *testing.T) {
	l, _ := newSlidingTestLimiter(t, 10)
	var n atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Allow(ctx, "c") {
				n.Add(1)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 10 {
		t.Fatalf("allowed %d, want 10", n.Load())
	}
}

func TestSlidingWindow_Reset(t *testing.T) {
	l, _ := newSlidingTestLimiter(t, 1)
	l.Allow(ctx, "c")
	if err := l.Reset(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow(ctx, "c") {
		t.Fatal("denied after Reset")
	}
}
