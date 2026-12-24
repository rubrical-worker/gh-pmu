//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/testutil/ratelimit"
)

// TestBranchLifecycle tests the complete branch workflow:
// start -> current -> add issue -> list -> close
func TestBranchLifecycle(t *testing.T) {
	cfg := setupTestConfig(t)

	// Generate unique branch name with timestamp (format: release/e2e-test-{timestamp})
	branchName := fmt.Sprintf("release/e2e-test-%d", time.Now().UnixNano())

	// Track resources for cleanup
	var testIssueNum int
	var trackerIssueNum int

	// Cleanup at end of test
	defer func() {
		if testIssueNum > 0 {
			runCleanupAfterTest(t, testIssueNum)
		}
		if trackerIssueNum > 0 {
			runCleanupAfterTest(t, trackerIssueNum)
		}
		// Ensure branch is closed even if test fails
		runPMU(t, cfg.Dir, "branch", "close", "--yes")
	}()

	// Step 1: Start a new branch with unique timestamped name
	t.Run("start branch", func(t *testing.T) {
		result := runPMU(t, cfg.Dir, "branch", "start", "--name", branchName)
		assertExitCode(t, result, 0)
		assertResultContains(t, result, branchName)
		// Extract tracker issue number for label verification and cleanup
		trackerIssueNum = extractIssueNumber(t, result.Stdout)
	})

	// Step 1b: Verify tracker issue has 'branch' label
	t.Run("verify branch label", func(t *testing.T) {
		if trackerIssueNum == 0 {
			t.Skip("No tracker issue number available")
		}
		assertHasLabel(t, trackerIssueNum, "branch")
	})

	// Step 2: Verify branch current shows the branch
	t.Run("verify current branch", func(t *testing.T) {
		result := runPMU(t, cfg.Dir, "branch", "current")
		assertExitCode(t, result, 0)
		assertResultContains(t, result, branchName)
	})

	// Step 3: Create test issue and add to branch
	t.Run("add issue to branch", func(t *testing.T) {
		// Create test issue
		testIssueNum = createTestIssue(t, cfg, "Branch Test Issue")

		// Add to branch via move --branch current
		result := runPMU(t, cfg.Dir, "move", fmt.Sprintf("%d", testIssueNum), "--branch", "current")
		assertExitCode(t, result, 0)
	})

	// Step 3b: Verify the issue is actually a member of the branch via read-back.
	// A zero-exit move above proves the command ran, not that membership was set;
	// list --branch current confirms the issue is genuinely on the branch.
	t.Run("verify issue branch membership", func(t *testing.T) {
		if testIssueNum == 0 {
			t.Fatal("No test issue number available for membership check")
		}
		result := waitForProjectSync(t, cfg, 5,
			[]string{"list", "--branch", "current"},
			fmt.Sprintf("#%d", testIssueNum),
		)
		assertExitCode(t, result, 0)
		assertResultContains(t, result, fmt.Sprintf("#%d", testIssueNum))
	})

	// Step 4: Verify branch list shows the branch
	t.Run("verify branch list", func(t *testing.T) {
		result := runPMU(t, cfg.Dir, "branch", "list")
		assertExitCode(t, result, 0)
		assertResultContains(t, result, branchName)
	})

	// Step 5: Close the branch
	t.Run("close branch", func(t *testing.T) {
		result := runPMU(t, cfg.Dir, "branch", "close", "--yes")
		assertExitCode(t, result, 0)
	})

	// Step 6: Verify no current branch
	t.Run("verify no current branch", func(t *testing.T) {
		result := runPMU(t, cfg.Dir, "branch", "current")
		// After close, `branch current` reports no active branch and exits 0
		// ("No active release"). Assert unconditionally — the old `if ExitCode == 0`
		// guard let an errored command pass this subtest with zero assertions.
		assertExitCode(t, result, 0)
		// The just-closed branch must no longer be reported as current...
		assertResultNotContains(t, result, branchName)
		// ...and current must positively report that no branch is active.
		assertResultContains(t, result, "No active release")
	})
}

// boardBranchFieldName returns the board field that holds an issue's branch,
// from the stdout of gh project field-list --format json: Branch, or the legacy
// Release on a board without one, the choice gh pmu move --branch makes.
func boardBranchFieldName(stdout []byte) (string, error) {
	var resp struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return "", fmt.Errorf("parse gh project field-list output: %w\n%s", err, stdout)
	}
	found := map[string]bool{}
	for _, f := range resp.Fields {
		found[f.Name] = true
	}
	for _, name := range []string{"Branch", "Release"} {
		if found[name] {
			return name, nil
		}
	}
	return "", fmt.Errorf("board has no Branch or Release field: %s", stdout)
}

