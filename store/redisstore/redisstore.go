// Package redisstore provides a Redis-backed store for the limiters in
// github.com/luk3skyw4lker/rate-limiter, so that several application servers
// can share rate limits.
//
//	client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	limiter, err := ratelimiter.NewSlidingWindow(100, time.Minute,
//		ratelimiter.WithStore(redisstore.New(client)))
//
// *Store implements store.FixedWindowStore and store.SlidingWindowStore with
// the same semantics as store.InMemoryStore. Every operation is a single Lua
// script that touches a single key, so it is atomic and works with Redis
// Cluster. Time is read from the Redis server (with the TIME command inside
// the sliding window script, and through key expiry for the fixed window), so
// application servers with skewed clocks still agree.
//
// It requires Redis 5.0 or later: scripts that call TIME and then write are
// replicated by effects, which is the default from Redis 5.
package redisstore

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/luk3skyw4lker/rate-limiter/store"
)

// Compile-time checks that *Store implements both store interfaces.
var (
	_ store.FixedWindowStore   = (*Store)(nil)
	_ store.SlidingWindowStore = (*Store)(nil)
)

const defaultPrefix = "ratelimit:"

// Store is a store.FixedWindowStore and store.SlidingWindowStore backed by
// Redis. It is safe for concurrent use.
//
// For a limiter key k it uses two Redis keys, prefix+"{"+k+"}:fixed" (a
// counter) and prefix+"{"+k+"}:sliding" (a hash). The braces make both a
// Redis Cluster hash tag, so they live in the same slot. Both expire on their
// own once they no longer affect any decision.
//
// Precision: the fixed window uses millisecond key expiry, so windows are
// rounded up to a whole millisecond and ResetAfter has millisecond
// resolution. The sliding window reads the server clock in microseconds and
// rounds windows up to a whole microsecond; with that, its decisions,
// Estimate, RetryAfter and ResetAfter are computed with the same arithmetic
// as store.InMemoryStore for the same instant (RetryAfter may differ by 1ns
// where Go fuses floating-point operations).
type Store struct {
	client redis.UniversalClient
	prefix string
}

// Option configures a Store.
type Option func(*Store)

// WithPrefix sets the prefix of every Redis key the store uses. The default
// is "ratelimit:". Use distinct prefixes for limiters that share a Redis
// database but must not share counts.
func WithPrefix(prefix string) Option {
	return func(s *Store) { s.prefix = prefix }
}

// New returns a Store that uses client. Any redis.UniversalClient works:
// *redis.Client, *redis.ClusterClient, a sentinel-backed failover client, or
// *redis.Ring. The store does not take ownership of the client: Close does
// not close it.
func New(client redis.UniversalClient, opts ...Option) *Store {
	s := &Store{client: client, prefix: defaultPrefix}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Store) fixedKey(key string) string {
	return s.prefix + "{" + key + "}:fixed"
}

func (s *Store) slidingKey(key string) string {
	return s.prefix + "{" + key + "}:sliding"
}

// incrementScript implements the fixed window: INCR the counter and, when it
// starts a new window (count 1), set the expiry to the window. The window
// ends when the key expires. A counter without an expiry (which this store
// never writes, but could be left by hand or by a failed write elsewhere)
// would never reset, so it is treated as an expired window.
//
// KEYS[1] counter; ARGV[1] window in milliseconds. Returns {count, pttl}.
var incrementScript = redis.NewScript(`
local count = redis.call('INCR', KEYS[1])
if count == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
local ttl = redis.call('PTTL', KEYS[1])
if ttl < 0 then
  redis.call('SET', KEYS[1], 1, 'PX', ARGV[1])
  count = 1
  ttl = tonumber(ARGV[1])
end
return {count, ttl}
`)

// slidingScript implements the sliding window counter, mirroring
// store.InMemoryStore.TakeSliding. Times are computed in microseconds from
// the server clock (exact in Lua's doubles until the year 2255) and the
// formulas in nanoseconds with the same operations as the Go code, so results
// match it up to floating-point rounding (Go may fuse a multiply and an add
// on some platforms, which can move RetryAfter by 1ns). Redis truncates Lua numbers to integers in replies, so durations
// are returned as integer nanoseconds and the estimate as a string with 17
// significant digits (enough to round-trip a float64).
//
// The hash holds idx (the window index of curr), curr and prev. It is only
// written when a request is allowed; state left behind by an earlier window
// is rolled forward on read, which gives the same result as rolling it on
// write. Its expiry is the end of the window after idx, when neither counter
// can affect an estimate any more.
//
// KEYS[1] hash; ARGV[1] window in microseconds; ARGV[2] limit.
// Returns {allowed (0/1), estimate (string), retryAfter ns, resetAfter ns}.
var slidingScript = redis.NewScript(`
local window_us = tonumber(ARGV[1])
local limit = tonumber(ARGV[2])

local t = redis.call('TIME')
local now_us = tonumber(t[1]) * 1000000 + tonumber(t[2])
local index = math.floor(now_us / window_us)
local elapsed_us = now_us - index * window_us
if elapsed_us < 0 then
  index = index - 1
  elapsed_us = elapsed_us + window_us
elseif elapsed_us >= window_us then
  index = index + 1
  elapsed_us = elapsed_us - window_us
end

local curr, prev = 0, 0
local state = redis.call('HMGET', KEYS[1], 'idx', 'curr', 'prev')
local stored = tonumber(state[1])
if stored then
  if stored == index then
    curr = tonumber(state[2]) or 0
    prev = tonumber(state[3]) or 0
  elseif stored == index - 1 then
    prev = tonumber(state[2]) or 0
  end
end

local w = window_us * 1000
local elapsed = elapsed_us * 1000
local fraction = elapsed / w
local estimate = prev * (1 - fraction) + curr

local allowed = 0
local retry = 0
if limit <= 0 then
  retry = w
elseif estimate < limit then
  curr = curr + 1
  estimate = estimate + 1
  allowed = 1
  redis.call('HSET', KEYS[1], 'idx', index, 'curr', curr, 'prev', prev)
  redis.call('PEXPIRE', KEYS[1], math.ceil((2 * window_us - elapsed_us) / 1000))
else
  local wait
  if curr < limit then
    wait = (1 - (limit - curr) / prev) * w - elapsed
  else
    wait = (w - elapsed) + (1 - limit / curr) * w
  end
  retry = math.ceil(wait) + 1
  if retry < 1 then
    retry = 1
  end
end

local reset = 0
if curr > 0 then
  reset = w - elapsed + w
elseif prev > 0 then
  reset = w - elapsed
end

return {allowed, string.format('%.17g', estimate), retry, reset}
`)

