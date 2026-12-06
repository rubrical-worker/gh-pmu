package api

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// Every API request carries a finite timeout, so a stalled connection fails
// instead of hanging the command (#973).
func TestRequestTimeout_IsThirtySeconds(t *testing.T) {
	if RequestTimeout != 30*time.Second {
		t.Errorf("expected RequestTimeout to be 30s, got %v", RequestTimeout)
	}
}

// The raw GraphQL client is built with RequestTimeout when no override is given (#973).
func TestNewClientWithOptions_RawClientUsesRequestTimeout(t *testing.T) {
	client, err := NewClientWithOptions(ClientOptions{Transport: &headerCapturingTransport{}, AuthToken: "test-token"})
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	raw, ok := client.rawGQL.(*retryingRawGraphQL)
	if !ok {
		t.Fatalf("expected a retrying raw GraphQL client, got %T", client.rawGQL)
	}
	inner, ok := raw.inner.(*httpRawGraphQL)
	if !ok {
		t.Fatalf("expected an HTTP raw GraphQL client, got %T", raw.inner)
	}
	if inner.httpClient.Timeout != RequestTimeout {
		t.Errorf("expected the raw HTTP client timeout to be %v, got %v", RequestTimeout, inner.httpClient.Timeout)
	}
}

// The REST clients the commands build carry the same finite timeout as the
// GraphQL clients (#973).
func TestRESTClientOptions_UseRequestTimeout(t *testing.T) {
	if got := restClientOptions().Timeout; got != RequestTimeout {
		t.Errorf("expected the REST client timeout to be %v, got %v", RequestTimeout, got)
	}
}

// hangingServer starts a test server that accepts every request and never
// responds, and counts the requests it received. The handler is released when
// the client gives up or the test ends.
func hangingServer(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var hits int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv, &hits
}

// redirectTransport sends every request to the test server instead of GitHub.
type redirectTransport struct {
	target string
}

func (rt *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme = "http"
	req.URL.Host = rt.target
	return http.DefaultTransport.RoundTrip(req)
}

// newHangingClient builds a client whose requests go to a server that never
// responds, with a short request timeout so the test does not wait 30s.
func newHangingClient(t *testing.T, timeout time.Duration) (*Client, *int32) {
	t.Helper()
	srv, hits := hangingServer(t)
	client, err := NewClientWithOptions(ClientOptions{
		Host:      "github.com",
		AuthToken: "test-token",
		Transport: &redirectTransport{target: srv.Listener.Addr().String()},
		Timeout:   timeout,
	})
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	return client, hits
}

// assertTimeoutError fails unless err is a request timeout that the retry
// policy classifies as a retryable network error.
func assertTimeoutError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a timeout error from a server that never responds, got nil")
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected a timeout error, got: %v", err)
	}
	if !IsRetryable(err) {
		t.Errorf("expected the timeout to be retryable as a network error, got: %v", err)
	}
}

// A typed GraphQL request to a server that never responds returns a timeout
// error instead of blocking (#973).
func TestClient_TypedQueryToHangingServer_ReturnsTimeoutError(t *testing.T) {
	client, _ := newHangingClient(t, 200*time.Millisecond)
	inner := client.gql.(*retryingGraphQL).inner

	done := make(chan error, 1)
	go func() {
		var query struct{}
		done <- inner.Query("Test", &query, nil)
	}()
	select {
	case err := <-done:
		assertTimeoutError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("typed GraphQL request blocked on a server that never responds")
	}
}

// A raw GraphQL request to a server that never responds returns a timeout
// error instead of blocking (#973).
func TestClient_RawQueryToHangingServer_ReturnsTimeoutError(t *testing.T) {
	client, _ := newHangingClient(t, 200*time.Millisecond)
	inner := client.rawGQL.(*retryingRawGraphQL).inner

	done := make(chan error, 1)
	go func() {
		_, err := inner.DoRaw("{viewer{login}}", nil)
		done <- err
	}()
	select {
	case err := <-done:
		assertTimeoutError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("raw GraphQL request blocked on a server that never responds")
	}
}

