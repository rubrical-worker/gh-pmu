package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cli/go-gh/v2/pkg/api"
	"github.com/cli/go-gh/v2/pkg/auth"
)

// FeatureSubIssues is the GitHub API preview header for sub-issues
const FeatureSubIssues = "sub_issues"

// FeatureIssueTypes is the GitHub API preview header for issue types
const FeatureIssueTypes = "issue_types"

// RequestTimeout is the time limit for each GitHub API request, so a stalled
// connection fails with a timeout error instead of hanging the command (#973).
// The retrying decorators treat that timeout as a network error, so an
// idempotent request is retried under the usual policy.
const RequestTimeout = 30 * time.Second

// testClientHook is set by SetTestTransport/SetTestAuthToken to override
// client options during testing. nil in production use.
var (
	testMu         sync.Mutex
	testClientHook func(*ClientOptions)
)

// testState holds the current test override values, guarded by testMu.
var testState struct {
	transport http.RoundTripper
	token     string
}

// SetTestTransport sets a custom HTTP transport for testing purposes.
// This overrides the transport used by NewClient(). Call with nil to clear.
// Intended for use in test code only.
func SetTestTransport(t http.RoundTripper) {
	testMu.Lock()
	defer testMu.Unlock()
	testState.transport = t
	rebuildTestHook()
}

// SetTestAuthToken sets a custom auth token for testing purposes.
// This overrides the token used by NewClient(). Call with "" to clear.
// Intended for use in test code only.
func SetTestAuthToken(token string) {
	testMu.Lock()
	defer testMu.Unlock()
	testState.token = token
	rebuildTestHook()
}

// rebuildTestHook updates testClientHook from current testState. Caller must hold testMu.
func rebuildTestHook() {
	if testState.transport == nil && testState.token == "" {
		testClientHook = nil
		return
	}
	t, tok := testState.transport, testState.token
	testClientHook = func(opts *ClientOptions) {
		if t != nil {
			opts.Transport = t
		}
		if tok != "" {
			opts.AuthToken = tok
		}
	}
}

// GraphQLClient interface allows mocking the GitHub GraphQL client for testing
type GraphQLClient interface {
	Query(name string, query interface{}, variables map[string]interface{}) error
	Mutate(name string, mutation interface{}, variables map[string]interface{}) error
}

// RawGraphQLDoer executes raw GraphQL queries and returns the full response bytes.
// This is used for dynamic/batch queries with aliased fields that don't fit typed clients.
type RawGraphQLDoer interface {
	DoRaw(query string, headers map[string]string) ([]byte, error)
	DoRawBody(body []byte, headers map[string]string) ([]byte, error)
}

// Client wraps the GitHub GraphQL API client with project management features
type Client struct {
	gql    GraphQLClient
	rawGQL RawGraphQLDoer
	opts   ClientOptions

	// assigneeCache memoizes ResolveAssignee results for the life of the client,
	// which is one CLI invocation. Lazily created.
	assigneeCache map[string]resolvedAssignee

	// issueFieldsUnsupported records, for the life of the client, that the
	// server's schema rejected the organization issue field fragment, so reads
	// omit it up front (#935).
	issueFieldsUnsupported bool

	// warnOut receives client warnings; nil means os.Stderr.
	warnOut io.Writer
}

// ClientOptions configures the API client
type ClientOptions struct {
	// Host is the GitHub hostname (default: github.com)
	Host string

	// EnableSubIssues enables the sub_issues feature preview
	EnableSubIssues bool

	// EnableIssueTypes enables the issue_types feature preview
	EnableIssueTypes bool

	// Transport specifies the HTTP transport for API requests (for testing)
	Transport http.RoundTripper

	// AuthToken is the authorization token (for testing)
	AuthToken string

	// Timeout overrides RequestTimeout for each request (for testing);
	// zero means RequestTimeout.
	Timeout time.Duration
}

// NewClient creates a new API client with default options
func NewClient() (*Client, error) {
	opts := ClientOptions{
		EnableSubIssues:  true,
		EnableIssueTypes: true,
	}
	// Apply test overrides if set (hook is nil in production builds)
	if testClientHook != nil {
		testClientHook(&opts)
	}
	return NewClientWithOptions(opts)
}