// Increment implements store.FixedWindowStore. A key's window starts at its
// first request. Windows are rounded up to a whole millisecond, and the
// returned resetAfter has millisecond resolution.
func (s *Store) Increment(ctx context.Context, key string, window time.Duration) (int, time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	ms := ceilDiv(window, time.Millisecond)
	vals, err := incrementScript.Run(ctx, s.client, []string{s.fixedKey(key)}, ms).Int64Slice()
	if err != nil {
		return 0, 0, fmt.Errorf("redisstore: increment: %w", err)
	}
	if len(vals) != 2 {
		return 0, 0, fmt.Errorf("redisstore: increment: unexpected reply %v", vals)
	}
	return int(vals[0]), time.Duration(vals[1]) * time.Millisecond, nil
}

// TakeSliding implements store.SlidingWindowStore. Windows are aligned to the
// Unix epoch on the Redis server's clock and rounded up to a whole
// microsecond.
func (s *Store) TakeSliding(ctx context.Context, key string, window time.Duration, limit int) (store.SlidingResult, error) {
	if err := ctx.Err(); err != nil {
		return store.SlidingResult{}, err
	}
	us := ceilDiv(window, time.Microsecond)
	reply, err := slidingScript.Run(ctx, s.client, []string{s.slidingKey(key)}, us, limit).Slice()
	if err != nil {
		return store.SlidingResult{}, fmt.Errorf("redisstore: take sliding: %w", err)
	}
	res, err := parseSliding(reply)
	if err != nil {
		return store.SlidingResult{}, fmt.Errorf("redisstore: take sliding: %w", err)
	}
	return res, nil
}

func parseSliding(reply []any) (store.SlidingResult, error) {
	if len(reply) != 4 {
		return store.SlidingResult{}, fmt.Errorf("unexpected reply %v", reply)
	}
	allowed, ok1 := reply[0].(int64)
	estStr, ok2 := reply[1].(string)
	retry, ok3 := reply[2].(int64)
	reset, ok4 := reply[3].(int64)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return store.SlidingResult{}, fmt.Errorf("unexpected reply %v", reply)
	}
	est, err := strconv.ParseFloat(estStr, 64)
	if err != nil {
		return store.SlidingResult{}, fmt.Errorf("bad estimate %q: %w", estStr, err)
	}
	return store.SlidingResult{
		Allowed:    allowed == 1,
		Estimate:   est,
		RetryAfter: time.Duration(retry),
		ResetAfter: time.Duration(reset),
	}, nil
}

// Reset implements store.Store. It deletes both the fixed and the sliding
// window state for key.
func (s *Store) Reset(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fixed, sliding := s.fixedKey(key), s.slidingKey(key)
	var err error
	if sameSlot(fixed, sliding) {
		err = s.client.Del(ctx, fixed, sliding).Err()
	} else {
		// Only for keys whose hash tag is empty (such as ""), which Redis
		// Cluster may place in different slots: delete them one by one.
		if err = s.client.Del(ctx, fixed).Err(); err == nil {
			err = s.client.Del(ctx, sliding).Err()
		}
	}
	if err != nil {
		return fmt.Errorf("redisstore: reset: %w", err)
	}
	return nil
}

// Close implements store.Store. It does nothing: the store does not own the
// client passed to New, so it does not close it. Close the client yourself
// when you no longer need it.
func (s *Store) Close() error {
	return nil
}

// ceilDiv returns d/unit rounded up, and at least 1.
func ceilDiv(d, unit time.Duration) int64 {
	n := int64(d / unit)
	if d%unit != 0 {
		n++
	}
	if n < 1 {
		n = 1
	}
	return n
}

// slotKey returns the part of a Redis key that Redis Cluster hashes: the
// hash tag (the text between the first "{" and the first "}" after it) if it
// is non-empty, otherwise the whole key.
func slotKey(key string) string {
	if i := strings.IndexByte(key, '{'); i >= 0 {
		if j := strings.IndexByte(key[i+1:], '}'); j > 0 {
			return key[i+1 : i+1+j]
		}
	}
	return key
}

// sameSlot reports whether Redis Cluster is guaranteed to put a and b in the
// same hash slot.
func sameSlot(a, b string) bool {
	return slotKey(a) == slotKey(b)
}
