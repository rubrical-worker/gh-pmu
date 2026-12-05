//go:build integration

package testutil

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// authCapturingTransport records the Authorization header of each request and
// answers with an empty GraphQL result, so no request leaves the machine.
type authCapturingTransport struct {
	mu   sync.Mutex
	auth []string
}

func (a *authCapturingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	a.mu.Lock()
	a.auth = append(a.auth, req.Header.Get("Authorization"))
	a.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":{}}`)),
		Request:    req,
	}, nil
}

func TestSetupTestClient_UsesTestGHToken(t *testing.T) {
	const token = "test-gh-token-988"
	t.Setenv("TEST_GH_TOKEN", token)

	// go-gh builds its HTTP client on http.DefaultTransport when no transport
	// is given, so swapping it captures what the returned client sends.
	capture := &authCapturingTransport{}
	orig := http.DefaultTransport
	http.DefaultTransport = capture
	t.Cleanup(func() { http.DefaultTransport = orig })

	client := SetupTestClient(t)
	_, _ = client.GetProject("some-owner", 1)

	capture.mu.Lock()
	defer capture.mu.Unlock()
	if len(capture.auth) == 0 {
		t.Fatal("expected the client to send at least one request, it sent none")
	}
	want := "token " + token
	for i, got := range capture.auth {
		// Never print got: on failure it holds the real gh auth token.
		if got != want {
			t.Errorf("request %d: Authorization header is not built from TEST_GH_TOKEN (want %q, got a different value of length %d)", i, want, len(got))
		}
	}
}
