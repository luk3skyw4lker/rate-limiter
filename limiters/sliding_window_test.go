package limiters

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

func newSlidingTestLimiter(max int) (*SlidingWindowLimiter, *fakeClock) {
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0).Truncate(time.Minute)}
	l := NewSlidingWindowLimiter(config.Config{
		MaxCount: max,
		Window:   time.Minute,
		Store:    store.NewInMemoryStore(store.WithClock(clock.Now)),
	})
	l.now = clock.Now
	return l, clock
}

func TestSlidingWindow_AllowsMaxThenDenies(t *testing.T) {
	l, _ := newSlidingTestLimiter(3)
	for i := 0; i < 3; i++ {
		if !l.Allow("c") {
			t.Fatalf("request %d denied", i+1)
		}
	}
	if l.Allow("c") {
		t.Fatal("4th request allowed")
	}
}

func TestSlidingWindow_TakeReturnsRetryTime(t *testing.T) {
	l, clock := newSlidingTestLimiter(1)
	l.Allow("c")
	clock.Advance(20 * time.Second)

	allowed, retryAt, err := l.Take("c")
	if err != nil || allowed {
		t.Fatalf("allowed=%v err=%v, want denied", allowed, err)
	}
	// curr == max 20s into the window: wait for the next window to start.
	if wait := retryAt.Sub(clock.Now()); wait <= 40*time.Second || wait > 41*time.Second {
		t.Fatalf("retryAt is %v away, want just over 40s", wait)
	}
}

func TestSlidingWindow_SmoothsWindowBoundary(t *testing.T) {
	// A fixed window allows 2*max around a boundary (max at the end of one
	// window, max at the start of the next). The sliding counter must not.
	l, clock := newSlidingTestLimiter(10)
	clock.Advance(59 * time.Second)
	for i := 0; i < 10; i++ {
		l.Allow("c")
	}
	clock.Advance(2 * time.Second) // 1s into the next window
	allowed := 0
	for i := 0; i < 10; i++ {
		if l.Allow("c") {
			allowed++
		}
	}
	if allowed > 1 {
		t.Fatalf("allowed %d requests right after the boundary, want at most 1", allowed)
	}
}

func TestSlidingWindow_Concurrent(t *testing.T) {
	l, _ := newSlidingTestLimiter(10)
	var n atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Allow("c") {
				n.Add(1)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 10 {
		t.Fatalf("allowed %d, want 10", n.Load())
	}
}

func TestSlidingWindow_Reset(t *testing.T) {
	l, _ := newSlidingTestLimiter(1)
	l.Allow("c")
	if err := l.Reset("c"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow("c") {
		t.Fatal("denied after Reset")
	}
}

func TestSlidingWindow_NilStoreDefaultsToInMemory(t *testing.T) {
	l := NewSlidingWindowLimiter(config.Config{MaxCount: 1, Window: time.Minute})
	defer l.Close()
	if !l.Allow("c") {
		t.Fatal("first request denied")
	}
}

// plainStore implements store.Store but not store.SlidingStore.
type plainStore struct{ store.Store }

func TestSlidingWindow_PanicsOnInvalidConfig(t *testing.T) {
	cases := map[string]config.Config{
		"zero window":       {MaxCount: 1},
		"negative maxCount": {MaxCount: -1, Window: time.Minute},
		"non-sliding store": {MaxCount: 1, Window: time.Minute, Store: plainStore{}},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()
			NewSlidingWindowLimiter(cfg)
		})
	}
}
