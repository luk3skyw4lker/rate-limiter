# Golang Rate Limiter
A lightweight and efficient rate limiter implemented in Go, designed to control the rate of incoming HTTP requests. This project provides middleware and utility functions for request throttling, making it suitable for APIs, web servers, and Go applications that need to prevent abuse and ensure fair resource usage.

## Features

- Implements the fixed window algorithm for rate limiting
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

### Options

- `ratelimiter.WithKeyFunc(f)`: how the middleware identifies clients (default `ratelimiter.RemoteIP`).
- `ratelimiter.WithStore(s)`: use a custom `store.Store` instead of the in-memory store.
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

## License

MIT
