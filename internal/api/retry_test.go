package api

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWithRetryDelays_SuccessOnFirstAttempt(t *testing.T) {
	callCount := 0
	err := WithRetryDelays(func() error {
		callCount++
		return nil
	}, 3, []time.Duration{1 * time.Millisecond})

	if err != nil {
		t.Errorf("Expected nil error, got: %v", err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call, got %d", callCount)
	}
}

func TestWithRetryDelays_SuccessAfterRetry(t *testing.T) {
	callCount := 0
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 3 {
			return ErrRateLimited
		}
		return nil
	}, 3, []time.Duration{1 * time.Millisecond, 1 * time.Millisecond})

	if err != nil {
		t.Errorf("Expected nil error after retry, got: %v", err)
	}
	if callCount != 3 {
		t.Errorf("Expected 3 calls (2 failures + 1 success), got %d", callCount)
	}
}

func TestWithRetryDelays_GivesUpAfterMaxRetries(t *testing.T) {
	callCount := 0
	err := WithRetryDelays(func() error {
		callCount++
		return ErrRateLimited
	}, 3, []time.Duration{1 * time.Millisecond})

	if err == nil {
		t.Fatal("Expected error after max retries, got nil")
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Errorf("Expected ErrRateLimited, got: %v", err)
	}
	// 4 attempts: initial + 3 retries
	if callCount != 4 {
		t.Errorf("Expected 4 calls (1 initial + 3 retries), got %d", callCount)
	}
}

func TestWithRetryDelays_NonRateLimitedErrorReturnsImmediately(t *testing.T) {
	callCount := 0
	otherErr := errors.New("some other error")
	err := WithRetryDelays(func() error {
		callCount++
		return otherErr
	}, 3, []time.Duration{1 * time.Millisecond})

	if err != otherErr {
		t.Errorf("Expected original error, got: %v", err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call (no retries for non-rate-limit errors), got %d", callCount)
	}
}

func TestWithRetryDelays_UsesLastDelayWhenAttemptsExceedDelayLength(t *testing.T) {
	callCount := 0
	delays := []time.Duration{1 * time.Millisecond, 2 * time.Millisecond}

	start := time.Now()
	_ = WithRetryDelays(func() error {
		callCount++
		return ErrRateLimited
	}, 3, delays)
	elapsed := time.Since(start)

	// Should have delays: 1ms, 2ms, 2ms (uses last delay when index exceeds length)
	// Total: 5ms minimum
	if elapsed < 5*time.Millisecond {
		t.Errorf("Expected at least 5ms total delay, got %v", elapsed)
	}
}

func TestMin(t *testing.T) {
	tests := []struct {
		a, b, expected int
	}{
		{1, 2, 1},
		{2, 1, 1},
		{3, 3, 3},
		{0, 5, 0},
		{-1, 1, -1},
	}

	for _, tt := range tests {
		result := min(tt.a, tt.b)
		if result != tt.expected {
			t.Errorf("min(%d, %d) = %d, expected %d", tt.a, tt.b, result, tt.expected)
		}
	}
}

func TestWithRetry_CallsWithRetryDelays(t *testing.T) {
	callCount := 0
	err := WithRetry(func() error {
		callCount++
		return nil
	}, 0)

	if err != nil {
		t.Errorf("Expected nil error, got: %v", err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call, got %d", callCount)
	}
}

func TestWithRetryDelays_403RateLimitTriggersRetry(t *testing.T) {
	callCount := 0
	rateLimitErr := &httpStatusError{code: 403, msg: "API rate limit exceeded"}
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 3 {
			return rateLimitErr
		}
		return nil
	}, 3, []time.Duration{1 * time.Millisecond})

	if err != nil {
		t.Errorf("Expected nil error after retry, got: %v", err)
	}
	if callCount != 3 {
		t.Errorf("Expected 3 calls, got %d", callCount)
	}
}

func TestWithRetryDelays_429WithRetryAfterUsesHeaderValue(t *testing.T) {
	callCount := 0
	retryAfterErr := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "1"}
	start := time.Now()
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 2 {
			return retryAfterErr
		}
		return nil
	}, 3, []time.Duration{100 * time.Millisecond})
	elapsed := time.Since(start)

	if err != nil {
		t.Errorf("Expected nil error after retry, got: %v", err)
	}
	if callCount != 2 {
		t.Errorf("Expected 2 calls, got %d", callCount)
	}
	// Retry-After says 1s, which should override the 100ms default delay
	if elapsed < 900*time.Millisecond {
		t.Errorf("Expected at least ~1s delay from Retry-After, got %v", elapsed)
	}
}