// An idempotent query that times out is retried under the existing policy:
// the initial attempt plus defaultClientMaxRetries retries (#973).
func TestClient_QueryTimeout_RetriedUnderExistingPolicy(t *testing.T) {
	client, hits := newHangingClient(t, 100*time.Millisecond)
	retrying := newRetryingGraphQL(client.gql.(*retryingGraphQL).inner, defaultClientMaxRetries, []time.Duration{time.Millisecond})

	var query struct{}
	err := retrying.Query("Test", &query, nil)
	assertTimeoutError(t, err)
	if got, want := atomic.LoadInt32(hits), int32(defaultClientMaxRetries+1); got != want {
		t.Errorf("expected %d attempts for a timed-out query, got %d", want, got)
	}
}

func TestNewClient_ReturnsClient(t *testing.T) {
	// ACT: Create a new client
	client, err := NewClient()
	if err != nil {
		t.Skipf("Skipping - requires auth: %v", err)
	}

	// ASSERT: Client is not nil
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}
}

func TestNewClient_HasGraphQLClient(t *testing.T) {
	// Skip in CI - requires gh auth
	if testing.Short() {
		t.Skip("Skipping test that requires gh auth")
	}

	// ACT: Create a new client
	client, err := NewClient()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: GraphQL client is accessible
	if client.gql == nil {
		t.Fatal("Expected GraphQL client to be initialized")
	}
}

func TestNewClientWithOptions_CustomHost(t *testing.T) {
	// ARRANGE: Custom options with transport to avoid auth lookup
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		Host:      "github.example.com",
		Transport: transport,
		AuthToken: "test-token",
	}

	// ACT: Create client with options
	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: Client is created with custom host
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}
	if client.opts.Host != "github.example.com" {
		t.Errorf("Expected Host 'github.example.com', got %q", client.opts.Host)
	}
}

func TestClient_FeatureHeaders_Included(t *testing.T) {
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		EnableSubIssues:  true,
		EnableIssueTypes: true,
		Transport:        transport,
		AuthToken:        "test-token",
	}

	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Make a GraphQL request to trigger the transport
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	if !transport.called {
		t.Fatal("Expected transport to be called")
	}

	// Verify X-Github-Next header contains both feature flags
	ghNext := transport.capturedHeaders.Get("X-Github-Next")
	if ghNext == "" {
		t.Fatal("Expected X-Github-Next header to be set")
	}
	if !strings.Contains(ghNext, FeatureSubIssues) {
		t.Errorf("Expected X-Github-Next to contain %q, got %q", FeatureSubIssues, ghNext)
	}
	if !strings.Contains(ghNext, FeatureIssueTypes) {
		t.Errorf("Expected X-Github-Next to contain %q, got %q", FeatureIssueTypes, ghNext)
	}
}

func TestJoinFeatures_Empty(t *testing.T) {
	result := joinFeatures([]string{})
	if result != "" {
		t.Errorf("Expected empty string, got '%s'", result)
	}
}

func TestJoinFeatures_Single(t *testing.T) {
	result := joinFeatures([]string{"sub_issues"})
	if result != "sub_issues" {
		t.Errorf("Expected 'sub_issues', got '%s'", result)
	}
}

func TestJoinFeatures_Multiple(t *testing.T) {
	result := joinFeatures([]string{"sub_issues", "issue_types"})
	if result != "sub_issues,issue_types" {
		t.Errorf("Expected 'sub_issues,issue_types', got '%s'", result)
	}
}

func TestSetTestTransport(t *testing.T) {
	// Clear any existing transport
	SetTestTransport(nil)
	SetTestAuthToken("")
	testMu.Lock()
	isNil := testClientHook == nil
	testMu.Unlock()
	if !isNil {
		t.Fatal("Expected testClientHook to be nil after clearing both")
	}

	// Set a test transport
	transport := &headerCapturingTransport{}
	SetTestTransport(transport)
	testMu.Lock()
	hookSet := testClientHook != nil
	testMu.Unlock()
	if !hookSet {
		t.Fatal("Expected testClientHook to be set after SetTestTransport")
	}

	// Verify the hook applies the transport
	probe := &ClientOptions{}
	testMu.Lock()
	testClientHook(probe)
	testMu.Unlock()
	if probe.Transport != transport {
		t.Fatal("Expected hook to set transport")
	}

	// Clear the transport
	SetTestTransport(nil)
	testMu.Lock()
	isNil = testClientHook == nil
	testMu.Unlock()
	if !isNil {
		t.Fatal("Expected testClientHook to be nil after clearing")
	}
}

