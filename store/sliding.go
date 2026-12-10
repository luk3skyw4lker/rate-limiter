package store

import (
	"math"
	"time"
)

// SlidingStore is a Store that also supports the sliding window counter
// algorithm used by limiters.SlidingWindowLimiter.
//
// It is a separate interface so that Store implementations written for the
// fixed window limiter keep compiling.
type SlidingStore interface {
	Store
	// TakeSliding atomically decides whether one more request from clientId
	// fits in the sliding window and, if it does, records it. Denied requests
	// are not recorded.
	//
	// Windows of the given length are aligned to the Unix epoch. A request is
	// allowed when prev*(1-elapsed/window) + curr < maxCount, where curr is the
	// number of requests allowed so far in the current window, prev the number
	// allowed in the previous one, and elapsed the time since the current
	// window started.
	//
	// When the request is denied, retryAfter is how long the client must wait
	// before a request would be allowed, assuming no other requests.
	TakeSliding(clientId string, window time.Duration, maxCount int) (allowed bool, retryAfter time.Duration, err error)
}

type slidingEntry struct {
	window time.Duration
	index  int64 // index of the current window: start time / window
	curr   int   // requests allowed in window index
	prev   int   // requests allowed in window index-1
}

// TakeSliding implements SlidingStore.
func (s *InMemoryStore) TakeSliding(clientId string, window time.Duration, maxCount int) (bool, time.Duration, error) {
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	if !now.Before(s.nextSweep) {
		s.sweep(now)
	}

	index, elapsed := windowPosition(now, window)

	e, ok := s.sliding[clientId]
	if !ok {
		e = &slidingEntry{window: window, index: index}
		s.sliding[clientId] = e
	}
	switch {
	case e.index == index:
	case e.index == index-1:
		e.prev, e.curr, e.index = e.curr, 0, index
	default: // two or more windows old: nothing carries over
		e.prev, e.curr, e.index = 0, 0, index
	}
	e.window = window

	if maxCount <= 0 {
		return false, window, nil
	}

	fraction := float64(elapsed) / float64(window)
	estimate := float64(e.prev)*(1-fraction) + float64(e.curr)
	if estimate < float64(maxCount) {
		e.curr++
		return true, 0, nil
	}
	return false, slidingRetryAfter(e.prev, e.curr, maxCount, elapsed, window), nil
}

// windowPosition returns the index of the epoch-aligned window containing t
// and how far into that window t is.
func windowPosition(t time.Time, window time.Duration) (index int64, elapsed time.Duration) {
	ns := t.UnixNano()
	w := int64(window)
	index = ns / w
	elapsed = time.Duration(ns - index*w)
	if elapsed < 0 { // times before 1970
		index--
		elapsed += window
	}
	return index, elapsed
}

// slidingRetryAfter returns the wait until prev*(1-f)+curr < max holds again,
// for a client that is currently denied and sends nothing in between.
// It requires max > 0.
func slidingRetryAfter(prev, curr, max int, elapsed, window time.Duration) time.Duration {
	w := float64(window)
	var wait float64
	if curr < max {
		// The previous window's weight must fall below max-curr within the
		// current window: f > 1 - (max-curr)/prev. Being denied with curr <
		// max implies prev > 0.
		target := (1 - float64(max-curr)/float64(prev)) * w
		wait = target - float64(elapsed)
	} else {
		// Wait for the next window, where this window's count becomes the
		// weighted previous one: f > 1 - max/curr.
		remaining := w - float64(elapsed)
		wait = remaining + (1-float64(max)/float64(curr))*w
	}
	// The inequality is strict, so the boundary itself is still denied.
	d := time.Duration(math.Ceil(wait)) + 1
	if d < 1 {
		d = 1
	}
	return d
}
