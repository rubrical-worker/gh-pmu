package api

import (
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
	graphql "github.com/cli/shurcooL-graphql"
)

// Common errors
var (
	ErrNotAuthenticated = errors.New("not authenticated - run 'gh auth login' first")
	ErrNotFound         = errors.New("resource not found")
	ErrRateLimited      = errors.New("API rate limit exceeded")

	// ErrFieldResolverUnavailable signals that GitHub's ProjectV2.fields GraphQL
	// resolver returned HTTP 500 ("Something went wrong while executing your
	// query"). This happens when project rows fail the ProjectV2FieldCommon
	// interface contract — e.g., the 2026-05-14 auto-rollout of Created/Closed/
	// Updated timestamp fields whose backing rows return null for required
	// (NON_NULL) name/dataType/id. Bulk fetches via `fields(first: N) { ... }`
	// crash; per-item reads and `field(name: ...)` lookups still work.
	//
	// Distinct from IsTransient5xx (502/503/504) which are retryable. 500 is
	// not retryable — the data shape causes the same crash each time. Callers
	// should detect this with IsFieldResolverUnavailable and fall back to
	// cached metadata rather than retrying.
	ErrFieldResolverUnavailable = errors.New("ProjectV2 field resolver unavailable")

	// ErrOwnerNotFound and ErrProjectNotFound keep two failures apart that a
	// joined error cannot distinguish: a login that resolves to no user or
	// organization, and an owner that exists but has no board at that number.
	// Collapsed, a typo in the owner reads as a missing project and sends the
	// user to fix the wrong argument — the misattribution fixed in #861.
	//
	// Neither covers "the board exists but has no Backlog view": that is not a
	// failure at all, and is reported as a false found flag (#901).
	ErrOwnerNotFound   = errors.New("project owner not found")
	ErrProjectNotFound = errors.New("project not found")
)

// APIError wraps GitHub API errors with additional context
type APIError struct {
	Operation string
	Resource  string
	Err       error
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: %v", e.Operation, e.Resource, e.Err)
}

func (e *APIError) Unwrap() error {
	return e.Err
}

// ExitCodePartialSuccess is the process exit code for a command that created a
// resource and then failed a later step — the numbering #914 tranche A proposes,
// so that contract can absorb it rather than renumber it (#929).
const ExitCodePartialSuccess = 6

// PartialSuccessError reports that a resource was created but one or more later
// steps failed. It is distinct from total failure because a caller retrying the
// command would create a duplicate: the resource already exists (#929).
//
// A command that completed some of its work without creating anything (a branch
// close that moved only some issues, a view that loaded only some) sets Done
// instead of Resource, and the message reports that work (#938).
type PartialSuccessError struct {
	Resource string   // what was created, e.g. "issue #42"
	URL      string   // where it lives, so the caller can find it without a lookup
	Done     string   // what completed when nothing was created, e.g. "closed branch release/v1"
	Steps    []string // the steps that failed after creation, in order
	Err      error    // the first underlying failure
}

func (e *PartialSuccessError) Error() string {
	if e.Done != "" {
		return fmt.Sprintf("partial success: %s, but %s failed: %v", e.Done, strings.Join(e.Steps, ", "), e.Err)
	}
	where := e.Resource
	if e.URL != "" {
		where = fmt.Sprintf("%s (%s)", e.Resource, e.URL)
	}
	return fmt.Sprintf("partial success: created %s, but %s failed: %v — do not retry the create",
		where, strings.Join(e.Steps, ", "), e.Err)
}

func (e *PartialSuccessError) Unwrap() error {
	return e.Err
}

// IsPartialSuccess reports whether err is, or wraps, a PartialSuccessError.
func IsPartialSuccess(err error) bool {
	var partial *PartialSuccessError
	return errors.As(err, &partial)
}

// IsNotFound checks if an error indicates a resource was not found
func IsNotFound(err error) bool {
	if errors.Is(err, ErrNotFound) {
		return true
	}
	if err == nil {
		return false
	}
	// Check for GraphQL "not found" patterns
	if mentionsNotFound(err.Error()) {
		return true
	}
	// A raw GraphQL error's message carries only the leading bytes of its
	// body (#1038), so wording past the cut is matched against the whole
	// body (#1061).
	var raw *rawHTTPError
	return errors.As(err, &raw) && mentionsNotFound(raw.body)
}

