package ratelimiter_test

import (
	"net/http"
	"testing"
	"time"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
)

func TestNewSlidingWindow_MiddlewareLimitsAndSetsRetryAfter(t *testing.T) {
	clock := newFakeClock()
	clock.t = clock.t.Truncate(time.Minute).Add(time.Minute) // align to a window start
	l := ratelimiter.NewSlidingWindow(2, time.Minute, ratelimiter.WithClock(clock.Now))
	defer l.Close()
	h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	for i := 0; i < 2; i++ {
		if rec := do(h, "192.0.2.1:1234", nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d: status %d, want 200", i+1, rec.Code)
		}
	}
	clock.Advance(15 * time.Second)
	rec := do(h, "192.0.2.1:1234", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	// curr == max, 15s in: the client must wait the 45s left in the window
	// (plus the strict-inequality nanosecond, rounded up to a second).
	if got := rec.Header().Get("Retry-After"); got != "46" {
		t.Fatalf("Retry-After = %q, want \"46\"", got)
	}

	// Two windows later the client is fully allowed again.
	clock.Advance(2 * time.Minute)
	if rec := do(h, "192.0.2.1:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("after two windows: status %d, want 200", rec.Code)
	}
}

func TestNewSlidingWindow_AllowAndReset(t *testing.T) {
	l := ratelimiter.NewSlidingWindow(1, time.Minute)
	defer l.Close()
	if !l.Allow("k") || l.Allow("k") {
		t.Fatal("want first allowed, second denied")
	}
	if err := l.Reset("k"); err != nil || !l.Allow("k") {
		t.Fatalf("after Reset: err=%v, want allowed", err)
	}
}
