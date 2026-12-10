// Package ratelimiter provides fixed window and sliding window rate limiters
// with HTTP middleware.
//
//	limiter := ratelimiter.MustNew(5, time.Minute) // 5 requests per minute
//	http.Handle("/", limiter.Middleware(yourHandler))
//
// New uses a fixed window, which lets a client send up to twice the limit
// around a window boundary. NewSlidingWindow smooths that out.
//
// By default clients are identified by the IP address in
// http.Request.RemoteAddr. Behind a reverse proxy or load balancer that is
// the proxy's address; use WithKeyFunc to derive the key from a header your
// proxy sets, and only if clients cannot set that header themselves.
//
// Limiter.Take reports a Result (an alias of limiters.Result) with the
// remaining allowance and how long to wait; Middleware turns it into
// RateLimit-* and Retry-After response headers.
package ratelimiter

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/limiters"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

// Result is the outcome of Limiter.Take. See limiters.Result for the meaning
// of each field and limiters.FixedWindowLimiter and
// limiters.SlidingWindowLimiter for how each algorithm fills it in.
type Result = limiters.Result

// Errors returned by New and NewSlidingWindow (and the panic values of
// MustNew and MustNewSlidingWindow). They are the same values as the
// corresponding errors in package limiters and are wrapped with details, so
// test for them with errors.Is.
var (
	// ErrInvalidWindow means the window is not positive.
	ErrInvalidWindow = limiters.ErrInvalidWindow
	// ErrInvalidLimit means the limit is negative.
	ErrInvalidLimit = limiters.ErrInvalidLimit
	// ErrUnsupportedStore means the store passed with WithStore does not
	// implement the interface the algorithm needs: store.FixedWindowStore for
	// New, store.SlidingWindowStore for NewSlidingWindow.
	ErrUnsupportedStore = limiters.ErrUnsupportedStore
)

// KeyFunc returns the key that identifies the client making a request.
type KeyFunc func(r *http.Request) string

// RemoteIP returns the IP address from r.RemoteAddr, without the port. If
// RemoteAddr has no port it is returned unchanged. It is the default KeyFunc.
// It does not consult X-Forwarded-For or similar headers.
func RemoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Limiter is a rate limiter with HTTP middleware. It is safe for concurrent
// use.
type Limiter struct {
	limiter limiters.Limiter
	keyFunc KeyFunc
}

type options struct {
	store   store.Store
	keyFunc KeyFunc
	now     func() time.Time
}

// Option configures a Limiter.
type Option func(*options)

// WithStore sets the store that keeps per-client state. It must implement
// store.FixedWindowStore for New and store.SlidingWindowStore for
// NewSlidingWindow. The default is a new store.InMemoryStore, which
// implements both. Limiter.Close closes the store.
func WithStore(s store.Store) Option {
	return func(o *options) { o.store = s }
}

// WithKeyFunc sets how Middleware identifies clients. The default (and the
// value used if f is nil) is RemoteIP.
func WithKeyFunc(f KeyFunc) Option {
	return func(o *options) {
		if f != nil {
			o.keyFunc = f
		}
	}
}

// WithClock sets the time source of the default in-memory store, mainly for
// tests. It has no effect when a store is supplied with WithStore; configure
// that store's clock instead (for example with store.WithClock). The default
// is time.Now.
func WithClock(now func() time.Time) Option {
	return func(o *options) {
		if now != nil {
			o.now = now
		}
	}
}

// New returns a Limiter that allows limit requests per client in each fixed
// window of the given length (see limiters.FixedWindowLimiter). It returns an
// error wrapping ErrInvalidWindow if window is not positive, ErrInvalidLimit
// if limit is negative, or ErrUnsupportedStore if the store passed with
// WithStore does not implement store.FixedWindowStore.
func New(limit int, window time.Duration, opts ...Option) (*Limiter, error) {
	o := buildOptions(opts)
	l, err := limiters.NewFixedWindowLimiter(config.Config{MaxCount: limit, Window: window, Store: o.store})
	if err != nil {
		return nil, err
	}
	return &Limiter{limiter: l, keyFunc: o.keyFunc}, nil
}

