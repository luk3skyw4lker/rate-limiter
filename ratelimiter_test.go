package ratelimiter_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

var ctx = context.Background()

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

// wantResponse checks the status and rate limit headers of rec. An empty
// retryAfter means the header must be absent.
func wantResponse(t *testing.T, rec *httptest.ResponseRecorder, code int, limit, remaining, reset, retryAfter string) {
	t.Helper()
	if rec.Code != code {
		t.Fatalf("status = %d, want %d", rec.Code, code)
	}
	for name, want := range map[string]string{
		"RateLimit-Limit":     limit,
		"RateLimit-Remaining": remaining,
		"RateLimit-Reset":     reset,
	} {
		if got := rec.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	got, present := rec.Header()["Retry-After"]
	switch {
	case retryAfter == "" && present:
		t.Errorf("unexpected Retry-After %q", got)
	case retryAfter != "" && (len(got) != 1 || got[0] != retryAfter):
		t.Errorf("Retry-After = %q, want %q", got, retryAfter)
	}
}

func TestMiddleware_FixedWindowHeadersAnd429(t *testing.T) {
	clk := newFakeClock()
	l := ratelimiter.MustNew(2, time.Minute, ratelimiter.WithClock(clk.Now))
	defer l.Close()

	var calls int
	h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		okHandler.ServeHTTP(w, r)
	}))

	rec := do(h, "203.0.113.7:1234", nil)
	wantResponse(t, rec, http.StatusOK, "2", "1", "60", "")
	if rec.Body.String() != "ok" {
		t.Fatalf("body = %q, want ok", rec.Body.String())
	}
	clk.Advance(10 * time.Second)
	wantResponse(t, do(h, "203.0.113.7:1234", nil), http.StatusOK, "2", "0", "50", "")

	wantResponse(t, do(h, "203.0.113.7:1234", nil), http.StatusTooManyRequests, "2", "0", "50", "50")
	if calls != 2 {
		t.Fatalf("next handler called %d times, want 2", calls)
	}

	// Fractional seconds round up in both headers.
	clk.Advance(34*time.Second + 500*time.Millisecond) // 15.5s left
	wantResponse(t, do(h, "203.0.113.7:1234", nil), http.StatusTooManyRequests, "2", "0", "16", "16")

	clk.Advance(15*time.Second + 500*time.Millisecond)
	wantResponse(t, do(h, "203.0.113.7:1234", nil), http.StatusOK, "2", "1", "60", "")
}

func TestMiddleware_SlidingWindowHeadersAnd429(t *testing.T) {
	clock := newFakeClock()
	clock.t = clock.t.Truncate(time.Minute).Add(time.Minute) // align to a window start
	l := ratelimiter.MustNewSlidingWindow(2, time.Minute, ratelimiter.WithClock(clock.Now))
	defer l.Close()
	h := l.Middleware(okHandler)

	// ResetAfter: the rest of this window (60s) plus one more window.
	wantResponse(t, do(h, "192.0.2.1:1234", nil), http.StatusOK, "2", "1", "120", "")
	wantResponse(t, do(h, "192.0.2.1:1234", nil), http.StatusOK, "2", "0", "120", "")

	clock.Advance(15 * time.Second)
	// curr == limit, 15s in: the client must wait the 45s left in the window
	// (plus the strict-inequality nanosecond, rounded up to a second). Its
	// usage fully resets 45s + 60s from now.
	wantResponse(t, do(h, "192.0.2.1:1234", nil), http.StatusTooManyRequests, "2", "0", "105", "46")

	// Two windows later the client is fully allowed again.
	clock.Advance(2 * time.Minute)
	wantResponse(t, do(h, "192.0.2.1:1234", nil), http.StatusOK, "2", "1", "105", "")
}

func TestMiddleware_RetryAfterIsAtLeastOneSecond(t *testing.T) {
	clock := newFakeClock()
	clock.t = clock.t.Truncate(time.Minute).Add(time.Minute)
	l := ratelimiter.MustNewSlidingWindow(1, time.Minute, ratelimiter.WithClock(clock.Now))
	defer l.Close()
	h := l.Middleware(okHandler)

	do(h, "192.0.2.1:1", nil)
	// At the next boundary the previous request still weighs 1: denied, and
	// the exact wait is a single nanosecond.
	clock.Advance(time.Minute)
	wantResponse(t, do(h, "192.0.2.1:1", nil), http.StatusTooManyRequests, "1", "0", "60", "1")
}