// NewClientWithOptions creates a new API client with custom options
func NewClientWithOptions(opts ClientOptions) (*Client, error) {
	// Build headers with feature previews
	headers := make(map[string]string)

	// Add GraphQL feature preview headers
	// These enable beta features in the GitHub API
	featureHeaders := []string{}
	if opts.EnableSubIssues {
		featureHeaders = append(featureHeaders, FeatureSubIssues)
	}
	if opts.EnableIssueTypes {
		featureHeaders = append(featureHeaders, FeatureIssueTypes)
	}

	if len(featureHeaders) > 0 {
		// GitHub uses X-Github-Next for feature previews
		headers["X-Github-Next"] = joinFeatures(featureHeaders)
	}

	// Create GraphQL client options
	apiOpts := api.ClientOptions{
		Headers: headers,
		Timeout: RequestTimeout,
	}

	if opts.Host != "" {
		apiOpts.Host = opts.Host
	}
	if opts.Transport != nil {
		apiOpts.Transport = opts.Transport
	}
	if opts.AuthToken != "" {
		apiOpts.AuthToken = opts.AuthToken
	}
	if opts.Timeout > 0 {
		apiOpts.Timeout = opts.Timeout
	}

	// Create the GraphQL client
	gql, err := api.NewGraphQLClient(apiOpts)
	if err != nil {
		return nil, fmt.Errorf("failed to create API client: %w", err)
	}

	// Create raw HTTP client for dynamic/batch GraphQL queries
	httpClient, err := api.NewHTTPClient(apiOpts)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}

	return &Client{
		gql:    newRetryingGraphQL(gql, defaultClientMaxRetries, nil),
		rawGQL: newRetryingRawGraphQL(&httpRawGraphQL{httpClient: httpClient, host: opts.Host}, defaultClientMaxRetries, nil),
		opts:   opts,
	}, nil
}

// NewClientWithGraphQL creates a Client with a custom GraphQL client (for testing)
func NewClientWithGraphQL(gql GraphQLClient) *Client {
	return &Client{gql: gql}
}

// NewRESTClient creates a go-gh REST client resolved from the gh environment,
// as api.DefaultRESTClient does, but with RequestTimeout applied so a stalled
// REST call fails instead of hanging the command (#973).
func NewRESTClient() (*api.RESTClient, error) {
	return api.NewRESTClient(restClientOptions())
}

// restClientOptions returns the options NewRESTClient builds its client with.
func restClientOptions() api.ClientOptions {
	return api.ClientOptions{Timeout: RequestTimeout}
}

// rawResponseLimit is the largest raw GraphQL response body DoRawBody accepts.
const rawResponseLimit = 10 * 1024 * 1024 // 10 MB

// httpRawGraphQL implements RawGraphQLDoer using go-gh's HTTP client.
type httpRawGraphQL struct {
	httpClient *http.Client
	host       string
}

// DoRaw executes a raw GraphQL query and returns the full JSON response bytes.
// Extra headers (e.g. feature previews) are merged into the request.
func (h *httpRawGraphQL) DoRaw(query string, headers map[string]string) ([]byte, error) {
	body, err := json.Marshal(map[string]interface{}{"query": query})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal GraphQL request: %w", err)
	}
	return h.DoRawBody(body, headers)
}

// DoRawBody sends a pre-built JSON request body to the GraphQL endpoint.
// Use this for mutations with variables where the body is already constructed.
func (h *httpRawGraphQL) DoRawBody(body []byte, headers map[string]string) ([]byte, error) {
	host := h.host
	if host == "" {
		// Resolve the default host the same way go-gh does (GH_HOST, then gh
		// config hosts, then github.com) so the raw path targets the configured
		// host — not a hardcoded api.github.com — and stays in sync with the
		// typed client (#859).
		host, _ = auth.DefaultHost()
	}
	url := graphQLEndpoint(host)

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create GraphQL request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GraphQL request failed: %w", err)
	}
	defer resp.Body.Close()

	// Read one byte past the limit so an oversized response is detected rather
	// than silently truncated into a JSON parse error (#991).
	data, err := io.ReadAll(io.LimitReader(resp.Body, rawResponseLimit+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read GraphQL response: %w", err)
	}

	// The status and request id are captured here, while the response is in
	// hand: once only the body bytes leave this function, an empty or truncated
	// body is undiagnosable after the fact (#956).
	requestID := resp.Header.Get("X-Github-Request-Id")
	if resp.StatusCode != http.StatusOK {
		return nil, &rawHTTPError{
			statusCode: resp.StatusCode,
			requestID:  requestID,
			retryAfter: resp.Header.Get("Retry-After"),
			body:       string(data),
		}
	}
	if len(data) > rawResponseLimit {
		if requestID == "" {
			requestID = "none"
		}
		return nil, fmt.Errorf("GraphQL response exceeds the %d-byte limit (status %d, X-Github-Request-Id %s)", rawResponseLimit, resp.StatusCode, requestID)
	}
	if !json.Valid(data) {
		return nil, newUndecodableResponseError(resp.StatusCode, requestID, data)
	}

	return data, nil
}