// recordRetrySleeps replaces the retry sleep with a recorder for the test, so a
// Retry-After near the cap is observed without waiting for it.
func recordRetrySleeps(t *testing.T) *[]time.Duration {
	t.Helper()
	var slept []time.Duration
	orig := retrySleep
	retrySleep = func(d time.Duration) { slept = append(slept, d) }
	t.Cleanup(func() { retrySleep = orig })
	return &slept
}

// fixRetryClock pins the retry loop's clock for the test, so the reset time in
// an over-cap error is a known value.
func fixRetryClock(t *testing.T, now time.Time) {
	t.Helper()
	orig := retryNow
	retryNow = func() time.Time { return now }
	t.Cleanup(func() { retryNow = orig })
}

func TestWithRetryDelays_RetryAfterAboveCapErrorCarriesResetTime(t *testing.T) {
	recordRetrySleeps(t)
	fixRetryClock(t, time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))
	retryAfterErr := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "61"}

	err := WithRetryDelays(func() error { return retryAfterErr }, 3, []time.Duration{1 * time.Millisecond})

	if err == nil {
		t.Fatal("Expected the rate-limit error for a Retry-After above the cap, got nil")
	}
	if want := "2026-12-06 10:01:01 UTC"; !strings.Contains(err.Error(), want) {
		t.Errorf("Expected the returned error to carry the reset time %q, got: %v", want, err)
	}
}

func TestWithRetryDelays_RetryAfterOfDaysCarriesResetDate(t *testing.T) {
	recordRetrySleeps(t)
	fixRetryClock(t, time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))
	// 2 days and 1 hour: the same clock time on another day must not read as today.
	retryAfterErr := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "176400"}

	err := WithRetryDelays(func() error { return retryAfterErr }, 3, []time.Duration{1 * time.Millisecond})

	if err == nil {
		t.Fatal("Expected the rate-limit error for a Retry-After above the cap, got nil")
	}
	if want := "2026-12-08 11:00:00 UTC"; !strings.Contains(err.Error(), want) {
		t.Errorf("Expected the returned error to carry the reset date and time %q, got: %v", want, err)
	}
}

func TestWithRetryDelays_RetryAfterAboveCapCarriesResetTimeWhenRetriesAreExhausted(t *testing.T) {
	overCap := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "61"}
	tests := []struct {
		name       string
		maxRetries int
		// errs are returned by successive calls; the last is the over-cap error.
		errs      []error
		wantSleep int
	}{
		{name: "maxRetries 0", maxRetries: 0, errs: []error{overCap}, wantSleep: 0},
		{name: "negative maxRetries", maxRetries: -1, errs: []error{overCap}, wantSleep: 0},
		{name: "last attempt", maxRetries: 2, errs: []error{ErrRateLimited, ErrRateLimited, overCap}, wantSleep: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slept := recordRetrySleeps(t)
			fixRetryClock(t, time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))
			callCount := 0

			err := WithRetryDelays(func() error {
				e := tt.errs[callCount]
				callCount++
				return e
			}, tt.maxRetries, []time.Duration{1 * time.Millisecond})

			if err == nil {
				t.Fatal("Expected the rate-limit error, got nil")
			}
			if want := "2026-12-06 10:01:01 UTC"; !strings.Contains(err.Error(), want) {
				t.Errorf("Expected the returned error to carry the reset time %q, got: %v", want, err)
			}
			if !errors.Is(err, overCap) {
				t.Errorf("Expected the error to wrap the server's error, got: %v", err)
			}
			if callCount != len(tt.errs) {
				t.Errorf("Expected %d calls, got %d", len(tt.errs), callCount)
			}
			// Only the retries before the over-cap response sleep; it never does.
			if len(*slept) != tt.wantSleep {
				t.Errorf("Expected %d sleeps, slept %v", tt.wantSleep, *slept)
			}
		})
	}
}

