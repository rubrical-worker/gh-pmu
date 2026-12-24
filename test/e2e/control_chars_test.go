//go:build e2e

package e2e

// The live control-character test (#1123). cmd/control_sweep_test.go runs every
// command against fakes (#1118); this file stores control characters through the
// real API, so that what gh pmu prints is checked against values GitHub returns.
//
// @covers #1123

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
	"unicode/utf8"

	"github.com/cli/go-gh/v2/pkg/asciisanitizer"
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
// no failure message holds it. --hostname is listed by gh auth token --help in
// gh version 2.45.0; it keeps a GH_HOST setting from choosing another host's
// token to send to githubAPIURL.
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

// unprintable returns the characters of s a terminal may act on: each control
// character but newline and tab, and U+FFFD for each byte that is not UTF-8,
// which a terminal may read as a C1 control.
func unprintable(s string) string {
	var found strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || (r != '\n' && r != '\t' && unicode.IsControl(r)) {
			found.WriteRune(r)
		}
		i += size
	}
	return found.String()
}

// assertPlainText fails unless the run succeeded, printed marker on stdout and
// put no unprintable character on stdout or stderr. With keptDEL, a DEL in
// either is also reported by name. Its messages quote the output, so that a
// failure does not itself send those characters to the terminal.
func assertPlainText(t testing.TB, result *CommandResult, marker string, keptDEL bool) {
	t.Helper()

	command := "gh pmu " + strings.Join(result.Args, " ")
	if result.ExitCode != 0 {
		t.Errorf("%s: exit code %d\nStderr: %q", command, result.ExitCode, result.Stderr)
		return
	}
	if !strings.Contains(result.Stdout, marker) {
		t.Errorf("%s: stdout is missing the marker %q: %q", command, marker, result.Stdout)
	}
	for _, stream := range []struct{ name, text string }{{"stdout", result.Stdout}, {"stderr", result.Stderr}} {
		if keptDEL && strings.ContainsRune(stream.text, 0x7f) {
			t.Errorf("%s: DEL (U+007F), which GitHub kept, reached %s: %q", command, stream.name, stream.text)
		}
		if found := unprintable(stream.text); found != "" {
			t.Errorf("%s: control characters %q reached %s: %q", command, found, stream.name, stream.text)
		}
	}
}

// caretText is the form go-gh's response sanitizer gives s: each C0 control
// character but tab, newline, vertical tab and carriage return, and each C1
// one, becomes ^ and the character 0x40 above its place in its block. DEL is in
// neither block and stays as it is.
func caretText(s string) string {
	var out strings.Builder
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\v' || r == '\r':
			out.WriteRune(r)
		case r < 0x20:
			out.WriteString("^" + string(r+'@'))
		case r >= 0x80 && r <= 0x9f:
			out.WriteString("^" + string(r-0x80+'@'))
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// assertViewJSONTitle fails unless the view --json run succeeded and printed
// the stored title as go-gh returns it.
func assertViewJSONTitle(t testing.TB, result *CommandResult, stored string) {
	t.Helper()

	command := "gh pmu " + strings.Join(result.Args, " ")
	if result.ExitCode != 0 {
		t.Errorf("%s: exit code %d\nStderr: %q", command, result.ExitCode, result.Stderr)
		return
	}
	var output struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &output); err != nil {
		t.Errorf("%s: parse output: %v\nStdout: %q", command, err, result.Stdout)
		return
	}
	if want := caretText(stored); output.Title != want {
		t.Errorf("%s: title is %q, want %q for the stored title %q", command, output.Title, want, stored)
	}
}

// skipIfNoneKept skips the output checks when GitHub kept none of the control
// characters. The title is their only carrier, so there is then nothing for
// view and list to strip or rewrite.
func skipIfNoneKept(t testing.TB, kept []string) {
	t.Helper()
	if len(kept) == 0 {
		t.Skipf("GitHub kept none of the %d control characters in the title: nothing to check in the view and list output", len(sentControls))
	}
}

// TestLiveControlCharacters stores a title holding control characters through
// the GitHub API, reads back which of them GitHub kept, and checks what view,
// list and view --json print for it.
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
	skipIfNoneKept(t, kept)

	keptDEL := strings.ContainsRune(stored, 0x7f)
	view := runPMU(t, cfg.Dir, "view", itoa(number))
	assertPlainText(t, view, marker, keptDEL)

	list := waitForProjectSync(t, cfg, 5, []string{"list", "--status", "backlog"}, marker)
	assertPlainText(t, list, marker, keptDEL)

	viewJSON := runPMU(t, cfg.Dir, "view", itoa(number), "--json", "title")
	assertViewJSONTitle(t, viewJSON, stored)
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

// textResult is a successful run that printed stdout and stderr.
func textResult(stdout, stderr string) *CommandResult {
	return &CommandResult{Args: []string{"view", "7"}, Stdout: stdout, Stderr: stderr}
}

func TestAssertPlainText_PassesOnMarkerWithNewlinesTabsAndCaretText(t *testing.T) {
	rec := &recordingTB{TB: t}

	assertPlainText(rec, textResult("#7\tMARKa^[b^[]0;e2e^Gc^[de\n", "warning: GOCOVERDIR not set\n"), "MARK", true)

	if len(rec.errors) != 0 {
		t.Errorf("want no failure, got %v", rec.errors)
	}
}

