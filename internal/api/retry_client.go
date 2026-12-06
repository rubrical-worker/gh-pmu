package api

import "time"

// defaultClientMaxRetries is the retry budget applied to every API call routed
// through a retrying decorator. Three attempts after the initial call.
const defaultClientMaxRetries = 3

// nonIdempotentMutations lists GraphQL mutation operation names whose retry on a
// transient 5xx is unsafe. Unlike a 429 (the request is rejected before
// processing), a 502/504 from a gateway is ambiguous: the mutation may already
// have been applied server-side before the response was lost. Re-running these
// create-style operations would duplicate the artifact — a second issue,
// comment, label, field, or copied project (#858). They still retry on rate
// limits and on dial-phase network failures, which are safe to repeat; a
// post-write reset or timeout is as ambiguous as a 502/504 and is not retried
// (#957). Idempotent mutations (field updates, close/reopen, add/remove label)
// are absent here and keep full 5xx and network retry.
var nonIdempotentMutations = map[string]bool{
	"CreateIssue":          true,
	"AddComment":           true,
	"CreateLabel":          true,
	"CreateProjectV2Field": true,
	"CopyProjectV2":        true,
}

// retryingGraphQL decorates a GraphQLClient so every Mutate / Query call is
// transparently retried on retryable errors (rate limits + transient 5xx +
// network errors).
// All gh-pmu commands inherit this without per-call-site wrapping.
type retryingGraphQL struct {
	inner      GraphQLClient
	maxRetries int
	delays     []time.Duration
}

// newRetryingGraphQL wraps inner. delays may be nil to use DefaultRetryDelays.
func newRetryingGraphQL(inner GraphQLClient, maxRetries int, delays []time.Duration) *retryingGraphQL {
	if delays == nil {
		delays = DefaultRetryDelays
	}
	return &retryingGraphQL{inner: inner, maxRetries: maxRetries, delays: delays}
}

func (r *retryingGraphQL) Mutate(name string, mutation interface{}, vars map[string]interface{}) error {
	// Non-idempotent (create-style) mutations must not retry on a transient 5xx
	// or a post-write network error, either of which could double-execute the
	// write (#858); restrict them to rate limits and dial-phase network failures,
	// where the request never reached the server (#957). All other mutations
	// keep full retry semantics.
	shouldRetry := IsRetryable
	if nonIdempotentMutations[name] {
		shouldRetry = isSafeToRetryNonIdempotent
	}
	return withRetryPredicate(func() error {
		return r.inner.Mutate(name, mutation, vars)
	}, r.maxRetries, r.delays, shouldRetry)
}

// isSafeToRetryNonIdempotent reports whether a create-style mutation's failure
// left the server untouched: a rate limit (rejected before processing) or a
// dial-phase network failure (never sent).
func isSafeToRetryNonIdempotent(err error) bool {
	return IsRateLimited(err) || IsDialNetworkError(err)
}

func (r *retryingGraphQL) Query(name string, query interface{}, vars map[string]interface{}) error {
	return WithRetryDelays(func() error {
		return r.inner.Query(name, query, vars)
	}, r.maxRetries, r.delays)
}

// retryingRawGraphQL is the analog for raw / typed-batch GraphQL calls.
type retryingRawGraphQL struct {
	inner      RawGraphQLDoer
	maxRetries int
	delays     []time.Duration
}

func newRetryingRawGraphQL(inner RawGraphQLDoer, maxRetries int, delays []time.Duration) *retryingRawGraphQL {
	if delays == nil {
		delays = DefaultRetryDelays
	}
	return &retryingRawGraphQL{inner: inner, maxRetries: maxRetries, delays: delays}
}

func (r *retryingRawGraphQL) DoRaw(query string, headers map[string]string) ([]byte, error) {
	var data []byte
	err := WithRetryDelays(func() error {
		var inner error
		data, inner = r.inner.DoRaw(query, headers)
		return inner
	}, r.maxRetries, r.delays)
	return data, err
}

func (r *retryingRawGraphQL) DoRawBody(body []byte, headers map[string]string) ([]byte, error) {
	return r.doRawBody(body, headers, IsRetryable)
}

// nonIdempotentRawDoer is implemented by a raw doer that can send a request
// whose repeat is unsafe. Callers reach it through doRawGraphQLBodyNonIdempotent.
type nonIdempotentRawDoer interface {
	DoRawBodyNonIdempotent(body []byte, headers map[string]string) ([]byte, error)
}

// DoRawBodyNonIdempotent sends a create-style batch mutation (#974). Like a
// nonIdempotentMutations entry on Mutate, it retries only where the server was
// provably untouched — a rate limit or a dial-phase network failure — never on
// an ambiguous 502/503/504, which could apply the batch twice.
func (r *retryingRawGraphQL) DoRawBodyNonIdempotent(body []byte, headers map[string]string) ([]byte, error) {
	return r.doRawBody(body, headers, isSafeToRetryNonIdempotent)
}

func (r *retryingRawGraphQL) doRawBody(body []byte, headers map[string]string, shouldRetry func(error) bool) ([]byte, error) {
	var data []byte
	err := withRetryPredicate(func() error {
		var inner error
		data, inner = r.inner.DoRawBody(body, headers)
		return inner
	}, r.maxRetries, r.delays, shouldRetry)
	return data, err
}
