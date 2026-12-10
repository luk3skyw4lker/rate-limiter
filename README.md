# Golang Rate Limiter
A lightweight and efficient rate limiter implemented in Go, designed to control the rate of incoming HTTP requests. This project provides middleware and utility functions for request throttling, making it suitable for APIs, web servers, and Go applications that need to prevent abuse and ensure fair resource usage.

## Features

- Fixed window and sliding window (counter) algorithms
- Simple integration with HTTP handlers as middleware
- In-memory storage backend for fast performance, safe for concurrent use
- Expired client entries are evicted automatically
- Pluggable storage through the `store.Store` interface

## Getting Started

Install the package:

```bash
go get github.com/luk3skyw4lker/rate-limiter
```

Import and use in your project (the package name is `ratelimiter`):

```go
import "github.com/luk3skyw4lker/rate-limiter"
```

## Usage

```go
limiter := ratelimiter.New(5, time.Minute) // 5 requests per minute
http.Handle("/", limiter.Middleware(yourHandler))
```

Each client may make up to 5 requests per one-minute window; the window
starts at the client's first request and the count resets when it ends.
Requests over the limit receive `429 Too Many Requests` with a `Retry-After`
header giving the number of seconds until the window resets.

You can also check limits directly, without the middleware:

```go
if !limiter.Allow(userID) {
	// reject
}
```

### Clients behind a proxy

By default, clients are identified by the IP address in `r.RemoteAddr`.
`X-Forwarded-For` and similar headers are **not** trusted, because any client
can set them to bypass the limit.

If your server runs behind a reverse proxy or load balancer, `RemoteAddr` is
the proxy's address and all clients would share one limit. In that case, pass
a `KeyFunc` that reads the header your proxy sets, but only if the proxy
overwrites that header so clients cannot forge it:

```go
limiter := ratelimiter.New(5, time.Minute,
	ratelimiter.WithKeyFunc(func(r *http.Request) string {
		return r.Header.Get("X-Real-IP") // set by your trusted proxy
	}),
)
```

A `KeyFunc` can also key by something other than IP, such as an API key or
user ID.

### Sliding window

`ratelimiter.New` uses a fixed window: a client can send `maxCount` requests at
the end of one window and `maxCount` more at the start of the next. Use
`NewSlidingWindow` to smooth that out:

```go
limiter := ratelimiter.NewSlidingWindow(100, time.Minute) // ~100 requests in any minute
http.Handle("/", limiter.Middleware(yourHandler))
```

It uses the sliding window counter algorithm: the previous window's count is
weighted by how much of it still overlaps the last `window`, so a request is
allowed while `prev*(1-elapsed/window) + curr < maxCount`. It keeps two counters
per client, and requests it denies are not counted, so a client that floods the
limiter still gets its share once it slows down. `Retry-After` is the time until
a request would be allowed again.

### Options

- `ratelimiter.WithKeyFunc(f)`: how the middleware identifies clients (default `ratelimiter.RemoteIP`).
- `ratelimiter.WithStore(s)`: use a custom `store.Store` instead of the in-memory store. With `NewSlidingWindow` it must implement `store.SlidingStore`.
- `ratelimiter.WithClock(now)`: override the time source (useful in tests).

Call `limiter.Close()` when you are done with the limiter to close its store.

### Lower-level packages

The `limiters` and `store` packages can be used directly:

```go
l := limiters.NewFixedWindowLimiter(config.Config{
	MaxCount: 5,
	Window:   time.Minute,
	Store:    store.NewInMemoryStore(),
})
allowed := l.Allow("client-id")

s := limiters.NewSlidingWindowLimiter(config.Config{MaxCount: 5, Window: time.Minute})
allowed, retryAt, err := s.Take("client-id")
```

A custom store implements:

```go
type Store interface {
	Increment(clientId string, window time.Duration) (count int, resetAt time.Time, err error)
	Reset(clientId string) error
	Close() error
}
```

`Increment` must be atomic: it records one request and returns the count in
the client's current window, starting a new window if the previous one has
ended.

To work with the sliding window limiter, a store also implements
`store.SlidingStore`:

```go
type SlidingStore interface {
	Store
	TakeSliding(clientId string, window time.Duration, maxCount int) (allowed bool, retryAfter time.Duration, err error)
}
```

`TakeSliding` must be atomic: it decides whether the request fits and records it
only if it does. `store.InMemoryStore` implements both interfaces.

## License

MIT