func TestSetTestAuthToken(t *testing.T) {
	// Clear any existing overrides
	SetTestTransport(nil)
	SetTestAuthToken("")
	testMu.Lock()
	isNil := testClientHook == nil
	testMu.Unlock()
	if !isNil {
		t.Fatal("Expected testClientHook to be nil after clearing both")
	}

	// Set a token
	SetTestAuthToken("test-token-123")
	testMu.Lock()
	hookSet := testClientHook != nil
	testMu.Unlock()
	if !hookSet {
		t.Fatal("Expected testClientHook to be set after SetTestAuthToken")
	}

	// Verify the hook applies the token
	probe := &ClientOptions{}
	testMu.Lock()
	testClientHook(probe)
	testMu.Unlock()
	if probe.AuthToken != "test-token-123" {
		t.Errorf("Expected hook to set token to 'test-token-123', got %q", probe.AuthToken)
	}

	// Clear the token
	SetTestAuthToken("")
	testMu.Lock()
	isNil = testClientHook == nil
	testMu.Unlock()
	if !isNil {
		t.Fatal("Expected testClientHook to be nil after clearing")
	}
}

func TestNewClient_UsesTestTransport(t *testing.T) {
	// Set up test transport
	transport := &headerCapturingTransport{}
	SetTestTransport(transport)
	SetTestAuthToken("test-token")
	defer func() {
		SetTestTransport(nil)
		SetTestAuthToken("")
	}()

	// Create client via NewClient() — should pick up test transport
	client, err := NewClient()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be created")
	}

	// Make a request to verify the test transport is actually used
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	if !transport.called {
		t.Fatal("Expected test transport to be used by NewClient()")
	}
}

func TestNewClientWithOptions_Transport(t *testing.T) {
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		Transport: transport,
		AuthToken: "test-token",
	}

	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Verify the transport is used for requests
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	if !transport.called {
		t.Fatal("Expected provided transport to be used for requests")
	}
}

func TestNewClientWithOptions_AllOptions(t *testing.T) {
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		Host:             "github.example.com",
		EnableSubIssues:  true,
		EnableIssueTypes: true,
		Transport:        transport,
		AuthToken:        "test-token",
	}

	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Verify all options were stored
	if client.opts.Host != "github.example.com" {
		t.Errorf("Expected Host 'github.example.com', got %q", client.opts.Host)
	}
	if !client.opts.EnableSubIssues {
		t.Error("Expected EnableSubIssues to be true")
	}
	if !client.opts.EnableIssueTypes {
		t.Error("Expected EnableIssueTypes to be true")
	}

	// Verify feature headers are set via actual request
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	ghNext := transport.capturedHeaders.Get("X-Github-Next")
	if !strings.Contains(ghNext, FeatureSubIssues) || !strings.Contains(ghNext, FeatureIssueTypes) {
		t.Errorf("Expected X-Github-Next to contain both features, got %q", ghNext)
	}
}

// headerCapturingTransport captures HTTP request headers for verification.
// Returns a minimal valid JSON response so GraphQL client doesn't error on parse.
type headerCapturingTransport struct {
	capturedHeaders http.Header
	called          bool
}

func (t *headerCapturingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.capturedHeaders = req.Header.Clone()
	t.called = true
	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(`{"data":{}}`)),
		Header:     make(http.Header),
	}, nil
}

func TestNewClientWithGraphQL(t *testing.T) {
	// Create mock GraphQL client
	mockGQL := &simpleGraphQLMock{}

	// Create client with mock
	client := NewClientWithGraphQL(mockGQL)

	// Assert client is created
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Assert the mock was set
	if client.gql != mockGQL {
		t.Error("Expected GraphQL client to be the mock")
	}
}

func TestNewClientWithOptions_DisabledFeatures(t *testing.T) {
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		EnableSubIssues:  false,
		EnableIssueTypes: false,
		Transport:        transport,
		AuthToken:        "test-token",
	}

	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Make a request and verify NO feature header is set
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	ghNext := transport.capturedHeaders.Get("X-Github-Next")
	if ghNext != "" {
		t.Errorf("Expected no X-Github-Next header when features disabled, got %q", ghNext)
	}
}

func TestNewClientWithOptions_OnlySubIssues(t *testing.T) {
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		EnableSubIssues:  true,
		EnableIssueTypes: false,
		Transport:        transport,
		AuthToken:        "test-token",
	}

	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Make a request and verify only sub_issues is in the header
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	ghNext := transport.capturedHeaders.Get("X-Github-Next")
	if ghNext != FeatureSubIssues {
		t.Errorf("Expected X-Github-Next to be %q, got %q", FeatureSubIssues, ghNext)
	}
}

