package store

import (
	"context"
	"math"
	"time"
)

// SlidingWindowStore is a Store that supports the sliding window counter
// algorithm used by limiters.SlidingWindowLimiter.
//
// Windows of the given length are aligned to the Unix epoch (on the store's
// clock). For a key, curr is the number of requests allowed so far in the
// current window, prev the number allowed in the previous one, and elapsed
// the time since the current window started. The estimate is
//
//	prev*(1-elapsed/window) + curr
//
// and a request is allowed when the estimate before it is below limit.
type SlidingWindowStore interface {
	Store
	// TakeSliding atomically decides whether one more request for key fits
	// in the sliding window and, only if it does, records it. Denied requests
	// are not recorded. See SlidingResult for what is reported.
	TakeSliding(ctx context.Context, key string, window time.Duration, limit int) (SlidingResult, error)
}

// SlidingResult is the outcome of SlidingWindowStore.TakeSliding.
type SlidingResult struct {
	// Allowed reports whether the request was allowed (and recorded).
	Allowed bool
	// Estimate is the weighted request count after the decision:
	// prev*(1-elapsed/window) + curr, where curr includes this request if it
	// was allowed.
	Estimate float64
	// RetryAfter is, when the request was denied, how long the client must
	// wait before a request would be allowed, assuming it sends nothing in
	// between. It is 0 when the request was allowed.
	RetryAfter time.Duration
	// ResetAfter is how long until neither counter contributes to the
	// estimate any more, if the client sends nothing else: the rest of the
	// current window plus one full window if curr > 0; otherwise the rest of
	// the current window if prev > 0; otherwise 0.
	ResetAfter time.Duration
}

type slidingEntry struct {
	window time.Duration
	index  int64 // index of the current window: start time / window
	curr   int   // requests allowed in window index
	prev   int   // requests allowed in window index-1
}

// TakeSliding implements SlidingWindowStore. It returns ctx.Err() without
// recording anything if ctx is already done.
func (s *InMemoryStore) TakeSliding(ctx context.Context, key string, window time.Duration, limit int) (SlidingResult, error) {
	if err := ctx.Err(); err != nil {
		return SlidingResult{}, err
	}
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	s.maybeSweep(now)

	index, elapsed := windowPosition(now, window)

	e, ok := s.sliding[key]
	if !ok {
		e = &slidingEntry{window: window, index: index}
		s.sliding[key] = e
	}
	switch {
	case e.index == index:
	case e.index == index-1:
		e.prev, e.curr, e.index = e.curr, 0, index
	default: // two or more windows old: nothing carries over
		e.prev, e.curr, e.index = 0, 0, index
	}
	e.window = window

	fraction := float64(elapsed) / float64(window)
	estimate := float64(e.prev)*(1-fraction) + float64(e.curr)

	var res SlidingResult
	switch {
	case limit <= 0:
		res.RetryAfter = window
	case estimate < float64(limit):
		e.curr++
		estimate++
		res.Allowed = true
	default:
		res.RetryAfter = slidingRetryAfter(e.prev, e.curr, limit, elapsed, window)
	}
	res.Estimate = estimate
	res.ResetAfter = slidingResetAfter(e.prev, e.curr, elapsed, window)
	return res, nil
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

// slidingResetAfter returns how long until neither counter contributes to
// the estimate, if no more requests are recorded.
func slidingResetAfter(prev, curr int, elapsed, window time.Duration) time.Duration {
	switch {
	case curr > 0:
		return window - elapsed + window
	case prev > 0:
		return window - elapsed
	default:
		return 0
	}
}

// slidingRetryAfter returns the wait until prev*(1-f)+curr < limit holds
// again, for a client that is currently denied and sends nothing in between.
// It requires limit > 0.
func slidingRetryAfter(prev, curr, limit int, elapsed, window time.Duration) time.Duration {
	w := float64(window)
	var wait float64
	if curr < limit {
		// The previous window's weight must fall below limit-curr within the
		// current window: f > 1 - (limit-curr)/prev. Being denied with curr <
		// limit implies prev > 0.
		target := (1 - float64(limit-curr)/float64(prev)) * w
		wait = target - float64(elapsed)
	} else {
		// Wait for the next window, where this window's count becomes the
		// weighted previous one: f > 1 - limit/curr.
		remaining := w - float64(elapsed)
		wait = remaining + (1-float64(limit)/float64(curr))*w
	}
	// The inequality is strict, so the boundary itself is still denied.
	d := time.Duration(math.Ceil(wait)) + 1
	if d < 1 {
		d = 1
	}
	return d
}