// mentionsNotFound reports whether s carries GraphQL "not found" wording.
func mentionsNotFound(s string) bool {
	return strings.Contains(s, "Could not resolve") ||
		strings.Contains(s, "NOT_FOUND")
}

// httpStatusCoder is implemented by errors that carry an HTTP status code.
// go-gh's api.HTTPError satisfies this interface.
type httpStatusCoder interface {
	HTTPStatusCode() int
}

// retryAfterProvider is implemented by errors that carry a Retry-After value.
type retryAfterProvider interface {
	RetryAfterSeconds() string
}

// IsRateLimited checks if an error indicates rate limiting.
// Detects rate limits via:
//   - Sentinel ErrRateLimited
//   - HTTP 429 status code (any 429 is a rate limit)
//   - HTTP 403 with rate-limit messaging (GitHub secondary rate limits)
//   - Error message containing "rate limit", "RATE_LIMITED" or
//     "non-200 OK status code: 429", matched case-insensitively
//
// Non-rate-limit 403 errors (e.g., permission denied) are NOT retried.
func IsRateLimited(err error) bool {
	if errors.Is(err, ErrRateLimited) {
		return true
	}
	if err == nil {
		return false
	}

	// Check HTTP status code via interface
	var sc httpStatusCoder
	if errors.As(err, &sc) {
		code := sc.HTTPStatusCode()
		if code == 429 {
			return true
		}
		if code == 403 {
			return mentionsRateLimit(err.Error())
		}
	}

	// Fallback: string-based detection for non-HTTP errors. shurcooL-graphql
	// surfaces a typed-client 429 as "non-200 OK status code: 429 ..." (#961),
	// and message checks ignore case.
	return strings.Contains(strings.ToLower(err.Error()), "non-200 ok status code: 429") ||
		mentionsRateLimit(err.Error())
}

// rateLimitWordings are the lowercase phrases that mark a message as reporting
// a rate limit. It is the one list: IsRateLimited and the note rawHTTPError
// adds when it truncates a body both match through mentionsRateLimit, so a
// wording added here reaches both (#1038).
var rateLimitWordings = []string{"rate limit", "rate_limited"}

// mentionsRateLimit reports whether s carries any of rateLimitWordings,
// ignoring case.
func mentionsRateLimit(s string) bool {
	s = strings.ToLower(s)
	for _, wording := range rateLimitWordings {
		if strings.Contains(s, wording) {
			return true
		}
	}
	return false
}

// IsTransient5xx checks if an error indicates a transient server-side failure
// from the upstream API. Detects via the httpStatusCoder interface for the
// canonical transient status codes: 502 Bad Gateway, 503 Service Unavailable,
// 504 Gateway Timeout. 500 (Internal Server Error) and 501 (Not Implemented)
// are intentionally excluded — they typically indicate a real bug rather than
// a recoverable transient condition. 429 is handled by IsRateLimited, not here.
//
// Falls back to string-pattern matching for errors that do not satisfy
// httpStatusCoder. shurcoolGraphQL (used by go-gh's typed GraphQL client)
// produces plain fmt.Errorf strings of the form "non-200 OK status code: 504
// Gateway Timeout body: ..." — the string fallback recovers retryability for
// those cases. Mirrors the existing string fallback in IsRateLimited.
func IsTransient5xx(err error) bool {
	if err == nil {
		return false
	}
	var sc httpStatusCoder
	if errors.As(err, &sc) {
		switch sc.HTTPStatusCode() {
		case 502, 503, 504:
			return true
		}
		return false
	}
	// String fallback for errors without HTTP status interface.
	msg := err.Error()
	return strings.Contains(msg, "non-200 OK status code: 502") ||
		strings.Contains(msg, "non-200 OK status code: 503") ||
		strings.Contains(msg, "non-200 OK status code: 504")
}

// Winsock error numbers. On Windows a refused or reset connection carries these,
// not Go's invented syscall.ECONNREFUSED / ECONNRESET, so errors.Is against the
// syscall names alone misses them. Defined as plain Errno values so the checks
// compile, and are tested, on every platform (#957).
const (
	wsaeConnAborted syscall.Errno = 10053
	wsaeConnReset   syscall.Errno = 10054
	wsaeTimedOut    syscall.Errno = 10060
	wsaeConnRefused syscall.Errno = 10061
)