func TestWithRetryDelays_NestedRetryLayersWrapAnOverCapErrorOnce(t *testing.T) {
	slept := recordRetrySleeps(t)
	// A clock that moves on every reading: a second wrap would show a second time.
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	orig := retryNow
	retryNow = func() time.Time {
		now = now.Add(time.Hour)
		return now
	}
	t.Cleanup(func() { retryNow = orig })
	overCap := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "61"}
	callCount := 0
	delays := []time.Duration{1 * time.Millisecond}

	// The outer layer is a command's WithRetry around a client method that
	// already retries and adds its own context with %w.
	err := WithRetryDelays(func() error {
		inner := WithRetryDelays(func() error {
			callCount++
			return overCap
		}, 3, delays)
		return fmt.Errorf("failed to update field: %w", inner)
	}, 3, delays)

	if err == nil {
		t.Fatal("Expected the rate-limit error, got nil")
	}
	if got := strings.Count(err.Error(), "retry after"); got != 1 {
		t.Errorf("Expected one reset-time clause, got %d in: %v", got, err)
	}
	if want := "2026-12-06 11:01:01 UTC"; !strings.Contains(err.Error(), want) {
		t.Errorf("Expected the inner layer's reset time %q, got: %v", want, err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call to fn (the outer layer must not retry an over-cap error), got %d", callCount)
	}
	if len(*slept) != 0 {
		t.Errorf("Expected no sleep, slept %v", *slept)
	}
	if !IsRateLimited(err) || !errors.Is(err, overCap) {
		t.Errorf("Expected the error to stay a rate-limit error wrapping the server's error, got: %v", err)
	}
}

func TestWithRetryDelays_RetryAfterTooLargeToRepresentIsOverTheCap(t *testing.T) {
	tests := []struct {
		name       string
		retryAfter string
	}{
		// One second past the largest whole-second Duration: the multiplication goes negative.
		{name: "duration overflow to negative", retryAfter: "9223372037"},
		// 2^64 nanoseconds and a little: the multiplication wraps back to a small positive.
		{name: "duration overflow wrapping to positive", retryAfter: "18446744074"},
		{name: "past the int64 range", retryAfter: "99999999999999999999"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slept := recordRetrySleeps(t)
			fixRetryClock(t, time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))
			cause := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: tt.retryAfter}
			callCount := 0

			err := WithRetryDelays(func() error {
				callCount++
				return cause
			}, 3, []time.Duration{1 * time.Millisecond})

			if callCount != 1 {
				t.Errorf("Expected 1 call (no retry past the cap), got %d", callCount)
			}
			if len(*slept) != 0 {
				t.Errorf("Expected no sleep, slept %v", *slept)
			}
			if !errors.Is(err, cause) || !IsRateLimited(err) {
				t.Fatalf("Expected a rate-limit error wrapping the server's error, got: %v", err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "too long to represent") {
				t.Errorf("Expected the error to say the wait is too long to represent, got: %s", msg)
			}
			// No exact wait or reset time is known, so none is printed.
			if strings.Contains(msg, "retry after") {
				t.Errorf("Expected no reset time for an unrepresentable wait, got: %s", msg)
			}
		})
	}
}

func TestWithRetryDelays_LargestRepresentableRetryAfterKeepsExactWaitAndResetTime(t *testing.T) {
	recordRetrySleeps(t)
	fixRetryClock(t, time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))
	// 9223372036 seconds is the largest whole-second wait a Duration holds.
	cause := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "9223372036"}

	err := WithRetryDelays(func() error { return cause }, 3, []time.Duration{1 * time.Millisecond})

	if err == nil {
		t.Fatal("Expected the rate-limit error, got nil")
	}
	wantWait := (9223372036 * time.Second).String()
	wantReset := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC).Add(9223372036 * time.Second).Format("2006-01-02 15:04:05 MST")
	for _, want := range []string{"asked to wait " + wantWait, "retry after " + wantReset} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Expected the error to contain %q, got: %v", want, err)
		}
	}
}

func TestWithRetryDelays_NegativeRetryAfterPastIntRangeIsNoRetryAfter(t *testing.T) {
	slept := recordRetrySleeps(t)
	cause := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "-99999999999999999999"}
	callCount := 0

	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 2 {
			return cause
		}
		return nil
	}, 3, []time.Duration{4 * time.Millisecond})

	if err != nil {
		t.Errorf("Expected nil after a retry on the default delay, got: %v", err)
	}
	if len(*slept) != 1 || (*slept)[0] < 4*time.Millisecond || (*slept)[0] > 5*time.Millisecond {
		t.Errorf("Expected one sleep on the configured delay (4ms plus jitter), slept %v", *slept)
	}
}

