# redisstore

A Redis-backed store for
[github.com/luk3skyw4lker/rate-limiter](../../README.md), so that every
instance of your application shares the same rate limits. It is a separate Go
module, so users of the core module do not depend on go-redis.

`*redisstore.Store` implements both `store.FixedWindowStore` and
`store.SlidingWindowStore`, with the same semantics as `store.InMemoryStore`.

## Install

```sh
go get github.com/luk3skyw4lker/rate-limiter/store/redisstore
```

## Usage

```go
import (
	"github.com/redis/go-redis/v9"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
	"github.com/luk3skyw4lker/rate-limiter/store/redisstore"
)

client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
defer client.Close()

limiter, err := ratelimiter.NewSlidingWindow(100, time.Minute,
	ratelimiter.WithStore(redisstore.New(client)),
)
if err != nil {
	return err
}
http.Handle("/", limiter.Middleware(yourHandler))
```

`ratelimiter.New` (fixed window) and the `limiters` package work the same way.

`redisstore.New` takes any `redis.UniversalClient`: `*redis.Client`,
`*redis.ClusterClient`, a Sentinel failover client, or `redis.NewUniversalClient`.

Options:

- `redisstore.WithPrefix(p)`: prefix for every key (default `"ratelimit:"`).
  Give limiters that share a database but must not share counts different
  prefixes.

## Behaviour

- **Atomic.** Each operation is a single Lua script (sent with `EVALSHA`, and
  falling back to `EVAL` when the script is not cached), so concurrent requests
  from any number of application servers are counted exactly.
- **Server time.** Time comes from the Redis server, through key expiry for the
  fixed window and the `TIME` command for the sliding window, never from the
  application. Servers whose clocks disagree still make consistent decisions.
- **Redis Cluster.** Each script touches one key. A client key `k` maps to
  `<prefix>{k}:fixed` and `<prefix>{k}:sliding`. The braces are a hash tag, so
  both keys live in the same slot and `Reset` deletes them with one `DEL`.
  (If the hash tag would be empty, as for the key `""`, `Reset` sends one `DEL`
  per key.)
- **Self-cleaning.** Keys expire on their own once they can no longer affect a
  decision: fixed window keys at the end of their window, sliding window keys
  at the end of the window after the last one with an allowed request.
- **Context.** Every call passes its `context.Context` to go-redis, so deadlines
  and cancellation apply.
- **Close does not close the client.** `Store.Close` (and so `Limiter.Close`)
  does nothing. The store does not own the client you pass to `New`, so close
  the client yourself.

### Precision

- Fixed window: windows are rounded up to a whole millisecond (they are key
  expiries), and `ResetAfter` has millisecond resolution.
- Sliding window: the server clock is read in microseconds, and windows are
  rounded up to a whole microsecond. Apart from that, the decision, `Estimate`,
  `RetryAfter` and `ResetAfter` are computed with the same floating-point
  operations as `store.InMemoryStore` (in nanoseconds), so they match it for
  the same instant. The one exception is that `RetryAfter` can differ by 1ns,
  because on some platforms (such as arm64) Go fuses a multiply and an add
  into one instruction and Lua does not.

## Requirements

Redis 5.0 or later. The sliding window script calls `TIME` before writing,
which needs scripts to be replicated by their effects; that is the default
from Redis 5. The tests run against Redis 7.

## Running the tests

The tests need a Redis server at `REDIS_ADDR` (there is no default, so they never touch a Redis you run for something else) and
skip if they cannot reach one:

```sh
docker run -d --rm --name rl-redis-test -p 6390:6379 redis:7-alpine
REDIS_ADDR=localhost:6390 REDIS_DISPOSABLE=1 go test -race ./...
docker stop rl-redis-test
```

Each test uses its own random key prefix and deletes its keys afterwards.
`REDIS_DISPOSABLE=1` additionally runs a test that executes `SCRIPT FLUSH`,
which clears the script cache of the whole server, so set it only for a Redis
used just for the tests. `REDIS_REQUIRED=1`, set in CI, makes the tests fail
rather than skip when Redis is unreachable.

## Releasing

This module is versioned separately from the core module, with tags of the
form `store/redisstore/vX.Y.Z`. It depends on a released core version, not on
the code next to it, so when a change needs a new core API:

1. Release the core module first (`vX.Y.Z`).
2. In `store/redisstore`, bump the requirement (`go get
   github.com/luk3skyw4lker/rate-limiter@vX.Y.Z && go mod tidy`), run the tests
   against a Redis, and commit.
3. Tag this module from that commit: `store/redisstore/vA.B.C`.

go-redis is pinned to v9.18.0, the newest release that supports Go 1.23. Later
releases require Go 1.24 or newer, so raise the `go` directive before you
upgrade it.
