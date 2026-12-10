// Package ratelimiter provides a fixed window rate limiter with HTTP
// middleware.
//
//	limiter := ratelimiter.New(5, time.Minute) // 5 requests per minute
//	http.Handle("/", limiter.Middleware(yourHandler))
//
// By default clients are identified by the IP address in
// http.Request.RemoteAddr. Behind a reverse proxy or load balancer that is
// the proxy's address; use WithKeyFunc to derive the key from a header your
// proxy sets, and only if clients cannot set that header themselves.
package ratelimiter

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/limiters"
	"github.com/luk3skyw4lker/rate-limiter/store"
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

// Limiter is a fixed window rate limiter. It is safe for concurrent use.
type Limiter struct {
	limiter *limiters.FixedWindowLimiter
	keyFunc KeyFunc
	now     func() time.Time
}

type options struct {
	store   store.Store
	keyFunc KeyFunc
	now     func() time.Time
}

// Option configures a Limiter.
type Option func(*options)

// WithStore sets the store that keeps per-client counts. The default is a
// new store.InMemoryStore. Limiter.Close closes the store.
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

// WithClock sets the time source, mainly for tests. It is used to compute
// Retry-After and, when no store is supplied, by the default in-memory store.
// The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(o *options) {
		if now != nil {
			o.now = now
		}
	}
}

// New returns a Limiter that allows maxCount requests per client in each
// fixed window of the given length. It panics if window is not positive or
// maxCount is negative.
func New(maxCount int, window time.Duration, opts ...Option) *Limiter {
	o := options{keyFunc: RemoteIP, now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	if o.store == nil {
		o.store = store.NewInMemoryStore(store.WithClock(o.now))
	}
	return &Limiter{
		limiter: limiters.NewFixedWindowLimiter(config.Config{
			MaxCount: maxCount,
			Window:   window,
			Store:    o.store,
		}),
		keyFunc: o.keyFunc,
		now:     o.now,
	}
}

// Allow records a request for key and reports whether it is within the
// limit. It returns false if the store fails.
func (l *Limiter) Allow(key string) bool {
	return l.limiter.Allow(key)
}

// Reset discards key's current window, allowing it again immediately.
func (l *Limiter) Reset(key string) error {
	return l.limiter.Reset(key)
}

// Close closes the underlying store.
func (l *Limiter) Close() error {
	return l.limiter.Close()
}

// Middleware returns a handler that rate limits requests to next. Requests
// over the limit get 429 Too Many Requests with a Retry-After header giving
// the seconds until the client's window ends. If the store fails, the
// request is rejected with 500 Internal Server Error.
func (l *Limiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, resetAt, err := l.limiter.Take(l.keyFunc(r))
		if err != nil {
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(resetAt.Sub(l.now()))))
			http.Error(w, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// retryAfterSeconds rounds d up to whole seconds, with a minimum of 1.
func retryAfterSeconds(d time.Duration) int {
	s := int(math.Ceil(d.Seconds()))
	if s < 1 {
		return 1
	}
	return s
}
