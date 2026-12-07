//go:build integration

package testutil

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeGHEnv marks a run of this test binary as a stand-in for gh, and
// fakeGHLogEnv names the file that stand-in appends its GH_TOKEN to.
const (
	fakeGHEnv    = "TESTUTIL_FAKE_GH"
	fakeGHLogEnv = "TESTUTIL_FAKE_GH_LOG"
)

// TestMain lets the test binary stand in for gh: started with fakeGHEnv set,
// it reports the GH_TOKEN it was given and exits without running any test.
func TestMain(m *testing.M) {
	if os.Getenv(fakeGHEnv) == "1" {
		os.Exit(runFakeGH())
	}
	os.Exit(m.Run())
}

// runFakeGH prints the GH_TOKEN this process received, appends it as one line
// to the fakeGHLogEnv file when one is named, and prints an issue URL so a
// caller that parses `gh issue create` output finds a number.
func runFakeGH() int {
	token := os.Getenv("GH_TOKEN")
	if logPath := os.Getenv(fakeGHLogEnv); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fake gh: open log: %v\n", err)
			return 1
		}
		_, werr := fmt.Fprintf(f, "%s\n", token)
		cerr := f.Close()
		if werr != nil || cerr != nil {
			fmt.Fprintf(os.Stderr, "fake gh: write log: %v %v\n", werr, cerr)
			return 1
		}
	}
	fmt.Printf("GH_TOKEN=%s\nhttps://github.com/some-owner/some-repo/issues/7\n", token)
	return 0
}

// useFakeGH makes every gh subprocess of the test a run of this test binary,
// with an ambient GH_TOKEN that differs from any token the test supplies.
func useFakeGH(t *testing.T) {
	t.Helper()

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("cannot locate the test binary: %v", err)
	}
	orig := ghBinary
	ghBinary = self
	t.Cleanup(func() { ghBinary = orig })

	t.Setenv(fakeGHEnv, "1")
	t.Setenv("GH_TOKEN", "ambient-gh-token")
}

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

func TestRunCommand_SubprocessReceivesTestGHTokenAsGHToken(t *testing.T) {
	useFakeGH(t)
	t.Setenv("TEST_GH_TOKEN", "test-gh-token-1043")

	result := RunCommand(t, "list")

	AssertExitCode(t, result, 0)
	if want := "GH_TOKEN=test-gh-token-1043\n"; !strings.HasPrefix(result.Stdout, want) {
		t.Errorf("gh subprocess did not receive TEST_GH_TOKEN as GH_TOKEN: want stdout starting %q, got %q", want, result.Stdout)
	}
}

func TestRunCommandWithEnv_SubprocessReceivesTestGHTokenAsGHToken(t *testing.T) {
	useFakeGH(t)
	t.Setenv("TEST_GH_TOKEN", "test-gh-token-1043")

	result := RunCommandWithEnv(t, map[string]string{"SOME_OTHER_VAR": "x"}, "list")

	AssertExitCode(t, result, 0)
	if want := "GH_TOKEN=test-gh-token-1043\n"; !strings.HasPrefix(result.Stdout, want) {
		t.Errorf("gh subprocess did not receive TEST_GH_TOKEN as GH_TOKEN: want stdout starting %q, got %q", want, result.Stdout)
	}
}

func TestRunCommandWithEnv_KeepsCallerGHToken(t *testing.T) {
	useFakeGH(t)
	t.Setenv("TEST_GH_TOKEN", "test-gh-token-1043")

	result := RunCommandWithEnv(t, map[string]string{"GH_TOKEN": "caller-gh-token"}, "list")

	AssertExitCode(t, result, 0)
	if want := "GH_TOKEN=caller-gh-token\n"; !strings.HasPrefix(result.Stdout, want) {
		t.Errorf("the caller's GH_TOKEN was not kept: want stdout starting %q, got %q", want, result.Stdout)
	}
}

func TestRunCommand_WithoutTestGHTokenLeavesGHTokenAlone(t *testing.T) {
	useFakeGH(t)
	t.Setenv("TEST_GH_TOKEN", "")

	result := RunCommand(t, "list")

	AssertExitCode(t, result, 0)
	if want := "GH_TOKEN=ambient-gh-token\n"; !strings.HasPrefix(result.Stdout, want) {
		t.Errorf("with TEST_GH_TOKEN unset the subprocess should inherit GH_TOKEN: want stdout starting %q, got %q", want, result.Stdout)
	}
}

func TestIssueHelpers_EveryGHSubprocessReceivesTestGHToken(t *testing.T) {
	useFakeGH(t)
	t.Setenv("TEST_GH_TOKEN", "test-gh-token-1043")
	t.Setenv("TEST_PROJECT_OWNER", "some-owner")
	t.Setenv("TEST_PROJECT_NUMBER", "1")
	t.Setenv("TEST_REPO_OWNER", "some-owner")
	t.Setenv("TEST_REPO_NAME", "some-repo")
	logPath := filepath.Join(t.TempDir(), "gh-tokens.log")
	t.Setenv(fakeGHLogEnv, logPath)

	// One create, then the cleanup's close and delete.
	issueNum, cleanup := CreateTestIssue(t, "token test")
	cleanup()

	if issueNum != 7 {
		t.Fatalf("expected the fake gh's issue number 7, got %d", issueNum)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("no gh subprocess wrote the token log: %v", err)
	}
	want := strings.Repeat("test-gh-token-1043\n", 3)
	if string(logged) != want {
		t.Errorf("create, close and delete should each receive TEST_GH_TOKEN as GH_TOKEN: want log %q, got %q", want, string(logged))
	}
}

func TestGHCommand_SubprocessReceivesTestGHTokenAsGHToken(t *testing.T) {
	useFakeGH(t)
	t.Setenv("TEST_GH_TOKEN", "test-gh-token-1062")

	out, err := GHCommand("issue", "create").Output()

	if err != nil {
		t.Fatalf("fake gh failed: %v", err)
	}
	if want := "GH_TOKEN=test-gh-token-1062\n"; !strings.HasPrefix(string(out), want) {
		t.Errorf("a gh subprocess from GHCommand did not receive TEST_GH_TOKEN as GH_TOKEN: want stdout starting %q, got %q", want, string(out))
	}
}
