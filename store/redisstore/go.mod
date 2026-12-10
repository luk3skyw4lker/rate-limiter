module github.com/luk3skyw4lker/rate-limiter/store/redisstore

go 1.23.0

// RELEASING: core v1.0.0 is not tagged yet, so this module builds against the
// core module in this repository. After tagging core v1.0.0, delete this
// replace directive, run `go mod tidy`, commit, and only then tag this module
// as store/redisstore/v1.0.0. See README.md.
replace github.com/luk3skyw4lker/rate-limiter => ../..

require (
	github.com/luk3skyw4lker/rate-limiter v1.0.0
	github.com/redis/go-redis/v9 v9.18.0
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dgryski/go-rendezvous v0.0.0-20200823014737-9f7001d12a5f // indirect
	go.uber.org/atomic v1.11.0 // indirect
)
