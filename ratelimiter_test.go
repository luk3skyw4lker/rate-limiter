package ratelimiter_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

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

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
})

func do(h http.Handler, remoteAddr string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMiddleware_PassesThroughThenReturns429WithRetryAfter(t *testing.T) {
	clk := newFakeClock()
	l := ratelimiter.New(2, time.Minute, ratelimiter.WithClock(clk.Now))
	defer l.Close()

	var calls int
	h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		okHandler.ServeHTTP(w, r)
	}))

	for i := 0; i < 2; i++ {
		rec := do(h, "203.0.113.7:1234", nil)
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("request %d: got %d %q, want 200 ok", i+1, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Retry-After") != "" {
			t.Fatalf("request %d: unexpected Retry-After header", i+1)
		}
	}

	rec := do(h, "203.0.113.7:1234", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want %q", got, "60")
	}
	if calls != 2 {
		t.Fatalf("next handler called %d times, want 2", calls)
	}

	clk.Advance(44*time.Second + 500*time.Millisecond)
	rec = do(h, "203.0.113.7:1234", nil)
	if got := rec.Header().Get("Retry-After"); rec.Code != http.StatusTooManyRequests || got != "16" {
		t.Fatalf("got %d Retry-After=%q, want 429 Retry-After=16 (rounded up)", rec.Code, got)
	}

	clk.Advance(16 * time.Second)
	if rec := do(h, "203.0.113.7:1234", nil); rec.Code != http.StatusOK {
		t.Fatalf("after window: got %d, want 200", rec.Code)
	}
}

func TestMiddleware_KeysByClientIP(t *testing.T) {
	l := ratelimiter.New(1, time.Minute)
	defer l.Close()
	h := l.Middleware(okHandler)

	if rec := do(h, "198.51.100.1:1111", nil); rec.Code != http.StatusOK {
		t.Fatalf("first client: got %d, want 200", rec.Code)
	}
	// Same IP, different port: same client.
	if rec := do(h, "198.51.100.1:2222", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same IP other port: got %d, want 429", rec.Code)
	}
	// Different IP: independent budget.
	if rec := do(h, "198.51.100.2:1111", nil); rec.Code != http.StatusOK {
		t.Fatalf("second client: got %d, want 200", rec.Code)
	}
	// IPv6.
	if rec := do(h, "[2001:db8::1]:443", nil); rec.Code != http.StatusOK {
		t.Fatalf("ipv6 client: got %d, want 200", rec.Code)
	}
	if rec := do(h, "[2001:db8::1]:444", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("ipv6 client again: got %d, want 429", rec.Code)
	}
}

func TestMiddleware_IgnoresXForwardedForByDefault(t *testing.T) {
	l := ratelimiter.New(1, time.Minute)
	defer l.Close()
	h := l.Middleware(okHandler)

	do(h, "198.51.100.1:1111", http.Header{"X-Forwarded-For": {"10.0.0.1"}})
	rec := do(h, "198.51.100.1:1111", http.Header{"X-Forwarded-For": {"10.0.0.2"}})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For bypassed the limit: got %d, want 429", rec.Code)
	}
}

func TestMiddleware_CustomKeyFunc(t *testing.T) {
	l := ratelimiter.New(1, time.Minute, ratelimiter.WithKeyFunc(func(r *http.Request) string {
		return r.Header.Get("X-Real-IP")
	}))
	defer l.Close()
	h := l.Middleware(okHandler)

	if rec := do(h, "10.0.0.1:1", http.Header{"X-Real-Ip": {"203.0.113.1"}}); rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	if rec := do(h, "10.0.0.1:1", http.Header{"X-Real-Ip": {"203.0.113.2"}}); rec.Code != http.StatusOK {
		t.Fatalf("different key: got %d, want 200", rec.Code)
	}
	if rec := do(h, "10.0.0.9:9", http.Header{"X-Real-Ip": {"203.0.113.1"}}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same key: got %d, want 429", rec.Code)
	}
}

func TestMiddleware_ConcurrentRequestsAllowExactlyMax(t *testing.T) {
	const max = 10
	l := ratelimiter.New(max, time.Minute)
	defer l.Close()
	var passed atomic.Int64
	h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		passed.Add(1)
	}))

	var wg sync.WaitGroup
	var limited atomic.Int64
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if do(h, "192.0.2.1:5555", nil).Code == http.StatusTooManyRequests {
				limited.Add(1)
			}
		}()
	}
	wg.Wait()
	if passed.Load() != max || limited.Load() != 100-max {
		t.Fatalf("passed=%d limited=%d, want %d and %d", passed.Load(), limited.Load(), max, 100-max)
	}
}

func TestWithStore(t *testing.T) {
	clk := newFakeClock()
	s := store.NewInMemoryStore(store.WithClock(clk.Now))
	l := ratelimiter.New(1, time.Minute, ratelimiter.WithStore(s), ratelimiter.WithClock(clk.Now))
	defer l.Close()

	if !l.Allow("k") || l.Allow("k") {
		t.Fatal("expected first allowed, second denied")
	}
	// The supplied store holds the state.
	if err := s.Reset(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow("k") {
		t.Fatal("expected allowed after resetting the supplied store")
	}
}

func TestLimiter_Reset(t *testing.T) {
	l := ratelimiter.New(1, time.Minute)
	defer l.Close()
	l.Allow("k")
	if l.Allow("k") {
		t.Fatal("expected denied")
	}
	if err := l.Reset("k"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow("k") {
		t.Fatal("expected allowed after Reset")
	}
}

func TestRemoteIP(t *testing.T) {
	for addr, want := range map[string]string{
		"203.0.113.7:1234":  "203.0.113.7",
		"[2001:db8::1]:443": "2001:db8::1",
		"no-port":           "no-port",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = addr
		if got := ratelimiter.RemoteIP(r); got != want {
			t.Errorf("RemoteIP(%q) = %q, want %q", addr, got, want)
		}
	}
}