// responseContext names the request id and body length of a raw GraphQL
// response, the details needed to trace a failed request with GitHub (#956).
func responseContext(requestID string, bodyLen int) string {
	if requestID == "" {
		requestID = "none"
	}
	return fmt.Sprintf("X-Github-Request-Id %s, %d bytes", requestID, bodyLen)
}

// undecodableResponseError reports a response whose status said success but
// whose body is empty or not JSON, such as a connection dropped mid-body (#956).
// It deliberately carries no HTTP status interface: a 200 is not a transient
// 5xx, and the retry classifiers must not treat it as one.
type undecodableResponseError struct {
	statusCode int
	requestID  string
	bodyLen    int
	cause      string
}

func newUndecodableResponseError(statusCode int, requestID string, data []byte) *undecodableResponseError {
	var probe json.RawMessage
	cause := "invalid JSON"
	if err := json.Unmarshal(data, &probe); err != nil {
		cause = err.Error()
	}
	return &undecodableResponseError{statusCode: statusCode, requestID: requestID, bodyLen: len(data), cause: cause}
}

func (e *undecodableResponseError) Error() string {
	return fmt.Sprintf("GraphQL response could not be decoded (status %d, %s): %s",
		e.statusCode, responseContext(e.requestID, e.bodyLen), e.cause)
}

// graphQLEndpoint builds the GraphQL API endpoint URL for host, mirroring go-gh's
// (unexported) api.graphQLEndpoint so the raw client matches the typed client in
// every configuration (#859). GitHub Enterprise Server uses HOST/api/graphql;
// GitHub.com (and its subdomains, which NormalizeHostname collapses) uses
// api.HOST/graphql. The niche github.localhost and internal "garage" cases the
// typed client special-cases are unexported and not reachable by gh-pmu users.
func graphQLEndpoint(host string) string {
	host = auth.NormalizeHostname(host)
	if auth.IsEnterprise(host) {
		return fmt.Sprintf("https://%s/api/graphql", host)
	}
	return fmt.Sprintf("https://api.%s/graphql", host)
}

// rawHTTPError surfaces the upstream status code through the httpStatusCoder
// interface so IsRetryable / IsTransient5xx can classify failures from the
// raw GraphQL path the same way as typed go-gh errors. It also carries the
// response's Retry-After header through retryAfterProvider, so GetRetryAfter
// can honor the delay the server asked for (#961).
type rawHTTPError struct {
	statusCode int
	requestID  string
	retryAfter string
	body       string
}

// rawErrorBodyLimit bounds how much of a non-200 response body the error
// message carries. A gateway error page can run to megabytes, and the message
// is printed, logged and wrapped by every caller (#1038).
const rawErrorBodyLimit = 512

// RetryAfterSeconds returns the raw Retry-After header value, or "" when the
// response carried none.
func (e *rawHTTPError) RetryAfterSeconds() string {
	return e.retryAfter
}

// Error reports the status, the request id, the body's full length and at most
// rawErrorBodyLimit bytes of the body, marked as truncated when cut (#1038).
func (e *rawHTTPError) Error() string {
	return fmt.Sprintf("GraphQL request returned status %d (%s): %s",
		e.statusCode, responseContext(e.requestID, len(e.body)), e.boundedBody())
}

// boundedBody returns the body whole when it fits rawErrorBodyLimit, otherwise
// its leading bytes, cut on a character boundary, followed by a truncation mark.
//
// IsRateLimited classifies a 403 by searching this error's message for
// rate-limit wording, so a notice the cut would drop is restated in the mark:
// a rate-limited 403 stays retryable wherever in the body its notice sits.
func (e *rawHTTPError) boundedBody() string {
	if len(e.body) <= rawErrorBodyLimit {
		return e.body
	}
	cut := rawErrorBodyLimit
	for cut > 0 && !utf8.RuneStart(e.body[cut]) {
		cut--
	}
	shown := e.body[:cut]
	note := ""
	if mentionsRateLimit(e.body) && !mentionsRateLimit(shown) {
		note = "; the omitted part reports a rate limit"
	}
	return fmt.Sprintf("%s... [truncated: first %d bytes shown%s]", shown, cut, note)
}

// mentionsRateLimit reports whether s carries the rate-limit wording
// IsRateLimited matches in a 403's message.
func mentionsRateLimit(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "rate limit") || strings.Contains(s, "rate_limited")
}

func (e *rawHTTPError) HTTPStatusCode() int {
	return e.statusCode
}

// joinFeatures joins feature names with commas
func joinFeatures(features []string) string {
	return strings.Join(features, ",")
}
