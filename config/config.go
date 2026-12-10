// Package config holds limiter configuration.
package config

import (
	"time"

	"github.com/luk3skyw4lker/rate-limiter/store"
)

// Config configures a fixed or sliding window limiter.
type Config struct {
	// MaxCount is the number of requests allowed per client per window.
	MaxCount int
	// Window is the length of the window. It must be positive.
	Window time.Duration
	// Store keeps the per-client counts. If nil, a new in-memory store is used.
	Store store.Store
}