func TestNewClientWithOptions_ReturnsErrorOnAuthFailure(t *testing.T) {
	// Ensure no test overrides are active
	SetTestTransport(nil)
	SetTestAuthToken("")

	// Use an invalid host to force auth failure
	opts := ClientOptions{
		Host: "invalid.nonexistent.example.com",
	}

	_, err := NewClientWithOptions(opts)
	// The go-gh library may or may not fail depending on environment.
	// If it fails, it should return a wrapped error.
	if err != nil {
		if !strings.Contains(err.Error(), "failed to create API client") {
			t.Errorf("Expected wrapped error, got: %v", err)
		}
	}
	// If it succeeds (e.g., gh auth has a default token), that's also valid.
}

func TestNewClientWithOptions_OnlyIssueTypes(t *testing.T) {
	transport := &headerCapturingTransport{}
	opts := ClientOptions{
		EnableSubIssues:  false,
		EnableIssueTypes: true,
		Transport:        transport,
		AuthToken:        "test-token",
	}

	client, err := NewClientWithOptions(opts)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if client == nil {
		t.Fatal("Expected client to be non-nil")
	}

	// Make a request and verify only issue_types is in the header
	var query struct{}
	_ = client.gql.Query("Test", &query, nil)

	ghNext := transport.capturedHeaders.Get("X-Github-Next")
	if ghNext != FeatureIssueTypes {
		t.Errorf("Expected X-Github-Next to be %q, got %q", FeatureIssueTypes, ghNext)
	}
}

// simpleGraphQLMock implements GraphQLClient for client_test.go testing
type simpleGraphQLMock struct{}

func (m *simpleGraphQLMock) Query(name string, query interface{}, variables map[string]interface{}) error {
	return nil
}

func (m *simpleGraphQLMock) Mutate(name string, mutation interface{}, variables map[string]interface{}) error {
	return nil
}

// TestGraphQLEndpoint covers #859: the raw GraphQL client must build the same
// GHES-aware endpoint the typed go-gh client does, rather than always
// https://api.<host>/graphql. Mirrors go-gh's unexported graphQLEndpoint.
func TestGraphQLEndpoint(t *testing.T) {
	cases := []struct {
		name string
		host string
		want string
	}{
		{"dotcom", "github.com", "https://api.github.com/graphql"},
		{"dotcom subdomain normalizes", "api.github.com", "https://api.github.com/graphql"},
		{"dotcom uppercase normalizes", "GITHUB.COM", "https://api.github.com/graphql"},
		{"ghes uses HOST/api/graphql", "github.example.com", "https://github.example.com/api/graphql"},
		{"ghes another host", "ghe.internal.corp", "https://ghe.internal.corp/api/graphql"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphQLEndpoint(tc.host); got != tc.want {
				t.Errorf("graphQLEndpoint(%q) = %q, want %q", tc.host, got, tc.want)
			}
		})
	}
}

// fixedBodyTransport answers every request with a 200 and the given body.
type fixedBodyTransport struct {
	body string
}

func (t *fixedBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(t.body)),
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

// jsonBodyOfSize builds a valid JSON document of exactly size bytes.
func jsonBodyOfSize(t *testing.T, size int) string {
	t.Helper()
	const prefix, suffix = `{"data":"`, `"}`
	pad := size - len(prefix) - len(suffix)
	if pad < 0 {
		t.Fatalf("size %d too small for a JSON document", size)
	}
	return prefix + strings.Repeat("a", pad) + suffix
}

// A raw GraphQL response larger than the read limit must fail with an error
// naming the limit, not be truncated into a JSON parse error (#991).
func TestDoRawBody_ResponseOverLimit_ReturnsSizeLimitError(t *testing.T) {
	h := &httpRawGraphQL{
		httpClient: &http.Client{Transport: &fixedBodyTransport{body: jsonBodyOfSize(t, rawResponseLimit+1)}},
		host:       "github.com",
	}

	data, err := h.DoRawBody([]byte(`{"query":"{viewer{login}}"}`), nil)
	if err == nil {
		t.Fatalf("expected a size-limit error, got %d bytes and no error", len(data))
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%d-byte limit", rawResponseLimit)) {
		t.Errorf("expected the error to name the %d-byte limit, got: %v", rawResponseLimit, err)
	}
	if _, isParseErr := err.(*undecodableResponseError); isParseErr {
		t.Errorf("expected a size-limit error, not a JSON parse error, got: %v", err)
	}
}

