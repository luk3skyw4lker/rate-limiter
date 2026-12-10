package ratelimiter_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	ratelimiter "github.com/luk3skyw4lker/rate-limiter"
)

func Example() {
	yourHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})

	limiter := ratelimiter.MustNew(5, time.Minute) // 5 requests per minute
	http.Handle("/", limiter.Middleware(yourHandler))
}

func ExampleNew() {
	limiter, err := ratelimiter.New(5, time.Minute)
	if err != nil {
		log.Fatal(err)
	}
	defer limiter.Close()

	_, err = ratelimiter.New(5, 0)
	fmt.Println(errors.Is(err, ratelimiter.ErrInvalidWindow))
	// Output: true
}

func ExampleWithKeyFunc() {
	limiter := ratelimiter.MustNew(5, time.Minute,
		ratelimiter.WithKeyFunc(func(r *http.Request) string {
			return r.Header.Get("X-Real-IP") // set by your trusted proxy
		}),
	)
	defer limiter.Close()
}

func ExampleNewSlidingWindow() {
	yourHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})

	limiter := ratelimiter.MustNewSlidingWindow(100, time.Minute) // ~100 requests in any minute
	defer limiter.Close()
	http.Handle("/api/", limiter.Middleware(yourHandler))
}

func ExampleLimiter_Take() {
	limiter := ratelimiter.MustNew(2, time.Minute)
	defer limiter.Close()
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		res, err := limiter.Take(ctx, "user-42")
		if err != nil {
			log.Fatal(err) // the store failed
		}
		fmt.Printf("allowed=%v remaining=%d/%d\n", res.Allowed, res.Remaining, res.Limit)
		if !res.Allowed {
			fmt.Println("retry in about", res.RetryAfter.Round(time.Minute))
		}
	}
	// Output:
	// allowed=true remaining=1/2
	// allowed=true remaining=0/2
	// allowed=false remaining=0/2
	// retry in about 1m0s
}