func TestAssertPlainText_FailsOnAControlCharacterInEitherStream(t *testing.T) {
	for name, control := range map[string]string{
		"ESC": "\x1b", "BEL": "\x07", "carriage return": "\r", "C1": "\u009b", "DEL": "\x7f", "raw C1 byte": "\x9b",
	} {
		for stream, result := range map[string]*CommandResult{
			"stdout": textResult("MARK"+control+"\n", ""),
			"stderr": textResult("MARK\n", "warning"+control+"\n"),
		} {
			rec := &recordingTB{TB: t}

			assertPlainText(rec, result, "MARK", false)

			if len(rec.errors) != 1 || !strings.Contains(rec.errors[0], stream) {
				t.Errorf("%s on %s: want one failure naming the stream, got %q", name, stream, rec.errors)
				continue
			}
			// The failure is printed to a terminal too.
			if strings.Contains(rec.errors[0], control) {
				t.Errorf("%s on %s: the failure message holds the character unescaped: %q", name, stream, rec.errors[0])
			}
		}
	}
}

func TestAssertPlainText_NamesAKeptDELThatReachesTheOutput(t *testing.T) {
	rec := &recordingTB{TB: t}

	assertPlainText(rec, textResult("MARK\x7f\n", ""), "MARK", true)

	if !strings.Contains(strings.Join(rec.errors, "\n"), "DEL (U+007F), which GitHub kept") {
		t.Errorf("want a failure naming DEL, got %q", rec.errors)
	}
}

func TestAssertPlainText_FailsWithoutTheMarkerOrOnAFailedRun(t *testing.T) {
	failed := textResult("MARK\n", "")
	failed.ExitCode = 1
	for name, result := range map[string]*CommandResult{
		"no marker":  textResult("No issues found\n", ""),
		"failed run": failed,
	} {
		rec := &recordingTB{TB: t}

		assertPlainText(rec, result, "MARK", false)

		if len(rec.errors) != 1 {
			t.Errorf("%s: want one failure, got %q", name, rec.errors)
		}
	}
}

func TestCaretText_RewritesC0AndC1AndLeavesDELAndWhitespace(t *testing.T) {
	got := caretText("a\x1bb\x07c\u009bd\x7fe\tf\ng\rh")

	if want := "a^[b^Gc^[d\x7fe\tf\ng\rh"; got != want {
		t.Errorf("want %q, got %q", want, got)
	}
}

// The expected --json title rests on go-gh, so it is compared with the
// sanitizer go-gh puts on every response body, run here over the stored title
// as JSON: C0 characters escaped, C1 and DEL as they are.
func TestCaretText_MatchesGoGhResponseSanitizer(t *testing.T) {
	stored := controlCharTitle("MARK")
	body, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	sanitized := make([]byte, 2*len(body))
	n, _, err := (&asciisanitizer.Sanitizer{JSON: true}).Transform(sanitized, body, true)
	if err != nil {
		t.Fatalf("sanitize %q: %v", body, err)
	}
	var printed string
	if err := json.Unmarshal(sanitized[:n], &printed); err != nil {
		t.Fatalf("parse %q: %v", sanitized[:n], err)
	}

	if got := caretText(stored); got != printed {
		t.Errorf("go-gh returns %q, caretText gives %q", printed, got)
	}
}

func TestAssertViewJSONTitle_PassesOnCaretTextWithDELUnchanged(t *testing.T) {
	rec := &recordingTB{TB: t}

	assertViewJSONTitle(rec, textResult("{\n  \"title\": \"a^[b\x7f\"\n}\n", ""), "a\x1bb\x7f")

	if len(rec.errors) != 0 {
		t.Errorf("want no failure, got %q", rec.errors)
	}
}

func TestAssertViewJSONTitle_FailsOnAnyOtherTitleOrUnreadableOutput(t *testing.T) {
	failed := textResult(`{"title":"a^[b\u007f"}`, "")
	failed.ExitCode = 1
	for name, result := range map[string]*CommandResult{
		"control not rewritten": textResult(`{"title":"a\u001bb\u007f"}`, ""),
		"control stripped":      textResult(`{"title":"ab\u007f"}`, ""),
		"DEL stripped":          textResult(`{"title":"a^[b"}`, ""),
		"not JSON":              textResult("HTTP 502", ""),
		"failed run":            failed,
	} {
		rec := &recordingTB{TB: t}

		assertViewJSONTitle(rec, result, "a\x1bb\x7f")

		if len(rec.errors) != 1 {
			t.Errorf("%s: want one failure, got %q", name, rec.errors)
		}
	}
}

func TestSkipIfNoneKept_SkipsOnlyWhenGitHubKeptNoControl(t *testing.T) {
	for name, c := range map[string]struct {
		kept []string
		skip bool
	}{
		"none kept": {nil, true},
		"one kept":  {[]string{"DEL (U+007F)"}, false},
	} {
		var sub *testing.T
		ranOn := false

		t.Run(name, func(t *testing.T) {
			sub = t
			skipIfNoneKept(t, c.kept)
			ranOn = true
		})

		if sub.Skipped() != c.skip || ranOn == c.skip {
			t.Errorf("%s: want skipped %v, got skipped %v", name, c.skip, sub.Skipped())
		}
	}
}
