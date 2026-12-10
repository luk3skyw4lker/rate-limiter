package limiters

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

var ctx = context.Background()

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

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

// baseOnly implements store.Store but neither algorithm.
type baseOnly struct{}

func (baseOnly) Reset(context.Context, string) error { return nil }
func (baseOnly) Close() error                        { return nil }

// fixedOnly implements store.FixedWindowStore but not SlidingWindowStore.
type fixedOnly struct{ baseOnly }

func (fixedOnly) Increment(context.Context, string, time.Duration) (int, time.Duration, error) {
	return 1, time.Minute, nil
}

// slidingOnly implements store.SlidingWindowStore but not FixedWindowStore.
type slidingOnly struct{ baseOnly }

func (slidingOnly) TakeSliding(context.Context, string, time.Duration, int) (store.SlidingResult, error) {
	return store.SlidingResult{Allowed: true}, nil
}

var errBroken = errors.New("store is broken")

// failingStore implements both algorithms and fails every call.
type failingStore struct{}

func (failingStore) Reset(context.Context, string) error { return errBroken }
func (failingStore) Close() error                        { return nil }
func (failingStore) Increment(context.Context, string, time.Duration) (int, time.Duration, error) {
	return 0, 0, errBroken
}
func (failingStore) TakeSliding(context.Context, string, time.Duration, int) (store.SlidingResult, error) {
	return store.SlidingResult{}, errBroken
}

type constructor struct {
	name string
	new  func(config.Config) (Limiter, error)
}

// The wrappers return a nil interface on error, so that a non-nil
// *FixedWindowLimiter (or *SlidingWindowLimiter) returned with an error is
// caught rather than hidden behind a typed nil.
var constructors = []constructor{
	{"fixed", func(c config.Config) (Limiter, error) {
		l, err := NewFixedWindowLimiter(c)
		if l == nil {
			return nil, err
		}
		return l, err
	}},
	{"sliding", func(c config.Config) (Limiter, error) {
		l, err := NewSlidingWindowLimiter(c)
		if l == nil {
			return nil, err
		}
		return l, err
	}},
}

func TestConstructors_InvalidConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
		want error
	}{
		{"zero window", config.Config{MaxCount: 1}, ErrInvalidWindow},
		{"negative window", config.Config{MaxCount: 1, Window: -time.Second}, ErrInvalidWindow},
		{"negative limit", config.Config{MaxCount: -1, Window: time.Minute}, ErrInvalidLimit},
		{"store without algorithm", config.Config{MaxCount: 1, Window: time.Minute, Store: baseOnly{}}, ErrUnsupportedStore},
	}
	for _, c := range constructors {
		for _, tc := range cases {
			t.Run(c.name+"/"+tc.name, func(t *testing.T) {
				l, err := c.new(tc.cfg)
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want errors.Is(err, %v)", err, tc.want)
				}
				if l != nil {
					t.Fatalf("got non-nil limiter %#v with error", l)
				}
			})
		}
	}
}

func TestConstructors_StoreMustSupportAlgorithm(t *testing.T) {
	if _, err := NewFixedWindowLimiter(config.Config{Window: time.Minute, Store: slidingOnly{}}); !errors.Is(err, ErrUnsupportedStore) {
		t.Errorf("fixed with sliding-only store: err = %v, want ErrUnsupportedStore", err)
	}
	if _, err := NewSlidingWindowLimiter(config.Config{Window: time.Minute, Store: fixedOnly{}}); !errors.Is(err, ErrUnsupportedStore) {
		t.Errorf("sliding with fixed-only store: err = %v, want ErrUnsupportedStore", err)
	}
	if _, err := NewFixedWindowLimiter(config.Config{Window: time.Minute, Store: fixedOnly{}}); err != nil {
		t.Errorf("fixed with fixed-only store: %v", err)
	}
	if _, err := NewSlidingWindowLimiter(config.Config{Window: time.Minute, Store: slidingOnly{}}); err != nil {
		t.Errorf("sliding with sliding-only store: %v", err)
	}
}

func TestConstructors_ZeroLimitDeniesEverything(t *testing.T) {
	for _, c := range constructors {
		t.Run(c.name, func(t *testing.T) {
			l, err := c.new(config.Config{MaxCount: 0, Window: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			res, err := l.Take(ctx, "k")
			if err != nil || res.Allowed || res.Remaining != 0 || res.Limit != 0 || res.RetryAfter <= 0 {
				t.Fatalf("Take = %+v, %v; want denied, Remaining 0, Limit 0, positive RetryAfter", res, err)
			}
		})
	}
}

func TestLimiters_NilStoreDefaultsToInMemory(t *testing.T) {
	for _, c := range constructors {
		t.Run(c.name, func(t *testing.T) {
			l, err := c.new(config.Config{MaxCount: 1, Window: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if !l.Allow(ctx, "k") || l.Allow(ctx, "k") {
				t.Fatal("want first allowed, second denied")
			}
		})
	}
}

func TestLimiters_CancelledContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range constructors {
		t.Run(c.name, func(t *testing.T) {
			l, err := c.new(config.Config{MaxCount: 1, Window: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if _, err := l.Take(cancelled, "k"); !errors.Is(err, context.Canceled) {
				t.Errorf("Take err = %v, want context.Canceled", err)
			}
			if l.Allow(cancelled, "k") {
				t.Error("Allow returned true with a cancelled context")
			}
			if err := l.Reset(cancelled, "k"); !errors.Is(err, context.Canceled) {
				t.Errorf("Reset err = %v, want context.Canceled", err)
			}
			// The cancelled calls consumed nothing.
			if !l.Allow(ctx, "k") {
				t.Error("first real request denied after cancelled calls")
			}
		})
	}
}

func TestLimiters_StoreErrorFailsClosed(t *testing.T) {
	for _, c := range constructors {
		t.Run(c.name, func(t *testing.T) {
			l, err := c.new(config.Config{MaxCount: 10, Window: time.Minute, Store: failingStore{}})
			if err != nil {
				t.Fatal(err)
			}
			if res, err := l.Take(ctx, "k"); !errors.Is(err, errBroken) || res.Allowed {
				t.Errorf("Take = %+v, %v; want not allowed and the store error", res, err)
			}
			if l.Allow(ctx, "k") {
				t.Error("Allow returned true on store error")
			}
			if err := l.Reset(ctx, "k"); !errors.Is(err, errBroken) {
				t.Errorf("Reset err = %v, want the store error", err)
			}
		})
	}
}
