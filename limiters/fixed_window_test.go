package limiters

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luk3skyw4lker/rate-limiter/config"
	"github.com/luk3skyw4lker/rate-limiter/store"
)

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

func TestFixedWindow_ConcurrentAllowExactlyMaxCount(t *testing.T) {
	const maxCount = 10
	const goroutines = 100
	l := NewFixedWindowLimiter(config.Config{
		MaxCount: maxCount,
		Window:   time.Minute,
		Store:    store.NewInMemoryStore(),
	})

	var allowed atomic.Int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if l.Allow("client") {
				allowed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := allowed.Load(); got != maxCount {
		t.Fatalf("allowed = %d, want exactly %d", got, maxCount)
	}
}

func TestFixedWindow_ResetsAfterWindow(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	l := NewFixedWindowLimiter(config.Config{
		MaxCount: 2,
		Window:   time.Minute,
		Store:    store.NewInMemoryStore(store.WithClock(clk.Now)),
	})

	if !l.Allow("c") || !l.Allow("c") {
		t.Fatal("first two requests should be allowed")
	}
	if l.Allow("c") {
		t.Fatal("third request should be denied")
	}

	clk.Advance(59 * time.Second)
	if l.Allow("c") {
		t.Fatal("request inside the same window should be denied")
	}

	clk.Advance(time.Second)
	if !l.Allow("c") {
		t.Fatal("request in a new window should be allowed")
	}
}

func TestFixedWindow_TakeReportsResetTime(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	l := NewFixedWindowLimiter(config.Config{
		MaxCount: 1,
		Window:   time.Minute,
		Store:    store.NewInMemoryStore(store.WithClock(clk.Now)),
	})
	want := clk.Now().Add(time.Minute)

	allowed, resetAt, err := l.Take("c")
	if err != nil || !allowed || !resetAt.Equal(want) {
		t.Fatalf("Take = (%v, %v, %v), want (true, %v, nil)", allowed, resetAt, err, want)
	}
	allowed, resetAt, err = l.Take("c")
	if err != nil || allowed || !resetAt.Equal(want) {
		t.Fatalf("Take = (%v, %v, %v), want (false, %v, nil)", allowed, resetAt, err, want)
	}
}

func TestFixedWindow_Reset(t *testing.T) {
	l := NewFixedWindowLimiter(config.Config{MaxCount: 1, Window: time.Hour})
	if !l.Allow("c") {
		t.Fatal("first request should be allowed")
	}
	if l.Allow("c") {
		t.Fatal("second request should be denied")
	}
	if err := l.Reset("c"); err != nil {
		t.Fatal(err)
	}
	if !l.Allow("c") {
		t.Fatal("request after Reset should be allowed")
	}
}

func TestNewFixedWindowLimiter_PanicsOnInvalidWindow(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for non-positive window")
		}
	}()
	NewFixedWindowLimiter(config.Config{MaxCount: 1})
}
