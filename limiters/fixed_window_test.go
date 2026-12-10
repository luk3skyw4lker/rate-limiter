package limiters

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

func newFixedTestLimiter(t *testing.T, limit int) (*FixedWindowLimiter, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	l, err := NewFixedWindowLimiter(config.Config{
		MaxCount: limit,
		Window:   time.Minute,
		Store:    store.NewInMemoryStore(store.WithClock(clk.Now)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, clk
}

func TestFixedWindow_ConcurrentAllowExactlyMaxCount(t *testing.T) {
	const maxCount = 10
	const goroutines = 100
	l, _ := newFixedTestLimiter(t, maxCount)

	var allowed atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if l.Allow(ctx, "client") {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := allowed.Load(); got != maxCount {
		t.Fatalf("allowed = %d, want exactly %d", got, maxCount)
	}
}

func TestFixedWindow_ResetsAfterWindow(t *testing.T) {
	l, clk := newFixedTestLimiter(t, 2)

	if !l.Allow(ctx, "c") || !l.Allow(ctx, "c") {
		t.Fatal("first two requests should be allowed")
	}
	if l.Allow(ctx, "c") {
		t.Fatal("third request should be denied")
	}

	clk.Advance(59 * time.Second)
	if l.Allow(ctx, "c") {
		t.Fatal("request inside the same window should be denied")
	}

	clk.Advance(time.Second)
	if !l.Allow(ctx, "c") {
		t.Fatal("request in a new window should be allowed")
	}
}

func TestFixedWindow_TakeResult(t *testing.T) {
	l, clk := newFixedTestLimiter(t, 3)

	for i, wantRemaining := range []int{2, 1, 0} {
		res, err := l.Take(ctx, "c")
		if err != nil {
			t.Fatal(err)
		}
		want := Result{Allowed: true, Limit: 3, Remaining: wantRemaining, ResetAfter: time.Minute - time.Duration(i)*10*time.Second}
		if res != want {
			t.Fatalf("request %d: Take = %+v, want %+v", i+1, res, want)
		}
		clk.Advance(10 * time.Second)
	}

	// 30s into the window: denied, and both waits are the 30s left.
	res, err := l.Take(ctx, "c")
	if err != nil {
		t.Fatal(err)
	}
	want := Result{Allowed: false, Limit: 3, Remaining: 0, RetryAfter: 30 * time.Second, ResetAfter: 30 * time.Second}
	if res != want {
		t.Fatalf("denied Take = %+v, want %+v", res, want)
	}

	// Remaining never goes negative however far over the limit the client is.
	l.Take(ctx, "c")
	if res, _ := l.Take(ctx, "c"); res.Remaining != 0 {
		t.Fatalf("Remaining = %d well over the limit, want 0", res.Remaining)
	}

	// Waiting RetryAfter is enough.
	clk.Advance(30 * time.Second)
	if res, _ := l.Take(ctx, "c"); !res.Allowed || res.Remaining != 2 || res.ResetAfter != time.Minute {
		t.Fatalf("after RetryAfter: %+v, want allowed with Remaining 2 and ResetAfter 1m", res)
	}
}

func TestFixedWindow_Reset(t *testing.T) {
	l, _ := newFixedTestLimiter(t, 1)
	if !l.Allow(ctx, "c") {
		t.Fatal("first request should be allowed")
	}
	if l.Allow(ctx, "c") {
		t.Fatal("second request should be denied")
	}
	if err := l.Reset(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow(ctx, "c") {
		t.Fatal("request after Reset should be allowed")
	}
}