// failingStore implements both store algorithms and fails every call.
type failingStore struct{}

var errBroken = errors.New("store is broken")

func (failingStore) Reset(context.Context, string) error { return errBroken }
func (failingStore) Close() error                        { return nil }
func (failingStore) Increment(context.Context, string, time.Duration) (int, time.Duration, error) {
	return 0, 0, errBroken
}
func (failingStore) TakeSliding(context.Context, string, time.Duration, int) (store.SlidingResult, error) {
	return store.SlidingResult{}, errBroken
}

func TestMiddleware_StoreErrorIs500(t *testing.T) {
	for name, newLimiter := range map[string]func(int, time.Duration, ...ratelimiter.Option) (*ratelimiter.Limiter, error){
		"fixed":   ratelimiter.New,
		"sliding": ratelimiter.NewSlidingWindow,
	} {
		t.Run(name, func(t *testing.T) {
			l, err := newLimiter(5, time.Minute, ratelimiter.WithStore(failingStore{}))
			if err != nil {
				t.Fatal(err)
			}
			called := false
			h := l.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
			if rec := do(h, "192.0.2.1:1", nil); rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", rec.Code)
			}
			if called {
				t.Fatal("next handler called despite store error")
			}
			if l.Allow(ctx, "k") {
				t.Fatal("Allow returned true on store error")
			}
		})
	}
}

func TestMiddleware_UsesRequestContext(t *testing.T) {
	l := ratelimiter.MustNew(5, time.Minute)
	defer l.Close()
	h := l.Middleware(okHandler)

	reqCtx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(reqCtx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("cancelled request: status = %d, want 500", rec.Code)
	}
}

func TestMiddleware_KeysByClientIP(t *testing.T) {
	l := ratelimiter.MustNew(1, time.Minute)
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
	l := ratelimiter.MustNew(1, time.Minute)
	defer l.Close()
	h := l.Middleware(okHandler)

	do(h, "198.51.100.1:1111", http.Header{"X-Forwarded-For": {"10.0.0.1"}})
	rec := do(h, "198.51.100.1:1111", http.Header{"X-Forwarded-For": {"10.0.0.2"}})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For bypassed the limit: got %d, want 429", rec.Code)
	}
}

