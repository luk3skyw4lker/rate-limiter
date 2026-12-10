package ratelimiter_test

import (
	"net/http"
	"time"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
)

func Example() {
	yourHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})

	limiter := ratelimiter.New(5, time.Minute) // 5 requests per minute
	http.Handle("/", limiter.Middleware(yourHandler))
}

func ExampleWithKeyFunc() {
	limiter := ratelimiter.New(5, time.Minute,
		ratelimiter.WithKeyFunc(func(r *http.Request) string {
			return r.Header.Get("X-Real-IP") // set by your trusted proxy
		}),
	)
	defer limiter.Close()
}

func ExampleNewSlidingWindow() {
	yourHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})

	limiter := ratelimiter.NewSlidingWindow(100, time.Minute) // ~100 requests in any minute
	defer limiter.Close()
	http.Handle("/api/", limiter.Middleware(yourHandler))
}