// A raw GraphQL response exactly at the read limit is returned unchanged (#991).
func TestDoRawBody_ResponseAtLimit_ReturnedUnchanged(t *testing.T) {
	body := jsonBodyOfSize(t, rawResponseLimit)
	h := &httpRawGraphQL{
		httpClient: &http.Client{Transport: &fixedBodyTransport{body: body}},
		host:       "github.com",
	}

	data, err := h.DoRawBody([]byte(`{"query":"{viewer{login}}"}`), nil)
	if err != nil {
		t.Fatalf("expected no error for a body at the limit, got: %v", err)
	}
	if string(data) != body {
		t.Errorf("expected the %d-byte body unchanged, got %d bytes", len(body), len(data))
	}
}

// statusHeaderTransport answers every request with the given status, headers
// and body.
type statusHeaderTransport struct {
	status int
	header http.Header
	body   string
}

func (t *statusHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: t.status,
		Body:       io.NopCloser(strings.NewReader(t.body)),
		Header:     t.header,
		Request:    req,
	}, nil
}

// A raw-path 429 carrying a Retry-After header must surface that delay through
// GetRetryAfter, so the retry loop waits as long as the server asked (#961).
func TestDoRawBody_429WithRetryAfter_GetRetryAfterReturnsDelay(t *testing.T) {
	h := &httpRawGraphQL{
		httpClient: &http.Client{Transport: &statusHeaderTransport{
			status: http.StatusTooManyRequests,
			header: http.Header{"Retry-After": []string{"7"}},
			body:   `{"message":"secondary rate limit"}`,
		}},
		host: "github.com",
	}

	_, err := h.DoRawBody([]byte(`{"query":"{viewer{login}}"}`), nil)
	if err == nil {
		t.Fatal("expected an error for a 429 response")
	}
	if !IsRateLimited(err) {
		t.Errorf("expected the 429 to be classified rate-limited, got: %v", err)
	}
	if got := GetRetryAfter(err); got != 7*time.Second {
		t.Errorf("GetRetryAfter = %v, want 7s", got)
	}
}

// A large non-200 body must not be copied whole into the error string: the
// message carries a bounded prefix marked as truncated, while the response
// context still reports the body's full length (#1038).
func TestDoRawBody_LargeNon200Body_ErrorCarriesBoundedTruncatedPrefix(t *testing.T) {
	const tail = "END-OF-BODY-SENTINEL"
	body := "<html>" + strings.Repeat("x", 64*1024) + tail
	h := &httpRawGraphQL{
		httpClient: &http.Client{Transport: &statusHeaderTransport{
			status: http.StatusBadGateway,
			header: http.Header{},
			body:   body,
		}},
		host: "github.com",
	}

	_, err := h.DoRawBody([]byte(`{"query":"{viewer{login}}"}`), nil)
	if err == nil {
		t.Fatal("expected an error for a 502 response")
	}
	msg := err.Error()
	if strings.Contains(msg, body) || strings.Contains(msg, tail) {
		t.Errorf("expected the %d-byte body not to appear in full, got a %d-byte message", len(body), len(msg))
	}
	if len(msg) > rawErrorBodyLimit+256 {
		t.Errorf("expected the message bounded near %d bytes, got %d", rawErrorBodyLimit, len(msg))
	}
	if !strings.Contains(msg, "<html>xxx") {
		t.Errorf("expected the message to keep the start of the body, got: %s", msg)
	}
	if !strings.Contains(msg, "truncated") {
		t.Errorf("expected the message to mark the body as truncated, got: %s", msg)
	}
	if !strings.Contains(msg, fmt.Sprintf("%d bytes", len(body))) {
		t.Errorf("expected the message to report the full body length %d, got: %s", len(body), msg)
	}
}

// A body within the bound is reported whole and is not marked truncated (#1038).
func TestRawHTTPError_SmallBody_ReportedWholeWithoutTruncationMark(t *testing.T) {
	err := &rawHTTPError{statusCode: 500, body: `{"message":"boom"}`}
	msg := err.Error()
	if !strings.HasSuffix(msg, `: {"message":"boom"}`) {
		t.Errorf("expected the whole small body at the end of the message, got: %s", msg)
	}
	if strings.Contains(msg, "truncated") {
		t.Errorf("expected no truncation mark for a small body, got: %s", msg)
	}
}

