// Package config holds limiter configuration.
package config

import (
	"time"

	"github.com/luk3skyw4lker/rate-limiter/store"
)

// Config configures a fixed or sliding window limiter (see package limiters).
type Config struct {
	// MaxCount is the number of requests allowed per key per window. It must
	// not be negative; zero denies every request.
	MaxCount int
	// Window is the length of the window. It must be positive.
	Window time.Duration
	// Store keeps the per-key state. It must implement
	// store.FixedWindowStore for the fixed window limiter or
	// store.SlidingWindowStore for the sliding window limiter. If nil, a new
	// store.InMemoryStore (which implements both) is used.
	Store store.Store
}