// netOpTextRe matches the text Go's *net.OpError produces once a client has
// flattened it into a string: "dial tcp 140.82.114.5:443: ...",
// "read tcp 10.0.0.1:5000->140.82.114.5:443: ..." or "dial tcp: lookup ...".
// Group 1 is the operation. Matching that shape rather than a bare phrase such
// as "connection refused" keeps free text that mentions a phrase from being
// read as a network failure (#957).
var netOpTextRe = regexp.MustCompile(`(?:^|[\s:"])(dial|read|write) (?:tcp|udp)[46]?(?: \S+)?: `)

// dnsTextRe matches a flattened *net.DNSError: "lookup api.github.com: no such
// host" or "lookup api.github.com on 8.8.8.8:53: no such host".
var dnsTextRe = regexp.MustCompile(`lookup \S+(?: on \S+)?: no such host`)

func isConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaeConnRefused)
}

func isConnReset(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, wsaeConnReset) ||
		errors.Is(err, wsaeConnAborted)
}

// isGraphQLResponseError reports whether err is a GraphQL errors[] answer from
// the server, as shurcooL-graphql or go-gh return it. The server answered, so
// it is never a network error, whatever its message text says.
func isGraphQLResponseError(err error) bool {
	var shurcoolErrs graphql.Errors
	if errors.As(err, &shurcoolErrs) {
		return true
	}
	var ghErr *ghapi.GraphQLError
	return errors.As(err, &ghErr)
}

// IsNetworkError reports whether err is a connection-level failure: a dial
// timeout, a refused or reset connection, a DNS failure or a body cut short.
// Such an error carries no HTTP status, because no response arrived. An error
// that does carry one (4xx, 5xx) is never a network error, and neither is a
// GraphQL response error (#957).
//
// Typed errors are checked first. A plain-text error counts only when its text
// has the shape of a flattened *net.OpError or *net.DNSError (netOpTextRe,
// dnsTextRe), never for a phrase found elsewhere in the message.
func IsNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var sc httpStatusCoder
	if errors.As(err, &sc) {
		return false
	}
	if isGraphQLResponseError(err) {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	if isConnRefused(err) || isConnReset(err) || errors.Is(err, wsaeTimedOut) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := err.Error()
	return netOpTextRe.MatchString(msg) || dnsTextRe.MatchString(msg)
}

// networkErrorCause returns a short description of a network error's cause for
// the retry warning, e.g. "dial timeout" or "connection reset" (#957). It
// assumes IsNetworkError(err) is true.
func networkErrorCause(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "DNS lookup failed"
	}
	isTimeout := errors.Is(err, wsaeTimedOut)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		isTimeout = true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		switch {
		case isTimeout:
			return "dial timeout"
		case isConnRefused(err):
			return "connection refused"
		}
		return "dial failed"
	}
	switch {
	case isConnRefused(err):
		return "connection refused"
	case isConnReset(err):
		return "connection reset"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed unexpectedly"
	case isTimeout:
		return "timeout"
	}
	// Plain text: Unix and Windows wordings of the same failures.
	msg := err.Error()
	m := netOpTextRe.FindStringSubmatch(msg)
	isDial := m != nil && m[1] == "dial"
	switch {
	case dnsTextRe.MatchString(msg):
		return "DNS lookup failed"
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "actively refused"):
		return "connection refused"
	case strings.Contains(msg, "connection reset by peer") || strings.Contains(msg, "forcibly closed by the remote host"):
		return "connection reset"
	case isDial && strings.Contains(msg, "i/o timeout"):
		return "dial timeout"
	case isDial:
		return "dial failed"
	case strings.Contains(msg, "i/o timeout"):
		return "timeout"
	}
	return "connection failed"
}