// MustNew is like New but panics with the error if New fails. It is meant
// for limits fixed at compile time.
func MustNew(limit int, window time.Duration, opts ...Option) *Limiter {
	return must(New(limit, window, opts...))
}

// NewSlidingWindow returns a Limiter that allows roughly limit requests per
// client in any period of the given length, using the sliding window counter
// algorithm (see limiters.SlidingWindowLimiter). Requests it denies are not
// counted. It returns an error wrapping ErrInvalidWindow if window is not
// positive, ErrInvalidLimit if limit is negative, or ErrUnsupportedStore if
// the store passed with WithStore does not implement
// store.SlidingWindowStore.
func NewSlidingWindow(limit int, window time.Duration, opts ...Option) (*Limiter, error) {
	o := buildOptions(opts)
	l, err := limiters.NewSlidingWindowLimiter(config.Config{MaxCount: limit, Window: window, Store: o.store})
	if err != nil {
		return nil, err
	}
	return &Limiter{limiter: l, keyFunc: o.keyFunc}, nil
}

// MustNewSlidingWindow is like NewSlidingWindow but panics with the error if
// NewSlidingWindow fails. It is meant for limits fixed at compile time.
func MustNewSlidingWindow(limit int, window time.Duration, opts ...Option) *Limiter {
	return must(NewSlidingWindow(limit, window, opts...))
}

func must(l *Limiter, err error) *Limiter {
	if err != nil {
		panic(err)
	}
	return l
}

func buildOptions(opts []Option) options {
	o := options{keyFunc: RemoteIP, now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	if o.store == nil {
		o.store = store.NewInMemoryStore(store.WithClock(o.now))
	}
	return o
}

// Take records a request for key and reports the outcome. If the store fails
// (including because ctx is done), it returns the error and a Result whose
// Allowed is false.
func (l *Limiter) Take(ctx context.Context, key string) (Result, error) {
	return l.limiter.Take(ctx, key)
}

// Allow records a request for key and reports whether it is within the
// limit. It returns false (fails closed) if the store fails.
func (l *Limiter) Allow(ctx context.Context, key string) bool {
	return l.limiter.Allow(ctx, key)
}

// Reset discards key's current state, allowing it again immediately.
func (l *Limiter) Reset(ctx context.Context, key string) error {
	return l.limiter.Reset(ctx, key)
}

// Close closes the underlying store.
func (l *Limiter) Close() error {
	return l.limiter.Close()
}

// Middleware returns a handler that rate limits requests to next, keyed by
// the Limiter's KeyFunc and using the request's context for store calls.
//
// Every response to a request that was checked, allowed or not, carries
// these headers, in the style of the IETF RateLimit header fields draft
// (draft-ietf-httpapi-ratelimit-headers-06):
//
//   - RateLimit-Limit: the configured limit.
//   - RateLimit-Remaining: Result.Remaining.
//   - RateLimit-Reset: Result.ResetAfter in seconds, rounded up.
//
// Requests over the limit get 429 Too Many Requests and a Retry-After header
// with Result.RetryAfter in seconds, rounded up, and at least 1. If the store
// fails, the request is rejected with 500 Internal Server Error and no rate
// limit headers.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, err := l.limiter.Take(r.Context(), l.keyFunc(r))
		if err != nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("RateLimit-Limit", strconv.Itoa(res.Limit))
		h.Set("RateLimit-Remaining", strconv.Itoa(res.Remaining))
		h.Set("RateLimit-Reset", strconv.Itoa(ceilSeconds(res.ResetAfter)))
		if !res.Allowed {
			h.Set("Retry-After", strconv.Itoa(max(1, ceilSeconds(res.RetryAfter))))
			http.Error(w, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ceilSeconds rounds d up to whole seconds. Negative durations give 0.
func ceilSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}