// withBranchField returns the .gh-pmu.json content with fields.branch mapped
// to the board field.
func withBranchField(content, field string) (string, error) {
	var cfg map[string]interface{}
	if err := json.Unmarshal([]byte(content), &cfg); err != nil {
		return "", fmt.Errorf("parse config: %w\n%s", err, content)
	}
	fields, ok := cfg["fields"].(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("config has no fields section: %s", content)
	}
	fields["branch"] = map[string]string{"field": field}
	out, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	return string(out), nil
}

// boardBranchQuery reads an issue's branch field, and its Status, on each
// board the issue is on.
const boardBranchQuery = `query($owner:String!,$name:String!,$number:Int!,$field:String!){repository(owner:$owner,name:$name){issue(number:$number){projectItems(first:10){nodes{project{number} branch:fieldValueByName(name:$field){... on ProjectV2ItemFieldTextValue{text}} status:fieldValueByName(name:"Status"){... on ProjectV2ItemFieldSingleSelectValue{name}}}}}}}`

// parseBoardBranch reads an issue's branch field on project number from a
// boardBranchQuery response. An unset field reads as "". An issue the suite
// creates always has a Status, so a response without the issue's item on that
// project, or without its Status, is an error: the board was not read.
func parseBoardBranch(stdout []byte, number int) (string, error) {
	var resp struct {
		Data struct {
			Repository struct {
				Issue *struct {
					ProjectItems struct {
						Nodes []struct {
							Project struct {
								Number int `json:"number"`
							} `json:"project"`
							Branch *struct {
								Text string `json:"text"`
							} `json:"branch"`
							Status *struct {
								Name string `json:"name"`
							} `json:"status"`
						} `json:"nodes"`
					} `json:"projectItems"`
				} `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return "", fmt.Errorf("parse branch field read: %w\n%s", err, stdout)
	}
	if issue := resp.Data.Repository.Issue; issue != nil {
		for _, item := range issue.ProjectItems.Nodes {
			if item.Project.Number != number || item.Status == nil {
				continue
			}
			if item.Branch == nil {
				return "", nil
			}
			return item.Branch.Text, nil
		}
	}
	return "", fmt.Errorf("response has no Status for the issue on project #%d: %s", number, stdout)
}

// setupBranchFieldConfig is setupTestConfig with fields.branch configured,
// which branch add and branch remove require. It also returns the name of the
// board field they write.
func setupBranchFieldConfig(t *testing.T) (*TestConfig, string) {
	t.Helper()

	f := requireFixture(t, userFixture)
	stdout, stderr, err := runGH("project", "field-list", strconv.Itoa(f.TemplateProject),
		"--owner", f.Owner,
		"--format", "json",
		"--limit", "100",
	)
	if err != nil {
		t.Fatalf("Failed to list the fields of project #%d: %v\nOutput: %s%s", f.TemplateProject, err, stdout, stderr)
	}
	field, err := boardBranchFieldName(stdout)
	if err != nil {
		t.Fatal(err)
	}
	content, err := withBranchField(fixtureConfig(f), field)
	if err != nil {
		t.Fatal(err)
	}
	return writeTestConfig(t, content), field
}

// retryBoardRead calls read until it returns want, at most five times, two
// seconds apart, and returns the last read's value and error. A failed read is
// retried, as waitForProjectSync retries a failed command: the board can lag
// behind a new issue. A rate limit that outlasted runGH's own retries, or an
// open circuit, ends it at once, so no further traffic is sent (#876).
func retryBoardRead(want string, read func() (string, error), sleep func(time.Duration)) (string, error) {
	var got string
	var err error
	for attempt := 1; attempt <= 5; attempt++ {
		got, err = read()
		var rlErr *ratelimit.RateLimitError
		if errors.As(err, &rlErr) || errors.Is(err, ratelimit.ErrCircuitOpen) {
			break
		}
		if (err == nil && got == want) || attempt == 5 {
			break
		}
		sleep(2 * time.Second)
	}
	return got, err
}

// waitForBoardBranch reads an issue's branch field on the user fixture's
// template project through retryBoardRead, until it holds want. It returns the
// last value read, for the caller to assert on, and fails the test when the
// last read failed. It reads with gh, not gh pmu, so the value checked does not
// come from the code under test.
func waitForBoardBranch(t *testing.T, issueNum int, field, want string) string {
	t.Helper()

	owner, name, _ := strings.Cut(userFixture.Repo, "/")
	got, err := retryBoardRead(want, func() (string, error) {
		stdout, stderr, err := runGH("api", "graphql",
			"-f", "query="+boardBranchQuery,
			"-f", "owner="+owner,
			"-f", "name="+name,
			"-F", "number="+strconv.Itoa(issueNum),
			"-f", "field="+field,
		)
		if err != nil {
			return "", fmt.Errorf("gh api graphql: %w\nOutput: %s%s", err, stdout, stderr)
		}
		return parseBoardBranch(stdout, userFixture.TemplateProject)
	}, time.Sleep)
	if err != nil {
		t.Fatalf("Failed to read the %s field of #%d: %v", field, issueNum, err)
	}
	return got
}

// TestBranchMembership adds an issue to the active branch with branch add and
// takes it off with branch remove, reading the Branch field back after each.
func TestBranchMembership(t *testing.T) {
	cfg, branchField := setupBranchFieldConfig(t)

	info, branchCleanup := setupTestBranch(t, cfg)
	defer branchCleanup()

	// Deferred after branchCleanup, so it runs first: the issue is gone before
	// the branch is closed.
	issueNum := createTestIssue(t, cfg, "Branch Membership Test Issue")
	defer runCleanupAfterTest(t, issueNum)

	added := t.Run("add", func(t *testing.T) {
		if before := waitForBoardBranch(t, issueNum, branchField, ""); before != "" {
			t.Fatalf("Expected a new issue to have no %s value, got %q", branchField, before)
		}

		result := runPMU(t, cfg.Dir, "branch", "add", strconv.Itoa(issueNum))
		assertExitCode(t, result, 0)
		assertResultContains(t, result, fmt.Sprintf("Added #%d", issueNum))

		if got := waitForBoardBranch(t, issueNum, branchField, info.Name); got != info.Name {
			t.Errorf("Expected %s of #%d to be %q, got %q", branchField, issueNum, info.Name, got)
		}
	})
	// remove needs the field set: on an unset field it only warns.
	if !added {
		t.FailNow()
	}

	t.Run("remove", func(t *testing.T) {
		result := runPMU(t, cfg.Dir, "branch", "remove", strconv.Itoa(issueNum))
		assertExitCode(t, result, 0)
		assertResultContains(t, result, fmt.Sprintf("Removed #%d", issueNum))

		if got := waitForBoardBranch(t, issueNum, branchField, ""); got != "" {
			t.Errorf("Expected %s of #%d to be cleared, got %q", branchField, issueNum, got)
		}
	})
}

// parseIssueState reads an issue's state from the stdout of gh issue view
// --json state --jq .state. Anything but OPEN or CLOSED is an error.
func parseIssueState(stdout []byte) (string, error) {
	switch state := strings.TrimSpace(string(stdout)); state {
	case "OPEN", "CLOSED":
		return state, nil
	}
	return "", fmt.Errorf("gh printed an issue state that is neither OPEN nor CLOSED: %q", stdout)
}

// issueState returns an issue's state, OPEN or CLOSED, read with gh.
func issueState(t *testing.T, issueNum int) string {
	t.Helper()

	stdout, stderr, err := runGH("issue", "view",
		"--repo", userFixture.Repo,
		strconv.Itoa(issueNum),
		"--json", "state",
		"--jq", ".state",
	)
	if err != nil {
		t.Fatalf("Failed to read the state of #%d: %v\nOutput: %s%s", issueNum, err, stdout, stderr)
	}
	state, err := parseIssueState(stdout)
	if err != nil {
		t.Fatalf("Failed to read the state of #%d: %v", issueNum, err)
	}
	return state
}

// TestBranchReopen closes a branch and brings it back with branch reopen.
func TestBranchReopen(t *testing.T) {
	cfg := setupTestConfig(t)

	info, branchCleanup := setupTestBranch(t, cfg)
	defer branchCleanup()

	// reopen acts on a closed tracker, so see it closed first.
	closed := runPMU(t, cfg.Dir, "branch", "close", "--yes")
	assertExitCode(t, closed, 0)
	if state := issueState(t, info.TrackerIssue); state != "CLOSED" {
		t.Fatalf("Expected tracker #%d to be CLOSED after branch close, got %q\n%s",
			info.TrackerIssue, state, describeResult(closed))
	}

	result := runPMU(t, cfg.Dir, "branch", "reopen", info.Name)
	assertExitCode(t, result, 0)
	assertResultContains(t, result, fmt.Sprintf("Reopened branch %s (tracker #%d)", info.Name, info.TrackerIssue))

	if state := issueState(t, info.TrackerIssue); state != "OPEN" {
		t.Errorf("Expected tracker #%d to be OPEN after branch reopen, got %q", info.TrackerIssue, state)
	}

	current := waitForProjectSync(t, cfg, 5, []string{"branch", "current"}, info.Name)
	assertExitCode(t, current, 0)
	assertResultContains(t, current, info.Name)
	assertResultContains(t, current, fmt.Sprintf("Tracker: #%d", info.TrackerIssue))
}

func TestParseIssueState(t *testing.T) {
	// Recorded stdout of gh issue view <n> --json state --jq .state on
	// 2026-12-24 with gh 2.45.0 on Linux, against this repository: #1124,
	// which was open, and #1119, which was closed.
	for name, c := range map[string]struct{ stdout, want string }{
		"recorded open issue":   {"OPEN\n", "OPEN"},
		"recorded closed issue": {"CLOSED\n", "CLOSED"},
	} {
		if got, err := parseIssueState([]byte(c.stdout)); err != nil || got != c.want {
			t.Errorf("%s: want %q, got %q (error %v)", name, c.want, got, err)
		}
	}
	// Every input below is hand-written, not recorded gh output.
	for name, stdout := range map[string]string{
		"lowercase":       "open\n",
		"another state":   "MERGED\n",
		"empty":           "",
		"unfiltered JSON": `{"state":"OPEN"}`,
		"two lines":       "OPEN\nCLOSED\n",
	} {
		if got, err := parseIssueState([]byte(stdout)); err == nil {
			t.Errorf("%s: want an error, got %q", name, got)
		}
	}
}

func TestBoardBranchFieldName(t *testing.T) {
	// Recorded stdout of gh project field-list <user fixture template> --owner
	// <user fixture owner> --format json --limit 100 on 2026-12-24, trimmed to
	// four of its fields. The board has both Release and Branch.
	recorded := `{"fields":[{"id":"PVTF_lAHOAATLPs4BM2I6zg8AyQs","name":"Title","type":"ProjectV2Field"},{"id":"PVTSSF_lAHOAATLPs4BM2I6zg8AyQ0","name":"Status","options":[{"id":"f75ad846","name":"Backlog"},{"id":"61e4505c","name":"Ready"},{"id":"47fc9ee4","name":"In progress"},{"id":"df73e18b","name":"In review"},{"id":"98236657","name":"Done"}],"type":"ProjectV2SingleSelectField"},{"id":"PVTF_lAHOAATLPs4BM2I6zg8DYxI","name":"Release","type":"ProjectV2Field"},{"id":"PVTF_lAHOAATLPs4BM2I6zg8PvdI","name":"Branch","type":"ProjectV2Field"}],"totalCount":20}`
	for name, c := range map[string]struct{ stdout, want string }{
		"Branch":                  {`{"fields":[{"name":"Status"},{"name":"Branch"}],"totalCount":2}`, "Branch"},
		"legacy Release":          {`{"fields":[{"name":"Release"}],"totalCount":1}`, "Release"},
		"Branch before Release":   {`{"fields":[{"name":"Release"},{"name":"Branch"}],"totalCount":2}`, "Branch"},
		"recorded from the board": {recorded, "Branch"},
	} {
		if got, err := boardBranchFieldName([]byte(c.stdout)); err != nil || got != c.want {
			t.Errorf("%s: want %q, got %q (error %v)", name, c.want, got, err)
		}
	}
	for name, stdout := range map[string]string{
		"neither field": `{"fields":[{"name":"Status"}],"totalCount":1}`,
		"not JSON":      `HTTP 502`,
	} {
		if got, err := boardBranchFieldName([]byte(stdout)); err == nil {
			t.Errorf("%s: want an error, got %q", name, got)
		}
	}
}

func TestWithBranchField_AddsTheAliasAndKeepsTheRest(t *testing.T) {
	content, err := withBranchField(fixtureConfig(userFixture), "Branch")
	if err != nil {
		t.Fatalf("want a config, got error: %v", err)
	}
	var cfg struct {
		Repositories []string `json:"repositories"`
		Fields       map[string]struct {
			Field string `json:"field"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(content), &cfg); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, content)
	}
	if cfg.Fields["branch"].Field != "Branch" {
		t.Errorf("want fields.branch.field %q, got %q", "Branch", cfg.Fields["branch"].Field)
	}
	if cfg.Fields["status"].Field != "Status" || len(cfg.Repositories) != 1 {
		t.Errorf("want the rest of the config kept, got %s", content)
	}
}