// IsDialNetworkError reports whether err is a network failure that provably
// happened before the request reached the server: a failed dial (timeout,
// refused) or a DNS lookup failure. A reset, read timeout or truncated body
// after the request was written is excluded — like a 502/504, the server may
// already have applied it. Non-idempotent mutations retry only on this
// (#858, #957).
func IsDialNetworkError(err error) bool {
	if !IsNetworkError(err) {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return opErr.Op == "dial"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	if isConnRefused(err) {
		return true
	}
	// Plain text: the flattened OpError names its operation; a DNS failure
	// happens before the dial.
	msg := err.Error()
	if m := netOpTextRe.FindStringSubmatch(msg); m != nil && m[1] == "dial" {
		return true
	}
	return dnsTextRe.MatchString(msg)
}

// IsRetryable returns true if an error should trigger automatic retry. It
// composes IsRateLimited (429, rate-limited 403), IsTransient5xx
// (502/503/504) and IsNetworkError (connection-level failures, #957).
// Callers that need rate-limit-only semantics should keep using
// IsRateLimited directly.
func IsRetryable(err error) bool {
	return IsRateLimited(err) || IsTransient5xx(err) || IsNetworkError(err)
}

// GetRetryAfter extracts a Retry-After duration from an error, if available.
// Returns 0 if no Retry-After information is present. A positive number of
// seconds too large for a time.Duration — or for an int64 — saturates at
// retryAfterSaturated rather than overflowing or reading as absent (#1041).
func GetRetryAfter(err error) time.Duration {
	var rap retryAfterProvider
	if errors.As(err, &rap) {
		if s := rap.RetryAfterSeconds(); s != "" {
			seconds, parseErr := strconv.ParseInt(s, 10, 64)
			switch {
			case errors.Is(parseErr, strconv.ErrRange):
				// ParseInt clamps an out-of-range value to the nearest bound, so
				// the sign survives: only a positive one is a wait.
				if seconds > 0 {
					return retryAfterSaturated
				}
			case parseErr != nil || seconds <= 0:
			case seconds > int64(retryAfterSaturated/time.Second):
				return retryAfterSaturated
			default:
				return time.Duration(seconds) * time.Second
			}
		}
	}
	return 0
}

// IsFieldResolverUnavailable returns true when err signals that GitHub's
// ProjectV2.fields resolver is failing. Detected via:
//   - errors.Is match against ErrFieldResolverUnavailable (already-wrapped)
//   - HTTP 500 via httpStatusCoder
//   - Error message containing "Something went wrong while executing"
//     (canonical GitHub GraphQL 5xx body phrasing — surfaces from
//     shurcoolGraphQL as a plain string when errors[] is non-empty and data
//     is null)
//   - Error message containing "non-200 OK status code: 500" (shurcoolGraphQL
//     wire format when go-gh's HTTPError interface isn't carried through)
//
// Excludes 502/503/504 — those are transient and retryable via WithRetry.
// Excludes 401/403/404/429 — those have their own classifiers.
func IsFieldResolverUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrFieldResolverUnavailable) {
		return true
	}

	// HTTP status code via interface (primary detection when go-gh's
	// HTTPError propagates through).
	var sc httpStatusCoder
	if errors.As(err, &sc) {
		return sc.HTTPStatusCode() == 500
	}

	// String fallback for shurcoolGraphQL's plain fmt.Errorf path.
	msg := err.Error()
	return strings.Contains(msg, "Something went wrong while executing") ||
		strings.Contains(msg, "non-200 OK status code: 500")
}

// IsAuthError checks if an error indicates authentication issues.
// Detects auth errors via:
//   - Sentinel ErrNotAuthenticated
//   - HTTP 401 status code (via httpStatusCoder interface)
//   - Error message containing "non-200 OK status code: 401", "authentication"
//     or "not authenticated" (fallback)
func IsAuthError(err error) bool {
	if errors.Is(err, ErrNotAuthenticated) {
		return true
	}
	if err == nil {
		return false
	}

	// Check HTTP status code via interface (primary detection)
	var sc httpStatusCoder
	if errors.As(err, &sc) {
		return sc.HTTPStatusCode() == 401
	}

	// Fallback: string-based detection for non-HTTP errors. A bare "401" is
	// never matched (an issue number or timestamp can contain it); only the
	// shurcooL-graphql status prefix for a typed-client 401 counts (#961).
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "non-200 ok status code: 401") ||
		strings.Contains(msg, "authentication") ||
		strings.Contains(msg, "not authenticated")
}

// WrapError wraps an API error with operation context
func WrapError(operation, resource string, err error) error {
	if err == nil {
		return nil
	}

	// Check for specific error types and wrap accordingly
	if IsRateLimited(err) {
		return &APIError{
			Operation: operation,
			Resource:  resource,
			Err:       ErrRateLimited,
		}
	}

	if IsNotFound(err) {
		return &APIError{
			Operation: operation,
			Resource:  resource,
			Err:       ErrNotFound,
		}
	}

	return &APIError{
		Operation: operation,
		Resource:  resource,
		Err:       err,
	}
}