func TestWithRetryDelays_RetryAfterAboveCapReturnsRateLimitErrorWithoutSleeping(t *testing.T) {
	slept := recordRetrySleeps(t)
	callCount := 0
	retryAfterErr := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "61"}
	err := WithRetryDelays(func() error {
		callCount++
		return retryAfterErr
	}, 3, []time.Duration{1 * time.Millisecond})

	if err == nil {
		t.Fatal("Expected the rate-limit error for a Retry-After above the cap, got nil")
	}
	if !IsRateLimited(err) {
		t.Errorf("Expected a rate-limited error, got: %v", err)
	}
	if !errors.Is(err, retryAfterErr) {
		t.Errorf("Expected the error to wrap the server's error, got: %v", err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call (no retry past the cap), got %d", callCount)
	}
	if len(*slept) != 0 {
		t.Errorf("Expected no sleep for a Retry-After above the cap, slept %v", *slept)
	}
}

func TestWithRetryDelays_RetryAfterAtCapIsHonored(t *testing.T) {
	slept := recordRetrySleeps(t)
	callCount := 0
	retryAfterErr := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "60"}
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 2 {
			return retryAfterErr
		}
		return nil
	}, 3, []time.Duration{1 * time.Millisecond})

	if err != nil {
		t.Errorf("Expected nil error after honoring a Retry-After at the cap, got: %v", err)
	}
	if callCount != 2 {
		t.Errorf("Expected 2 calls, got %d", callCount)
	}
	if len(*slept) != 1 || (*slept)[0] != MaxRetryAfter {
		t.Errorf("Expected one sleep of %v, slept %v", MaxRetryAfter, *slept)
	}
}

func TestMaxRetryAfter_IsSixtySeconds(t *testing.T) {
	if MaxRetryAfter != 60*time.Second {
		t.Errorf("MaxRetryAfter = %v, want 60s", MaxRetryAfter)
	}
}

func TestRetryAfterExceededError_MessageCarriesResetTime(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	cause := &httpStatusRetryAfterError{code: 429, msg: "Too Many Requests", retryAfter: "3600"}

	err := retryAfterExceededError(cause, time.Hour, now)

	msg := err.Error()
	for _, want := range []string{"Too Many Requests", "2026-12-06 11:00:00 UTC", "1h0m0s", "1m0s"} {
		if !strings.Contains(msg, want) {
			t.Errorf("Expected message to contain %q, got: %s", want, msg)
		}
	}
}

func TestWithRetryDelays_NegativeMaxRetriesRunsFnOnce(t *testing.T) {
	slept := recordRetrySleeps(t)
	callCount := 0
	err := WithRetryDelays(func() error {
		callCount++
		return ErrRateLimited
	}, -1, []time.Duration{1 * time.Millisecond})

	if callCount != 1 {
		t.Errorf("Expected fn to run once with a negative maxRetries, got %d calls", callCount)
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Errorf("Expected fn's error with a negative maxRetries, got: %v", err)
	}
	if len(*slept) != 0 {
		t.Errorf("Expected no retry sleep with a negative maxRetries, slept %v", *slept)
	}
}

func TestWithRetryDelays_EmptyDelaysFallBackToDefaultRetryDelays(t *testing.T) {
	for name, delays := range map[string][]time.Duration{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			slept := recordRetrySleeps(t)
			callCount := 0
			err := WithRetryDelays(func() error {
				callCount++
				return ErrRateLimited
			}, 2, delays)

			if !errors.Is(err, ErrRateLimited) {
				t.Errorf("Expected ErrRateLimited after retries, got: %v", err)
			}
			if callCount != 3 {
				t.Errorf("Expected 3 calls (1 initial + 2 retries), got %d", callCount)
			}
			if len(*slept) != 2 {
				t.Fatalf("Expected 2 sleeps, slept %v", *slept)
			}
			// Each sleep is the default delay for its attempt, plus jitter of at most 25%.
			for i, got := range *slept {
				base := DefaultRetryDelays[i]
				if got < base || got > base+base/4 {
					t.Errorf("sleep %d = %v, want within [%v, %v]", i, got, base, base+base/4)
				}
			}
		})
	}
}