func TestMiddleware_CustomKeyFunc(t *testing.T) {
	l := ratelimiter.MustNew(1, time.Minute, ratelimiter.WithKeyFunc(func(r *http.Request) string {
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
	for name, newLimiter := range map[string]func(int, time.Duration, ...ratelimiter.Option) *ratelimiter.Limiter{
		"fixed":   ratelimiter.MustNew,
		"sliding": ratelimiter.MustNewSlidingWindow,
	} {
		t.Run(name, func(t *testing.T) {
			l := newLimiter(max, time.Hour)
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
		})
	}
}

func TestLimiter_Take(t *testing.T) {
	clk := newFakeClock()
	l := ratelimiter.MustNew(2, time.Minute, ratelimiter.WithClock(clk.Now))
	defer l.Close()

	var res ratelimiter.Result
	res, err := l.Take(ctx, "k")
	if want := (ratelimiter.Result{Allowed: true, Limit: 2, Remaining: 1, ResetAfter: time.Minute}); err != nil || res != want {
		t.Fatalf("Take = %+v, %v; want %+v", res, err, want)
	}
	l.Take(ctx, "k")
	clk.Advance(20 * time.Second)
	res, err = l.Take(ctx, "k")
	if want := (ratelimiter.Result{Limit: 2, RetryAfter: 40 * time.Second, ResetAfter: 40 * time.Second}); err != nil || res != want {
		t.Fatalf("Take = %+v, %v; want %+v", res, err, want)
	}
}

func TestLimiter_CancelledContext(t *testing.T) {
	l := ratelimiter.MustNew(1, time.Minute)
	defer l.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Take(cancelled, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Take err = %v, want context.Canceled", err)
	}
	if l.Allow(cancelled, "k") {
		t.Fatal("Allow returned true with a cancelled context")
	}
	if err := l.Reset(cancelled, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reset err = %v, want context.Canceled", err)
	}
}

// fixedOnlyStore supports only the fixed window algorithm.
type fixedOnlyStore struct{ *store.InMemoryStore }

func (s fixedOnlyStore) TakeSliding() {} // shadows the promoted method with an incompatible one

func TestConstructors_Errors(t *testing.T) {
	cases := []struct {
		name string
		new  func() (*ratelimiter.Limiter, error)
		want error
	}{
		{"New zero window", func() (*ratelimiter.Limiter, error) { return ratelimiter.New(1, 0) }, ratelimiter.ErrInvalidWindow},
		{"New negative limit", func() (*ratelimiter.Limiter, error) { return ratelimiter.New(-1, time.Minute) }, ratelimiter.ErrInvalidLimit},
		{"NewSlidingWindow negative window", func() (*ratelimiter.Limiter, error) { return ratelimiter.NewSlidingWindow(1, -time.Second) }, ratelimiter.ErrInvalidWindow},
		{"NewSlidingWindow negative limit", func() (*ratelimiter.Limiter, error) { return ratelimiter.NewSlidingWindow(-1, time.Minute) }, ratelimiter.ErrInvalidLimit},
		{"NewSlidingWindow fixed-only store", func() (*ratelimiter.Limiter, error) {
			return ratelimiter.NewSlidingWindow(1, time.Minute, ratelimiter.WithStore(fixedOnlyStore{store.NewInMemoryStore()}))
		}, ratelimiter.ErrUnsupportedStore},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, err := tc.new()
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want errors.Is(err, %v)", err, tc.want)
			}
			if l != nil {
				t.Fatal("got a non-nil Limiter with an error")
			}
		})
	}
	// The same store works with the fixed window.
	if _, err := ratelimiter.New(1, time.Minute, ratelimiter.WithStore(fixedOnlyStore{store.NewInMemoryStore()})); err != nil {
		t.Fatalf("New with fixed-only store: %v", err)
	}
}

func TestMustConstructors_PanicOnError(t *testing.T) {
	for name, f := range map[string]func(){
		"MustNew":              func() { ratelimiter.MustNew(1, 0) },
		"MustNewSlidingWindow": func() { ratelimiter.MustNewSlidingWindow(-1, time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				err, ok := r.(error)
				if !ok {
					t.Fatalf("recovered %v, want an error", r)
				}
				if !errors.Is(err, ratelimiter.ErrInvalidWindow) && !errors.Is(err, ratelimiter.ErrInvalidLimit) {
					t.Fatalf("panic value %v does not wrap a config error", err)
				}
			}()
			f()
		})
	}
}

func TestWithStore(t *testing.T) {
	clk := newFakeClock()
	s := store.NewInMemoryStore(store.WithClock(clk.Now))
	l := ratelimiter.MustNew(1, time.Minute, ratelimiter.WithStore(s))
	defer l.Close()

	if !l.Allow(ctx, "k") || l.Allow(ctx, "k") {
		t.Fatal("expected first allowed, second denied")
	}
	// The supplied store holds the state.
	if err := s.Reset(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow(ctx, "k") {
		t.Fatal("expected allowed after resetting the supplied store")
	}
}

func TestLimiter_Reset(t *testing.T) {
	for name, newLimiter := range map[string]func(int, time.Duration, ...ratelimiter.Option) *ratelimiter.Limiter{
		"fixed":   ratelimiter.MustNew,
		"sliding": ratelimiter.MustNewSlidingWindow,
	} {
		t.Run(name, func(t *testing.T) {
			l := newLimiter(1, time.Minute)
			defer l.Close()
			l.Allow(ctx, "k")
			if l.Allow(ctx, "k") {
				t.Fatal("expected denied")
			}
			if err := l.Reset(ctx, "k"); err != nil {
				t.Fatal(err)
			}
			if !l.Allow(ctx, "k") {
				t.Fatal("expected allowed after Reset")
			}
		})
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
