//go:build e2e

package e2e

// The live control-character test (#1123). cmd/control_sweep_test.go runs every
// command against fakes (#1118); this file stores control characters through the
// real API, so that what gh pmu prints is checked against values GitHub returns.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode"
)

// githubAPIURL is the REST API of the host the fixtures live on.
const githubAPIURL = "https://api.github.com"

// sentControls are the control characters controlCharTitle holds.
var sentControls = []struct {
	r    rune
	name string
}{
	{0x1b, "ESC (U+001B)"},
	{0x07, "BEL (U+0007), which ends the OSC sequence"},
	{0x9b, "C1 CSI (U+009B)"},
	{0x7f, "DEL (U+007F)"},
}

// controlCharTitle is the title the live test stores after the [E2E] prefix:
// the marker, then a lone ESC, an OSC sequence, a C1 control and DEL, each
// followed by a letter so that no two of them join into one sequence.
func controlCharTitle(marker string) string {
	return marker + "a\x1bb\x1b]0;e2e\x07c\u009bd\x7fe"
}

// keptControls returns the names of the sentControls stored still holds.
func keptControls(stored string) []string {
	var kept []string
	for _, c := range sentControls {
		if strings.ContainsRune(stored, c.r) {
			kept = append(kept, c.name)
		}
	}
	return kept
}

// readStoredTitle reads issue number's title in repo from the REST API at
// apiURL with net/http: go-gh and gh may rewrite control characters in what
// they return. The request is paced and retried by limiter like every other
// live call, and its errors never carry the token.
func readStoredTitle(client *http.Client, apiURL, token, repo string, number int) (string, error) {
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/repos/%s/issues/%d", apiURL, repo, number), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")

	var body []byte
	o := limiter.Do(false, true, func() (string, error) {
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if body, err = io.ReadAll(resp.Body); err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusOK {
			failure := fmt.Errorf("GET %s: HTTP %d: %q", req.URL.Path, resp.StatusCode, body)
			return fmt.Sprintf("HTTP %d: %s\nRetry-After: %s", resp.StatusCode, body, resp.Header.Get("Retry-After")), failure
		}
		return "", nil
	})
	if o.Err != nil {
		return "", o.Err
	}
	var issue struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(body, &issue); err != nil {
		return "", fmt.Errorf("parse issue #%d: %w", number, err)
	}
	if issue.Title == "" {
		return "", fmt.Errorf("issue #%d has no title: %q", number, body)
	}
	return issue.Title, nil
}

// authToken returns the token gh is logged in with. Its stdout is the token, so
// no failure message holds it.
func authToken(t *testing.T) string {
	t.Helper()

	stdout, stderr, err := runGH("auth", "token", "--hostname", "github.com")
	if err != nil {
		t.Fatalf("gh auth token: %v\n%s", err, stderr)
	}
	token := strings.TrimSpace(string(stdout))
	if token == "" {
		t.Fatal("gh auth token printed no token")
	}
	return token
}

// TestLiveControlCharacters stores a title holding control characters through
// the GitHub API and reads back which of them GitHub kept.
func TestLiveControlCharacters(t *testing.T) {
	cfg := setupTestConfig(t)

	// The marker is this run's own, so that list cannot satisfy the test with
	// an issue an earlier run left behind.
	marker := fmt.Sprintf("CTL%09d", time.Now().UnixNano()%1e9)
	number := createTestIssue(t, cfg, controlCharTitle(marker))
	defer runCleanupAfterTest(t, number)

	client := &http.Client{Timeout: 30 * time.Second}
	stored, err := readStoredTitle(client, githubAPIURL, authToken(t), userFixture.Repo, number)
	if err != nil {
		t.Fatalf("Failed to read the stored title of #%d: %v", number, err)
	}
	kept := keptControls(stored)
	t.Logf("Stored title of #%d: %q", number, stored)
	t.Logf("GitHub kept %d of the %d control characters: %s", len(kept), len(sentControls), strings.Join(kept, "; "))
}

func TestControlTitle_HoldsEveryControlWithinWhatListPrints(t *testing.T) {
	title := controlCharTitle("MARK123456789")

	if !strings.HasPrefix(title, "MARK123456789") {
		t.Errorf("want the title to start with the marker, got %q", title)
	}
	for _, want := range []string{"a\x1bb", "\x1b]0;e2e\x07", "\u009b", "\x7f"} {
		if !strings.Contains(title, want) {
			t.Errorf("title is missing %q: %q", want, title)
		}
	}
	// list prints the first 47 bytes of a longer title, and go-gh writes each
	// control character it rewrites as two bytes or fewer.
	printed := len("[E2E] " + title)
	for _, r := range title {
		if unicode.IsControl(r) {
			printed++
		}
	}
	if printed > 47 {
		t.Errorf("title may print as %d bytes, want at most 47: %q", printed, title)
	}
}

func TestKeptControls_NamesOnlyTheCharactersStillStored(t *testing.T) {
	got := strings.Join(keptControls("a\x1bb]0;e2ec\x7fd"), "; ")

	if want := "ESC (U+001B); DEL (U+007F)"; got != want {
		t.Errorf("want %q, got %q", want, got)
	}
}

func TestReadStoredTitle_ReturnsTheTitleUnrewritten(t *testing.T) {
	var path, auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_, _ = w.Write([]byte("{\"title\":\"a\\u001bb\\u0007c\u009bd\x7fe\"}"))
	}))
	defer server.Close()

	title, err := readStoredTitle(server.Client(), server.URL, "secret-token", "o/r", 7)

	if err != nil || title != "a\x1bb\x07c\u009bd\x7fe" {
		t.Errorf("want the stored characters, got %q (error %v)", title, err)
	}
	if path != "/repos/o/r/issues/7" || auth != "Bearer secret-token" {
		t.Errorf("want GET /repos/o/r/issues/7 with the token, got path %q authorization %q", path, auth)
	}
}

func TestReadStoredTitle_FailedResponseIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer server.Close()

	title, err := readStoredTitle(server.Client(), server.URL, "secret-token", "o/r", 7)

	if err == nil || !strings.Contains(err.Error(), "404") || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("want an error naming the status and not the token, got title %q error %v", title, err)
	}
}