func TestWithRetryDelays_NonRateLimitedPermissionDeniedNoRetry(t *testing.T) {
	callCount := 0
	permErr := &httpStatusError{code: 403, msg: "Resource not accessible by integration"}
	err := WithRetryDelays(func() error {
		callCount++
		return permErr
	}, 3, []time.Duration{1 * time.Millisecond})

	if err != permErr {
		t.Errorf("Expected original permission error, got: %v", err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call (no retry for permission denied), got %d", callCount)
	}
}

func TestWithRetryDelays_MaxRetriesExhaustedClearMessage(t *testing.T) {
	rateLimitErr := &httpStatusError{code: 429, msg: "Too Many Requests"}
	callCount := 0
	err := WithRetryDelays(func() error {
		callCount++
		return rateLimitErr
	}, 3, []time.Duration{1 * time.Millisecond})

	if err == nil {
		t.Fatal("Expected error after max retries, got nil")
	}
	if !IsRateLimited(err) {
		t.Errorf("Expected rate-limited error, got: %v", err)
	}
	if callCount != 4 {
		t.Errorf("Expected 4 calls (1 initial + 3 retries), got %d", callCount)
	}
}

func TestWithRetryDelays_504TriggersRetry(t *testing.T) {
	callCount := 0
	gatewayErr := &httpStatusError{code: 504, msg: "Gateway Timeout"}
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 3 {
			return gatewayErr
		}
		return nil
	}, 3, []time.Duration{1 * time.Millisecond})

	if err != nil {
		t.Errorf("Expected nil error after retry, got: %v", err)
	}
	if callCount != 3 {
		t.Errorf("Expected 3 calls (2 504s + 1 success), got %d", callCount)
	}
}

func TestWithRetryDelays_502TriggersRetry(t *testing.T) {
	callCount := 0
	badGatewayErr := &httpStatusError{code: 502, msg: "Bad Gateway"}
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 2 {
			return badGatewayErr
		}
		return nil
	}, 3, []time.Duration{1 * time.Millisecond})
	if err != nil {
		t.Errorf("Expected nil error after retry, got: %v", err)
	}
	if callCount != 2 {
		t.Errorf("Expected 2 calls, got %d", callCount)
	}
}

func TestWithRetryDelays_503TriggersRetry(t *testing.T) {
	callCount := 0
	unavailErr := &httpStatusError{code: 503, msg: "Service Unavailable"}
	err := WithRetryDelays(func() error {
		callCount++
		if callCount < 2 {
			return unavailErr
		}
		return nil
	}, 3, []time.Duration{1 * time.Millisecond})
	if err != nil {
		t.Errorf("Expected nil error after retry, got: %v", err)
	}
	if callCount != 2 {
		t.Errorf("Expected 2 calls, got %d", callCount)
	}
}

func TestWithRetryDelays_500DoesNotRetry(t *testing.T) {
	// 500 is not classified as transient — likely a real server-side bug.
	callCount := 0
	internalErr := &httpStatusError{code: 500, msg: "Internal Server Error"}
	err := WithRetryDelays(func() error {
		callCount++
		return internalErr
	}, 3, []time.Duration{1 * time.Millisecond})
	if err != internalErr {
		t.Errorf("Expected original 500 error, got: %v", err)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 call (no retry for 500), got %d", callCount)
	}
}

func TestApplyJitter_PositiveBiasRange(t *testing.T) {
	// Positive-only jitter: result lies in [base, base*1.25]. Positive bias
	// preserves the "delay at least the configured base" guarantee that the
	// existing TestWithRetryDelays_UsesLastDelayWhenAttemptsExceedDelayLength
	// test relies on, while still spreading retries to avoid thundering herd.
	base := 100 * time.Millisecond
	high := time.Duration(float64(base) * 1.25)
	sawAbove := false
	for i := 0; i < 200; i++ {
		got := applyJitter(base)
		if got < base || got > high {
			t.Fatalf("applyJitter(%v) = %v, outside [%v, %v]", base, got, base, high)
		}
		if got > base {
			sawAbove = true
		}
	}
	if !sawAbove {
		t.Errorf("Expected at least one jittered value strictly above base over 200 iterations; got all == base")
	}
}

func TestApplyJitter_ZeroBaseReturnsZero(t *testing.T) {
	if got := applyJitter(0); got != 0 {
		t.Errorf("applyJitter(0) = %v, want 0", got)
	}
}

// httpStatusError simulates an HTTP error with a status code for testing.
type httpStatusError struct {
	code int
	msg  string
}

func (e *httpStatusError) Error() string {
	return e.msg
}

func (e *httpStatusError) HTTPStatusCode() int {
	return e.code
}

// httpStatusRetryAfterError adds Retry-After header support for testing.
type httpStatusRetryAfterError struct {
	code       int
	msg        string
	retryAfter string
}

func (e *httpStatusRetryAfterError) Error() string {
	return e.msg
}

func (e *httpStatusRetryAfterError) HTTPStatusCode() int {
	return e.code
}

func (e *httpStatusRetryAfterError) RetryAfterSeconds() string {
	return e.retryAfter
}
