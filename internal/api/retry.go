package api

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"time"
)

// DefaultRetryDelays defines the exponential backoff delays for retry attempts
var DefaultRetryDelays = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
}

// MaxRetryAfter is the longest server Retry-After the retry loop sleeps for. A
// longer one is not waited out: the call returns the server's error with the
// reset time, so a command never blocks for as long as a server asks (#1041).
const MaxRetryAfter = 60 * time.Second

// retryAfterSaturated is what GetRetryAfter returns for a Retry-After too large
// for a time.Duration: the largest Duration, standing for "longer than this".
// The wait behind it is not known, so no exact wait or reset time is derived
// from it.
const retryAfterSaturated = time.Duration(math.MaxInt64)

// retrySleep is the sleep between attempts; tests replace it to observe a delay
// without waiting for it.
var retrySleep = time.Sleep

// retryNow is the clock the reset time in an over-cap error is computed from;
// tests pin it.
var retryNow = time.Now

// WithRetry executes a function with automatic retry on retryable errors.
// Retryable errors are rate limits (429, rate-limited 403), transient
// 5xx responses (502/503/504) and connection-level network failures; see
// IsRetryable. Uses exponential backoff
// with positive jitter to avoid thundering herd on coordinated retries.
// Returns the function's error if not retryable, or after max retries exceeded.
func WithRetry(fn func() error, maxRetries int) error {
	return WithRetryDelays(fn, maxRetries, DefaultRetryDelays)
}

// WithRetryDelays executes a function with automatic retry using custom delays.
// This variant is primarily for testing to allow faster tests.
// If the error carries a Retry-After header, that value overrides the default
// delay (and is not jittered — server-mandated delay is honored exactly), up to
// MaxRetryAfter; a longer one returns the error with the reset time instead of
// sleeping.
// Retryability is decided by IsRetryable (rate limits + transient 5xx +
// network errors).
func WithRetryDelays(fn func() error, maxRetries int, delays []time.Duration) error {
	return withRetryPredicate(fn, maxRetries, delays, IsRetryable)
}

// withRetryPredicate is the retry core: it retries while shouldRetry reports the
// error is recoverable. Callers supply the predicate so non-idempotent
// operations can narrow retries (e.g. rate-limit only) without duplicating the
// backoff/jitter/Retry-After logic (#858).
func withRetryPredicate(fn func() error, maxRetries int, delays []time.Duration, shouldRetry func(error) bool) error {
	// A negative budget still runs fn once, and an empty delay list has no entry
	// to index: fall back to the defaults rather than return nil or panic (#1041).
	if maxRetries < 0 {
		maxRetries = 0
	}
	if len(delays) == 0 {
		delays = DefaultRetryDelays
	}
	var err error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		err = fn()
		if err == nil || !shouldRetry(err) {
			return err
		}
		// An inner retry loop already gave up on this error as over the cap:
		// return it as it is, with no second wrap, retry or sleep.
		var exceeded *retryAfterExceeded
		if errors.As(err, &exceeded) {
			return err
		}
		// A Retry-After above the cap ends the loop with the reset time on every
		// attempt, the last one included: the same response reads the same
		// whether or not a retry was left.
		retryAfter := GetRetryAfter(err)
		if retryAfter > MaxRetryAfter {
			return retryAfterExceededError(err, retryAfter, retryNow())
		}
		if attempt < maxRetries {
			delay := delays[min(attempt, len(delays)-1)]
			// Retry-After header overrides default delay (no jitter on server-mandated delay)
			if retryAfter > 0 {
				delay = retryAfter
			} else {
				delay = applyJitter(delay)
			}
			reason := "transient error"
			switch {
			case IsRateLimited(err):
				reason = "rate limited"
			case IsNetworkError(err):
				reason = fmt.Sprintf("network error (%s)", networkErrorCause(err))
			}
			fmt.Fprintf(os.Stderr, "Warning: %s, retrying in %v...\n", reason, delay)
			retrySleep(delay)
		}
	}
	return err
}

// retryAfterExceededError wraps err, the server's own error, with the date and
// time its Retry-After expires, for a wait longer than MaxRetryAfter. The date
// is always given: a wait of a day or more must not read as today. Wrapping keeps
// IsRateLimited and errors.Is / errors.As working on the result.
func retryAfterExceededError(err error, retryAfter time.Duration, now time.Time) error {
	return &retryAfterExceeded{err: err, retryAfter: retryAfter, resetAt: now.Add(retryAfter)}
}

// retryAfterExceeded is the over-cap error. It is a type of its own so a retry
// loop recognizes one an inner loop already produced: retry layers nest (a
// command's WithRetry around a client call that retries), and the cause it
// wraps still reads as retryable with the same Retry-After.
type retryAfterExceeded struct {
	err        error
	retryAfter time.Duration
	resetAt    time.Time
}

func (e *retryAfterExceeded) Error() string {
	// A saturated wait is a bound, not the server's number: say so, and give
	// neither a wait nor a reset time that would be made up.
	if e.retryAfter == retryAfterSaturated {
		return fmt.Sprintf("%v: the server asked for a wait too long to represent (longer than %v), well past the %v this command waits",
			e.err, retryAfterSaturated, MaxRetryAfter)
	}
	return fmt.Sprintf("%v: the server asked to wait %v, longer than the %v this command waits; retry after %s",
		e.err, e.retryAfter, MaxRetryAfter, e.resetAt.Format("2006-01-02 15:04:05 MST"))
}

func (e *retryAfterExceeded) Unwrap() error { return e.err }

// applyJitter returns a duration in [d, d*1.25]. The positive-only bias
// preserves the configured base as a lower bound (callers never wait less
// than they asked for) while spreading retries enough to avoid thundering
// herd in coordinated-client scenarios. Returns 0 unchanged.
func applyJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	// #nosec G404 -- jitter for retry backoff, not a security context; math/rand is appropriate.
	return d + time.Duration(float64(d)*0.25*rand.Float64())
}

// min returns the smaller of two integers
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