func TestParseBoardBranch(t *testing.T) {
	// Recorded stdout of boardBranchQuery through gh api graphql on 2026-12-24,
	// for one issue on this repository's own board (project 11): field Branch,
	// which was set, then field Release, which was not.
	for name, c := range map[string]struct{ stdout, want string }{
		"recorded set field":   {`{"data":{"repository":{"issue":{"projectItems":{"nodes":[{"project":{"number":11},"branch":{"text":"pmu/1.9.0"},"status":{"name":"In progress"}}]}}}}}`, "pmu/1.9.0"},
		"recorded unset field": {`{"data":{"repository":{"issue":{"projectItems":{"nodes":[{"project":{"number":11},"branch":null,"status":{"name":"In progress"}}]}}}}}`, ""},
	} {
		if got, err := parseBoardBranch([]byte(c.stdout), 11); err != nil || got != c.want {
			t.Errorf("%s: want %q, got %q (error %v)", name, c.want, got, err)
		}
	}

	// Every input below is hand-written in that shape: another board's item
	// first, then the item on project 7.
	response := func(item string) []byte {
		return []byte(`{"data":{"repository":{"issue":{"projectItems":{"nodes":[` +
			`{"project":{"number":3},"branch":{"text":"other/board"},"status":{"name":"Done"}},` +
			item + `]}}}}}`)
	}
	for name, c := range map[string]struct{ item, want string }{
		"set":     {`{"project":{"number":7},"branch":{"text":"release/x"},"status":{"name":"Backlog"}}`, "release/x"},
		"cleared": {`{"project":{"number":7},"branch":null,"status":{"name":"Backlog"}}`, ""},
		"empty":   {`{"project":{"number":7},"branch":{"text":""},"status":{"name":"Backlog"}}`, ""},
	} {
		if got, err := parseBoardBranch(response(c.item), 7); err != nil || got != c.want {
			t.Errorf("%s: want %q, got %q (error %v)", name, c.want, got, err)
		}
	}
	// A read that did not see the issue's item and its values must not pass
	// for a cleared Branch field: an issue the suite creates has a Status.
	for name, stdout := range map[string][]byte{
		"not on the board": response(`{"project":{"number":8},"status":{"name":"Backlog"}}`),
		"no status":        response(`{"project":{"number":7},"branch":null,"status":null}`),
		"no issue":         []byte(`{"data":{"repository":{"issue":null}}}`),
		"not JSON":         []byte(`HTTP 502`),
	} {
		if got, err := parseBoardBranch(stdout, 7); err == nil {
			t.Errorf("%s: want an error, got %q", name, got)
		}
	}
}

