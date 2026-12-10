# Golang Rate Limiter
A lightweight and efficient rate limiter implemented in Go, designed to control the rate of incoming HTTP requests. This project provides middleware and utility functions for request throttling, making it suitable for APIs, web servers, and Go applications that need to prevent abuse and ensure fair resource usage.

## Features

- Fixed window and sliding window (counter) algorithms
- Simple integration with HTTP handlers as middleware, with `RateLimit-*` and `Retry-After` headers
- A `Result` with the remaining allowance and exact wait times, for use outside HTTP
- `context.Context` support throughout, ready for networked stores
- In-memory storage backend for fast performance, safe for concurrent use
- Expired client entries are evicted automatically
- Pluggable storage through small, atomic store interfaces

A Redis store, for limits shared across servers, is available as a separate
module: see [Redis store](#redis-store).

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
limiter := ratelimiter.MustNew(5, time.Minute) // 5 requests per minute
defer limiter.Close()
http.Handle("/", limiter.Middleware(yourHandler))
```

Each client may make up to 5 requests per one-minute window; with the default
in-memory store the window starts at the client's first request and the count
resets when it ends.

`MustNew` panics on an invalid configuration, which suits limits fixed in your
code. Use `New` when the values come from configuration:

```go
limiter, err := ratelimiter.New(cfg.Limit, cfg.Window)
if err != nil {
	return err // wraps ratelimiter.ErrInvalidWindow, ErrInvalidLimit or ErrUnsupportedStore
}
```

The errors are wrapped with details, so check them with `errors.Is`.

### Response headers

The middleware sets these headers on every rate-limited response, allowed or
denied, in the style of the IETF
[RateLimit header fields draft](https://datatracker.ietf.org/doc/html/draft-ietf-httpapi-ratelimit-headers-06):

| Header                | Value                                                              |
| --------------------- | ------------------------------------------------------------------ |
| `RateLimit-Limit`     | the configured limit                                               |
| `RateLimit-Remaining` | requests the client may still make right now                       |
| `RateLimit-Reset`     | seconds (rounded up) until the client's usage fully resets         |

Requests over the limit get `429 Too Many Requests` and also a `Retry-After`
header: the seconds (rounded up, at least 1) until a request would be allowed.
If the store fails (or the request's context is cancelled before the store is
consulted), the middleware responds with `500 Internal Server Error`.

### Checking limits directly

`Take` reports the full outcome, and `Allow` just the decision:

```go
res, err := limiter.Take(ctx, userID)
if err != nil {
	// the store failed; Allow would return false (fail closed)
}
if !res.Allowed {
	// reject; res.RetryAfter says how long to wait
}
```

`ratelimiter.Result` (an alias of `limiters.Result`) has these fields:

```go
type Result struct {
	Allowed    bool
	Limit      int           // the configured limit
	Remaining  int           // requests still allowed right now (>= 0)
	RetryAfter time.Duration // when denied: wait until a request would be allowed; 0 when allowed
	ResetAfter time.Duration // time until the client's usage fully resets if it sends nothing more
}
```

All methods that touch the store take a `context.Context` as their first
argument; the middleware passes the request's context.

### Clients behind a proxy

By default, clients are identified by the IP address in `r.RemoteAddr`.
`X-Forwarded-For` and similar headers are **not** trusted, because any client
can set them to bypass the limit.

If your server runs behind a reverse proxy or load balancer, `RemoteAddr` is
the proxy's address and all clients would share one limit. In that case, pass
a `KeyFunc` that reads the header your proxy sets, but only if the proxy
overwrites that header so clients cannot forge it:

```go
limiter := ratelimiter.MustNew(5, time.Minute,
	ratelimiter.WithKeyFunc(func(r *http.Request) string {
		return r.Header.Get("X-Real-IP") // set by your trusted proxy
	}),
)
```

A `KeyFunc` can also key by something other than IP, such as an API key or
user ID.

### Sliding window

`ratelimiter.New` uses a fixed window: a client can send `limit` requests at
the end of one window and `limit` more at the start of the next. Use
`NewSlidingWindow` to smooth that out:

```go
limiter := ratelimiter.MustNewSlidingWindow(100, time.Minute) // ~100 requests in any minute
http.Handle("/", limiter.Middleware(yourHandler))
```

It uses the sliding window counter algorithm over windows aligned to the Unix
epoch: the previous window's count is weighted by how much of it still
overlaps the last `window`, so a request is allowed while
`prev*(1-elapsed/window) + curr < limit`. It keeps two counters per client,
and requests it denies are not counted, so a client that floods the limiter
still gets its share once it slows down.

How each algorithm fills in `Result`:

|              | Fixed window                     | Sliding window                                                                                                              |
| ------------ | -------------------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| `Remaining`  | `max(0, limit - count)`          | `max(0, limit - floor(estimate))`, with the estimate taken after this request: exactly how many more would be allowed now     |
| `RetryAfter` | time left in the window          | exact time until the estimate drops below `limit`                                                                           |
| `ResetAfter` | time left in the window          | rest of the current window plus one more window if it has requests; else rest of the window if the previous one had requests |

### Options

- `ratelimiter.WithKeyFunc(f)`: how the middleware identifies clients (default `ratelimiter.RemoteIP`).
- `ratelimiter.WithStore(s)`: use a custom store instead of the in-memory store. It must implement `store.FixedWindowStore` for `New` and `store.SlidingWindowStore` for `NewSlidingWindow`, or the constructor returns `ErrUnsupportedStore`.
- `ratelimiter.WithClock(now)`: override the default in-memory store's time source (useful in tests).

Call `limiter.Close()` when you are done with the limiter to close its store.

### Lower-level packages

The `limiters` and `store` packages can be used directly. Both limiters
implement `limiters.Limiter`:

```go
l, err := limiters.NewFixedWindowLimiter(config.Config{
	MaxCount: 5,
	Window:   time.Minute,
	Store:    store.NewInMemoryStore(), // nil also means a new in-memory store
})
if err != nil {
	return err
}
res, err := l.Take(ctx, "client-id")
```

### Custom stores

A store implements the base interface plus the interface for each algorithm
it supports:

```go
type Store interface {
	Reset(ctx context.Context, key string) error
	Close() error
}

type FixedWindowStore interface {
	Store
	Increment(ctx context.Context, key string, window time.Duration) (count int, resetAfter time.Duration, err error)
}

type SlidingWindowStore interface {
	Store
	TakeSliding(ctx context.Context, key string, window time.Duration, limit int) (store.SlidingResult, error)
}
```

`Increment` must atomically record one request and return the count in the
key's current window and the time left in it, starting a new window if the
previous one has ended. `TakeSliding` must atomically decide whether the
request fits and record it only if it does. Results are durations rather than
absolute times so a networked store can compute them with its own clock,
avoiding clock skew with the application. `store.InMemoryStore` implements
both interfaces.

### Redis store

[`store/redisstore`](store/redisstore/README.md) is a Redis-backed store that
implements both interfaces, so all instances of your application share the
same limits. It is a separate module, so the core module does not depend on
go-redis:

```sh
go get github.com/luk3skyw4lker/rate-limiter/store/redisstore
```

```go
client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
limiter, err := ratelimiter.NewSlidingWindow(100, time.Minute,
	ratelimiter.WithStore(redisstore.New(client)))
```

Each operation is one atomic Lua script that uses the Redis server's clock,
and it works with Redis Cluster and Sentinel. It needs Redis 5 or later.
`limiter.Close()` does not close the Redis client.

## License

MIT