// Truncation must not split a multi-byte character: the prefix stays valid
// UTF-8 whatever byte the bound lands on (#1038).
func TestRawHTTPError_TruncationKeepsValidUTF8(t *testing.T) {
	for pad := 0; pad < 4; pad++ {
		err := &rawHTTPError{statusCode: 500, body: strings.Repeat("a", pad) + strings.Repeat("\u65e5", rawErrorBodyLimit)}
		if msg := err.Error(); !utf8.ValidString(msg) {
			t.Errorf("pad %d: expected a valid UTF-8 message, got invalid bytes", pad)
		}
	}
}

// raw403 runs a raw GraphQL request against a server answering 403 with body.
func raw403(t *testing.T, body string) error {
	t.Helper()
	h := &httpRawGraphQL{
		httpClient: &http.Client{Transport: &statusHeaderTransport{
			status: http.StatusForbidden,
			header: http.Header{},
			body:   body,
		}},
		host: "github.com",
	}
	_, err := h.DoRawBody([]byte(`{"query":"{viewer{login}}"}`), nil)
	if err == nil {
		t.Fatal("expected an error for a 403 response")
	}
	return err
}

// IsRateLimited classifies a 403 by the error's message, so bounding the
// message must not lose a rate-limit notice the body carries, wherever in the
// body it sits (#1038).
func TestDoRawBody_403RateLimitBody_StillRateLimitedOnceMessageIsBounded(t *testing.T) {
	const notice = "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."
	cases := []struct {
		name string
		body string
	}{
		{"notice within the bound", `{"message":"` + notice + `"}`},
		{"notice past the bound", "<html>" + strings.Repeat("x", 4*rawErrorBodyLimit) + notice + "</html>"},
		{"notice straddling the bound", strings.Repeat("x", rawErrorBodyLimit-len("You have exceeded a secondary rate li")) + notice},
		{"RATE_LIMITED code past the bound", strings.Repeat("x", 4*rawErrorBodyLimit) + `{"type":"RATE_LIMITED"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := raw403(t, tc.body)
			if !IsRateLimited(err) {
				t.Errorf("expected the 403 to be classified rate-limited, got a %d-byte message", len(err.Error()))
			}
			if len(err.Error()) > rawErrorBodyLimit+256 {
				t.Errorf("expected the message to stay bounded near %d bytes, got %d", rawErrorBodyLimit, len(err.Error()))
			}
		})
	}
}

// The truncation note and IsRateLimited must agree on what counts as
// rate-limit wording: every wording IsRateLimited matches, in a body cut off
// before it, still classifies the 403 as rate limited. Driven by the shared
// list, so wording added for IsRateLimited is checked here too (#1038).
func TestDoRawBody_403EveryRateLimitWordingPastTheBound_StillRateLimited(t *testing.T) {
	if len(rateLimitWordings) == 0 {
		t.Fatal("expected at least one rate-limit wording")
	}
	for _, wording := range rateLimitWordings {
		t.Run(wording, func(t *testing.T) {
			if !IsRateLimited(errors.New(wording)) {
				t.Fatalf("expected IsRateLimited to match the wording %q on its own", wording)
			}
			err := raw403(t, strings.Repeat("x", 4*rawErrorBodyLimit)+strings.ToUpper(wording))
			if strings.Contains(err.Error(), strings.ToUpper(wording)) {
				t.Fatalf("expected the wording %q to be cut from the message, got: %v", wording, err)
			}
			if !IsRateLimited(err) {
				t.Errorf("expected a 403 whose truncated body carries %q to be classified rate-limited, got: %v", wording, err)
			}
		})
	}
}

// A large 403 body with no rate-limit notice stays a plain permission failure:
// the truncation mark itself must not read as rate limiting (#1038).
func TestDoRawBody_Large403WithoutRateLimitNotice_NotRateLimited(t *testing.T) {
	err := raw403(t, `{"message":"Resource not accessible by integration"}`+strings.Repeat(" ", 4*rawErrorBodyLimit))
	if IsRateLimited(err) {
		t.Errorf("expected a 403 without a rate-limit notice not to be classified rate-limited, got: %v", err)
	}
}