func TestRetryBoardRead(t *testing.T) {
	lag := errors.New("response has no Status for the issue")
	type read struct {
		value string
		err   error
	}
	for name, c := range map[string]struct {
		reads     []read // the last one repeats
		wantValue string
		wantErr   error
		wantReads int
	}{
		"holds want on the first read": {[]read{{value: "release/x"}}, "release/x", nil, 1},
		"failed reads are retried":     {[]read{{err: lag}, {err: lag}, {value: "release/x"}}, "release/x", nil, 3},
		"another value is retried":     {[]read{{value: ""}, {value: "release/x"}}, "release/x", nil, 2},
		"never holds want":             {[]read{{value: "old"}}, "old", nil, 5},
		"never readable":               {[]read{{err: lag}}, "", lag, 5},
		"rate limit is not retried":    {[]read{{err: fmt.Errorf("gh: %w", &ratelimit.RateLimitError{})}}, "", nil, 1},
		"open circuit is not retried":  {[]read{{err: fmt.Errorf("gh: %w", ratelimit.ErrCircuitOpen)}}, "", ratelimit.ErrCircuitOpen, 1},
	} {
		reads := 0
		var sleeps []time.Duration
		got, err := retryBoardRead("release/x", func() (string, error) {
			r := c.reads[min(reads, len(c.reads)-1)]
			reads++
			return r.value, r.err
		}, func(d time.Duration) { sleeps = append(sleeps, d) })

		if got != c.wantValue || reads != c.wantReads {
			t.Errorf("%s: want %q after %d reads, got %q after %d", name, c.wantValue, c.wantReads, got, reads)
		}
		var rlErr *ratelimit.RateLimitError
		switch {
		case name == "rate limit is not retried":
			if !errors.As(err, &rlErr) {
				t.Errorf("%s: want the rate limit error, got %v", name, err)
			}
		case !errors.Is(err, c.wantErr):
			t.Errorf("%s: want error %v, got %v", name, c.wantErr, err)
		}
		if len(sleeps) != c.wantReads-1 {
			t.Errorf("%s: want a wait between reads only, got %v", name, sleeps)
		}
		for _, d := range sleeps {
			if d != 2*time.Second {
				t.Errorf("%s: want 2s waits, got %v", name, sleeps)
				break
			}
		}
	}
}
