package redisstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/limiters"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

// Tests run against a real Redis at REDIS_ADDR. There is deliberately no
// default address, so the tests never touch whatever Redis happens to be
// running locally for another project. If REDIS_ADDR is unset or unreachable
// they are skipped, unless REDIS_REQUIRED is set (as in CI), in which case
// they fail. Every test uses its own random key prefix and
// deletes its keys afterwards. Set REDIS_DISPOSABLE=1 only for a Redis
// dedicated to the tests: it enables a test that runs SCRIPT FLUSH.

// hour is used as the window wherever a test must not depend on wall time:
// windows are epoch-aligned, so a test only misbehaves if it straddles the
// top of an hour, which a sub-second test practically never does.
const hour = time.Hour

var bg = context.Background()

func redisAddr() string { return os.Getenv("REDIS_ADDR") }

// pingRedis checks once whether the test Redis is reachable.
var pingRedis = sync.OnceValue(func() error {
	if redisAddr() == "" {
		return errors.New("REDIS_ADDR is not set")
	}
	client := redis.NewClient(&redis.Options{Addr: redisAddr()})
	defer client.Close()
	ctx, cancel := context.WithTimeout(bg, 2*time.Second)
	defer cancel()
	return client.Ping(ctx).Err()
})

// newClient connects to the test Redis or skips (or fails, if REDIS_REQUIRED
// is set) when it is unreachable.
func newClient(t *testing.T) *redis.Client {
	t.Helper()
	if err := pingRedis(); err != nil {
		msg := "redis not reachable at " + redisAddr() + " (set REDIS_ADDR to point at a Redis server): " + err.Error()
		if os.Getenv("REDIS_REQUIRED") != "" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	return redis.NewClient(&redis.Options{Addr: redisAddr()})
}

// newStore returns a Store using a fresh random prefix whose keys are deleted
// when the test ends, along with its client and prefix.
func newStore(t *testing.T) (*Store, *redis.Client, string) {
	t.Helper()
	client := newClient(t)
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	prefix := "rltest:" + hex.EncodeToString(b[:]) + ":"
	t.Cleanup(func() {
		iter := client.Scan(bg, 0, prefix+"*", 100).Iterator()
		for iter.Next(bg) {
			client.Del(bg, iter.Val())
		}
		if err := iter.Err(); err != nil {
			t.Errorf("cleanup: %v", err)
		}
		client.Close()
	})
	return New(client, WithPrefix(prefix)), client, prefix
}

func increment(t *testing.T, s *Store, key string, window time.Duration) (int, time.Duration) {
	t.Helper()
	n, reset, err := s.Increment(bg, key, window)
	if err != nil {
		t.Fatal(err)
	}
	return n, reset
}

func take(t *testing.T, s *Store, key string, window time.Duration, limit int) store.SlidingResult {
	t.Helper()
	res, err := s.TakeSliding(bg, key, window, limit)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestStore_ImplementsInterfaces(t *testing.T) {
	var _ store.FixedWindowStore = (*Store)(nil)
	var _ store.SlidingWindowStore = (*Store)(nil)
}

func TestKeys_ShareHashSlot(t *testing.T) {
	s := New(redis.NewClient(&redis.Options{}))
	if got, want := s.fixedKey("1.2.3.4"), "ratelimit:{1.2.3.4}:fixed"; got != want {
		t.Fatalf("fixedKey = %q, want %q", got, want)
	}
	if got, want := s.slidingKey("1.2.3.4"), "ratelimit:{1.2.3.4}:sliding"; got != want {
		t.Fatalf("slidingKey = %q, want %q", got, want)
	}
	for key, want := range map[string]bool{
		"1.2.3.4": true,
		"user:42": true,
		"a}b":     true,  // hash tag "a"
		"{a}":     true,  // hash tag "{a"
		"":        false, // "{}" is an empty hash tag: the whole name is hashed
		"}x":      false,
	} {
		if got := sameSlot(s.fixedKey(key), s.slidingKey(key)); got != want {
			t.Errorf("key %q: sameSlot = %v, want %v", key, got, want)
		}
	}
	if !sameSlot(New(nil, WithPrefix("x{")).fixedKey(""), New(nil, WithPrefix("x{")).slidingKey("")) {
		t.Error(`prefix "x{": keys should share the tag "{"`)
	}
}

// --- fixed window ---

func TestIncrement_CountsWithinWindow(t *testing.T) {
	s, _, _ := newStore(t)
	for i := 1; i <= 5; i++ {
		n, reset := increment(t, s, "c", hour)
		if n != i {
			t.Fatalf("request %d: count = %d", i, n)
		}
		if reset <= 0 || reset > hour {
			t.Fatalf("request %d: resetAfter = %v, want in (0, 1h]", i, reset)
		}
	}
	// The first request starts the window, so it reports the whole window.
	if n, reset := increment(t, s, "other", hour); n != 1 || reset != hour {
		t.Fatalf("first request of another key: (%d, %v), want (1, 1h)", n, reset)
	}
}

func TestIncrement_WindowExpires(t *testing.T) {
	s, _, _ := newStore(t)
	const window = 200 * time.Millisecond
	increment(t, s, "c", window)
	if n, _ := increment(t, s, "c", window); n != 2 {
		t.Fatalf("second request: count = %d, want 2", n)
	}
	time.Sleep(window + 50*time.Millisecond)
	if n, reset := increment(t, s, "c", window); n != 1 || reset != window {
		t.Fatalf("after the window: (%d, %v), want (1, %v)", n, reset, window)
	}
}

func TestIncrement_KeyWithoutTTLStartsNewWindow(t *testing.T) {
	s, client, _ := newStore(t)
	// A counter left behind without an expiry (e.g. written by hand) must not
	// block the client forever.
	if err := client.Set(bg, s.fixedKey("c"), 41, 0).Err(); err != nil {
		t.Fatal(err)
	}
	if n, reset := increment(t, s, "c", hour); n != 1 || reset != hour {
		t.Fatalf("got (%d, %v), want (1, 1h)", n, reset)
	}
	if ttl := client.PTTL(bg, s.fixedKey("c")).Val(); ttl <= 0 {
		t.Fatalf("PTTL = %v, want positive", ttl)
	}
}

func TestIncrement_Concurrent(t *testing.T) {
	s, _, _ := newStore(t)
	const n, limit = 100, 10
	var wg sync.WaitGroup
	var within atomic.Int64
	seen := make([]atomic.Bool, n+1)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, _, err := s.Increment(bg, "c", hour)
			if err != nil {
				t.Error(err)
				return
			}
			if c < 1 || c > n || seen[c].Swap(true) {
				t.Errorf("count %d out of range or duplicated", c)
			}
			if c <= limit {
				within.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := within.Load(); got != limit {
		t.Fatalf("%d requests within limit, want %d", got, limit)
	}
}

// --- sliding window ---

func TestTakeSliding_AllowsUpToLimitThenDenies(t *testing.T) {
	s, _, _ := newStore(t)
	for i := 1; i <= 5; i++ {
		res := take(t, s, "c", hour, 5)
		if !res.Allowed {
			t.Fatalf("request %d denied", i)
		}
		if res.Estimate != float64(i) {
			t.Fatalf("request %d: Estimate = %v, want %d", i, res.Estimate, i)
		}
		if res.RetryAfter != 0 {
			t.Fatalf("request %d: RetryAfter = %v, want 0", i, res.RetryAfter)
		}
		if res.ResetAfter <= hour || res.ResetAfter > 2*hour {
			t.Fatalf("request %d: ResetAfter = %v, want in (1h, 2h]", i, res.ResetAfter)
		}
	}
	res := take(t, s, "c", hour, 5)
	if res.Allowed {
		t.Fatal("6th request allowed")
	}
	if res.Estimate != 5 {
		t.Fatalf("denied Estimate = %v, want 5", res.Estimate)
	}
	// curr == limit: the client must wait out the rest of this window (and
	// at the boundary the previous window still weighs 1, hence the +1ns).
	// ResetAfter is the rest of this window plus one window, so the two are
	// tied exactly.
	if want := res.ResetAfter - hour + time.Nanosecond; res.RetryAfter != want {
		t.Fatalf("RetryAfter = %v, want ResetAfter-1h+1ns = %v", res.RetryAfter, want)
	}
}

func TestTakeSliding_DeniedRequestsAreNotCounted(t *testing.T) {
	s, client, _ := newStore(t)
	for i := 0; i < 3; i++ {
		take(t, s, "c", hour, 3)
	}
	for i := 0; i < 10; i++ {
		if take(t, s, "c", hour, 3).Allowed {
			t.Fatal("request over the limit allowed")
		}
	}
	curr, err := client.HGet(bg, s.slidingKey("c"), "curr").Int()
	if err != nil {
		t.Fatal(err)
	}
	if curr != 3 {
		t.Fatalf("stored curr = %d, want 3", curr)
	}
	// With a higher limit the same key is allowed again at once: the denied
	// requests did not count.
	if res := take(t, s, "c", hour, 4); !res.Allowed || res.Estimate != 4 {
		t.Fatalf("with limit 4: %+v, want allowed with Estimate 4", res)
	}
}

func TestTakeSliding_SetsExpiry(t *testing.T) {
	s, client, _ := newStore(t)
	res := take(t, s, "c", hour, 5)
	ttl := client.PTTL(bg, s.slidingKey("c")).Val()
	if ttl <= hour || ttl > 2*hour+time.Millisecond {
		t.Fatalf("PTTL = %v, want in (1h, 2h]", ttl)
	}
	// The key lives exactly as long as it can affect an estimate.
	if d := ttl - res.ResetAfter; d < -5*time.Millisecond || d > 5*time.Millisecond {
		t.Fatalf("PTTL %v differs from ResetAfter %v", ttl, res.ResetAfter)
	}
}

func TestTakeSliding_RetryAfterIsAccurate(t *testing.T) {
	s, _, _ := newStore(t)
	const window = 500 * time.Millisecond
	const limit = 3
	// Start right after a window boundary, so the test does not depend on
	// where in a window it happens to run.
	time.Sleep(window - time.Duration(time.Now().UnixNano()%int64(window)) + 10*time.Millisecond)
	for i := 0; i < limit; i++ {
		if !take(t, s, "c", window, limit).Allowed {
			t.Fatalf("setup request %d denied", i)
		}
	}
	res := take(t, s, "c", window, limit)
	if res.Allowed {
		t.Fatal("request over the limit allowed")
	}
	if res.RetryAfter <= 0 || res.RetryAfter > window {
		t.Fatalf("RetryAfter = %v, want in (0, %v]", res.RetryAfter, window)
	}
	// Retrying well before RetryAfter is still denied ...
	time.Sleep(res.RetryAfter / 2)
	if take(t, s, "c", window, limit).Allowed {
		t.Fatal("allowed halfway through RetryAfter")
	}
	// ... and retrying at RetryAfter (plus slack for clock differences
	// between this machine and Redis) is allowed.
	time.Sleep(res.RetryAfter/2 + 20*time.Millisecond)
	if !take(t, s, "c", window, limit).Allowed {
		t.Fatal("denied after waiting RetryAfter")
	}
}

func TestTakeSliding_ZeroLimitNeverAllows(t *testing.T) {
	s, client, _ := newStore(t)
	for i := 0; i < 3; i++ {
		res := take(t, s, "c", hour, 0)
		if res.Allowed || res.RetryAfter != hour || res.Estimate != 0 || res.ResetAfter != 0 {
			t.Fatalf("limit 0: %+v, want denied with RetryAfter 1h and nothing recorded", res)
		}
	}
	if n := client.Exists(bg, s.slidingKey("c")).Val(); n != 0 {
		t.Fatal("limit 0 created a key")
	}
}

func TestTakeSliding_ClientsAreIndependent(t *testing.T) {
	s, _, _ := newStore(t)
	take(t, s, "a", hour, 1)
	if take(t, s, "a", hour, 1).Allowed {
		t.Fatal("a allowed twice")
	}
	if !take(t, s, "b", hour, 1).Allowed {
		t.Fatal("b denied")
	}
}

func TestTakeSliding_Concurrent(t *testing.T) {
	s, _, _ := newStore(t)
	const n, limit = 100, 10
	var wg sync.WaitGroup
	var allowed atomic.Int64
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.TakeSliding(bg, "c", hour, limit)
			if err != nil {
				t.Error(err)
				return
			}
			if res.Allowed {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != limit {
		t.Fatalf("%d allowed, want %d", got, limit)
	}
}

// TestTakeSliding_PrevWindowWeighted seeds the previous window's count
// directly and checks the decision, estimate and RetryAfter against the
// formula, using ResetAfter to learn exactly where in the window Redis was.
func TestTakeSliding_PrevWindowWeighted(t *testing.T) {
	s, client, _ := newStore(t)
	idx := serverIndex(t, client, hour)
	if err := client.HSet(bg, s.slidingKey("c"), "idx", idx-1, "curr", 100, "prev", 7).Err(); err != nil {
		t.Fatal(err)
	}
	// prev = 100 rolls over from the stored curr; the stored prev (7) is two
	// windows old and must be dropped.
	const limit = 100
	allowed := 0
	var res store.SlidingResult
	for {
		res = take(t, s, "c", hour, limit)
		if !res.Allowed {
			break
		}
		allowed++
		if allowed > limit {
			t.Fatal("never denied")
		}
	}
	if allowed == 0 {
		t.Skip("ran at the very start of an hour; prev weighs 1")
	}
	// curr > 0, so ResetAfter = 2w - elapsed.
	elapsed := 2*hour - res.ResetAfter
	f := float64(elapsed) / float64(hour)
	if want := 100*(1-f) + float64(allowed); math.Abs(res.Estimate-want) > 1e-9 {
		t.Fatalf("Estimate = %v, want %v", res.Estimate, want)
	}
	// The conversion stops Go from fusing the multiply and the subtraction
	// below into one FMA instruction (as it may on arm64), which Lua never
	// does and which can change the result by 1ns.
	target := float64((1 - float64(limit-allowed)/100) * float64(hour))
	want := time.Duration(math.Ceil(target-float64(elapsed))) + 1
	if res.RetryAfter != want {
		t.Fatalf("RetryAfter = %v, want %v", res.RetryAfter, want)
	}
}

// serverIndex returns the index of the epoch-aligned window Redis's clock is
// in.
func serverIndex(t *testing.T, client *redis.Client, window time.Duration) int64 {
	t.Helper()
	now, err := client.Time(bg).Result()
	if err != nil {
		t.Fatal(err)
	}
	return now.UnixNano() / int64(window)
}

// TestTakeSliding_ParityWithInMemory drives the in-memory store (with its
// clock set to Redis's time) and the Redis store with the same requests and
// compares their decisions. The clock is read just before each Redis call,
// so the two see times a fraction of a millisecond apart; with a one-hour
// window that shifts the estimate by ~1e-7, which only matters if it lands
// within that distance of the limit.
func TestTakeSliding_ParityWithInMemory(t *testing.T) {
	s, client, _ := newStore(t)
	var now time.Time
	mem := store.NewInMemoryStore(store.WithClock(func() time.Time { return now }))

	for _, prev := range []int{0, 3, 10, 25} {
		for _, limit := range []int{0, 1, 5, 10, 20} {
			key := "p" + strconv.Itoa(prev) + "l" + strconv.Itoa(limit)
			serverNow, err := client.Time(bg).Result()
			if err != nil {
				t.Fatal(err)
			}
			idx := serverNow.UnixNano() / int64(hour)
			if prev > 0 {
				if err := client.HSet(bg, s.slidingKey(key), "idx", idx-1, "curr", prev, "prev", 0).Err(); err != nil {
					t.Fatal(err)
				}
				// Fill the in-memory store's previous window the same way.
				now = time.Unix(0, (idx-1)*int64(hour))
				for i := 0; i < prev; i++ {
					if !mustTake(t, mem, key, prev+1).Allowed {
						t.Fatal("in-memory setup denied")
					}
				}
			}
			for i := 0; i < limit+3; i++ {
				if now, err = client.Time(bg).Result(); err != nil {
					t.Fatal(err)
				}
				want := mustTake(t, mem, key, limit)
				got := take(t, s, key, hour, limit)
				if got.Allowed != want.Allowed {
					t.Fatalf("%s request %d: redis Allowed=%v, in-memory %v (redis %+v, mem %+v)", key, i, got.Allowed, want.Allowed, got, want)
				}
				if math.Abs(got.Estimate-want.Estimate) > 1e-3 {
					t.Fatalf("%s request %d: Estimate redis %v, in-memory %v", key, i, got.Estimate, want.Estimate)
				}
				for _, d := range []struct {
					name      string
					got, want time.Duration
				}{{"RetryAfter", got.RetryAfter, want.RetryAfter}, {"ResetAfter", got.ResetAfter, want.ResetAfter}} {
					if diff := d.got - d.want; diff < -50*time.Millisecond || diff > 50*time.Millisecond {
						t.Fatalf("%s request %d: %s redis %v, in-memory %v", key, i, d.name, d.got, d.want)
					}
				}
			}
		}
	}
}

func mustTake(t *testing.T, s *store.InMemoryStore, key string, limit int) store.SlidingResult {
	t.Helper()
	res, err := s.TakeSliding(bg, key, hour, limit)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// --- common ---

func TestReset_ClearsBothAlgorithms(t *testing.T) {
	s, client, _ := newStore(t)
	for _, key := range []string{"c", ""} {
		increment(t, s, key, hour)
		increment(t, s, key, hour)
		take(t, s, key, hour, 1)
		if take(t, s, key, hour, 1).Allowed {
			t.Fatalf("key %q: second sliding request allowed", key)
		}
		if err := s.Reset(bg, key); err != nil {
			t.Fatal(err)
		}
		if n := client.Exists(bg, s.fixedKey(key), s.slidingKey(key)).Val(); n != 0 {
			t.Fatalf("key %q: %d keys left after Reset", key, n)
		}
		if n, _ := increment(t, s, key, hour); n != 1 {
			t.Fatalf("key %q: count after Reset = %d, want 1", key, n)
		}
		if !take(t, s, key, hour, 1).Allowed {
			t.Fatalf("key %q: sliding request denied after Reset", key)
		}
	}
}

func TestStore_CancelledContext(t *testing.T) {
	s, client, _ := newStore(t)
	ctx, cancel := context.WithCancel(bg)
	cancel()

	if _, _, err := s.Increment(ctx, "c", hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("Increment error = %v, want context.Canceled", err)
	}
	if _, err := s.TakeSliding(ctx, "c", hour, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("TakeSliding error = %v, want context.Canceled", err)
	}
	if err := s.Reset(ctx, "c"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reset error = %v, want context.Canceled", err)
	}
	if n := client.Exists(bg, s.fixedKey("c"), s.slidingKey("c")).Val(); n != 0 {
		t.Fatal("a cancelled call recorded state")
	}
}

func TestStore_CloseDoesNotCloseClient(t *testing.T) {
	s, client, _ := newStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(bg).Err(); err != nil {
		t.Fatalf("client unusable after Store.Close: %v", err)
	}
}

func TestStore_WorksAfterScriptFlush(t *testing.T) {
	// SCRIPT FLUSH empties the script cache of the whole server, so only do
	// it on a Redis dedicated to these tests.
	if os.Getenv("REDIS_DISPOSABLE") == "" {
		t.Skip("set REDIS_DISPOSABLE=1 to run SCRIPT FLUSH against the test Redis")
	}
	s, client, _ := newStore(t)
	increment(t, s, "c", hour)
	take(t, s, "c", hour, 5)
	// EVALSHA fails with NOSCRIPT after a flush; the store must fall back to
	// EVAL.
	if err := client.ScriptFlush(bg).Err(); err != nil {
		t.Fatal(err)
	}
	if n, _ := increment(t, s, "c", hour); n != 2 {
		t.Fatalf("count after SCRIPT FLUSH = %d, want 2", n)
	}
	if res := take(t, s, "c", hour, 5); !res.Allowed || res.Estimate != 2 {
		t.Fatalf("after SCRIPT FLUSH: %+v", res)
	}
}

// --- end to end ---

func TestEndToEnd_SlidingWindowLimiter(t *testing.T) {
	s, client, _ := newStore(t)
	l, err := limiters.NewSlidingWindowLimiter(config.Config{MaxCount: 3, Window: hour, Store: s})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		res, err := l.Take(bg, "u")
		if err != nil {
			t.Fatal(err)
		}
		if !res.Allowed || res.Remaining != 3-(i+1) {
			t.Fatalf("request %d: %+v", i, res)
		}
	}
	if l.Allow(bg, "u") {
		t.Fatal("4th request allowed")
	}
	if err := l.Reset(bg, "u"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow(bg, "u") {
		t.Fatal("denied after Reset")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(bg).Err(); err != nil {
		t.Fatalf("limiter Close closed the client: %v", err)
	}
}

func TestEndToEnd_Middleware(t *testing.T) {
	s, _, _ := newStore(t)
	for _, tc := range []struct {
		name string
		new  func(int, time.Duration, ...ratelimiter.Option) (*ratelimiter.Limiter, error)
	}{{"fixed", ratelimiter.New}, {"sliding", ratelimiter.NewSlidingWindow}} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := tc.new(2, hour, ratelimiter.WithStore(s), ratelimiter.WithKeyFunc(func(*http.Request) string { return tc.name }))
			if err != nil {
				t.Fatal(err)
			}
			h := l.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
			codes := make([]int, 3)
			var last *httptest.ResponseRecorder
			for i := range codes {
				last = httptest.NewRecorder()
				h.ServeHTTP(last, httptest.NewRequest(http.MethodGet, "/", nil))
				codes[i] = last.Code
			}
			if codes[0] != 200 || codes[1] != 200 || codes[2] != http.StatusTooManyRequests {
				t.Fatalf("status codes = %v, want [200 200 429]", codes)
			}
			if ra, _ := strconv.Atoi(last.Header().Get("Retry-After")); ra < 1 || ra > 3601 {
				t.Fatalf("Retry-After = %q", last.Header().Get("Retry-After"))
			}
			if got := last.Header().Get("RateLimit-Remaining"); got != "0" {
				t.Fatalf("RateLimit-Remaining = %q, want 0", got)
			}
		})
	}
}
