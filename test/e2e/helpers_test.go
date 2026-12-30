//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/testutil/githubschema"
	"github.com/rubrical-works/gh-pmu/internal/testutil/ratelimit"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
)

// CommandResult holds the result of running a command
type CommandResult struct {
	// Args are the gh pmu arguments that produced this result, so a failed
	// assertion can name the command.
	Args     []string
	Stdout   string
	Stderr   string
	ExitCode int
}

// runPMU executes the local binary with the given arguments.
// The command runs in the specified working directory (typically a temp dir with config).
// Returns the result for the caller to assert on; a command failure is logged, not fatal.
//
// Every call is paced through limiter (#920). The binary already retries rate
// limits itself (#710/#849), so a rate limit seen here is not retried again:
// the test fails naming rate limiting, and a secondary limit trips the
// breaker so the rest of the suite sends no further traffic.
func runPMU(t *testing.T, workDir string, args ...string) *CommandResult {
	t.Helper()

	var stdout, stderr bytes.Buffer
	o := limiter.Do(ratelimit.IsMutating(args), false, func() (string, error) {
		cmd := exec.Command(binaryPath, args...)
		cmd.Dir = workDir
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		// Classify stderr only: stdout can echo issue text that merely
		// mentions a rate limit.
		return stderr.String(), runErr
	})
	if errors.Is(o.Err, ratelimit.ErrCircuitOpen) {
		t.Fatalf("gh pmu %s not run: %v", strings.Join(args, " "), o.Err)
	}
	var rlErr *ratelimit.RateLimitError
	if errors.As(o.Err, &rlErr) {
		t.Fatalf("gh pmu %s: %v", strings.Join(args, " "), rlErr)
	}
	err := o.Err

	result := &CommandResult{
		Args:     append([]string(nil), args...),
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		ExitCode: 0,
	}

	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			result.ExitCode = exitErr.ExitCode()
		} else {
			result.ExitCode = 1
		}
		// Log stderr on command failure for debugging
		if result.Stderr != "" {
			t.Logf("Command stderr: %s", result.Stderr)
		}
	}

	return result
}

// ghCallTimeout bounds each attempt of a runGH call (#1125). It applies to
// every caller, cleanup included, so it is set well above what the slowest of
// them, gh project copy, is expected to take. It is a variable so that its
// test need not wait that long.
var ghCallTimeout = 2 * time.Minute

// runGH runs a gh CLI command through limiter, the same pacing point runPMU
// uses (#920). Unlike gh pmu, gh has no rate-limit retry of its own, so a
// rate-limited attempt is retried here with bounded backoff. Returns stdout,
// stderr, and an error that is a *ratelimit.RateLimitError when retries ran
// out, wraps ratelimit.ErrCircuitOpen when the breaker blocked the call, and
// is the command's own error otherwise. Each attempt is given ghCallTimeout to
// answer. A write killed at that limit may still have taken effect on GitHub.
func runGH(args ...string) (stdout, stderr []byte, err error) {
	return runGHBounded(ghCallTimeout, args...)
}

// runGHBounded runs gh as runGH does, with each attempt given at most limit to
// answer, when limit is positive: a gh still running then is killed, and the
// error says it gave no answer. The limit is per attempt, so pacing and backoff
// waits do not count against it.
func runGHBounded(limit time.Duration, args ...string) (stdout, stderr []byte, err error) {
	o := limiter.Do(ratelimit.IsMutating(args), true, func() (string, error) {
		ctx, cancel := context.Background(), context.CancelFunc(func() {})
		if limit > 0 {
			ctx, cancel = context.WithTimeout(ctx, limit)
		}
		defer cancel()

		var out, errOut bytes.Buffer
		cmd := exec.CommandContext(ctx, "gh", args...)
		cmd.Stdout = &out
		cmd.Stderr = &errOut
		if limit > 0 {
			// Whatever gh started keeps the output pipes open after gh is
			// killed; do not wait for it.
			cmd.WaitDelay = time.Second
		}
		runErr := cmd.Run()
		stdout, stderr = out.Bytes(), errOut.Bytes()
		if runErr != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			runErr = fmt.Errorf("no answer from gh within %s: %w", limit, runErr)
		}
		return errOut.String(), runErr
	})
	return stdout, stderr, o.Err
}

// preflightReadTimeout bounds each attempt of the two precondition reads
// (#1122). It is a variable so that its test need not wait that long.
var preflightReadTimeout = 30 * time.Second

// runPreflightGH runs one precondition read, giving up on a gh that does not
// answer, so a hung read fails the check rather than running into go test's
// -timeout.
func runPreflightGH(args ...string) (stdout, stderr []byte, err error) {
	return runGHBounded(preflightReadTimeout, args...)
}

// assertContains checks that the output contains the expected substring.
// Fails the test if the substring is not found.
func assertContains(t *testing.T, output, expected string) {
	t.Helper()

	if !strings.Contains(output, expected) {
		t.Errorf("Expected output to contain %q\nGot: %s", expected, output)
	}
}

// assertNotContains checks that the output does not contain the substring.
// Fails the test if the substring is found.
func assertNotContains(t *testing.T, output, notExpected string) {
	t.Helper()

	if strings.Contains(output, notExpected) {
		t.Errorf("Expected output to NOT contain %q\nGot: %s", notExpected, output)
	}
}

// describeResult renders the command that produced result with its exit code,
// stdout and stderr, so a failed assertion can be diagnosed without a re-run.
func describeResult(result *CommandResult) string {
	return fmt.Sprintf("Command: gh pmu %s\nExit code: %d\nStdout: %s\nStderr: %s",
		strings.Join(result.Args, " "), result.ExitCode, result.Stdout, result.Stderr)
}

// assertResultContains checks that the command's stdout contains expected.
// Unlike assertContains, a failure names the command and its stderr.
func assertResultContains(t testing.TB, result *CommandResult, expected string) {
	t.Helper()

	if !strings.Contains(result.Stdout, expected) {
		t.Errorf("Expected stdout to contain %q\n%s", expected, describeResult(result))
	}
}

// assertResultNotContains checks that the command's stdout does not contain
// notExpected. A failure names the command and its stderr.
func assertResultNotContains(t testing.TB, result *CommandResult, notExpected string) {
	t.Helper()

	if strings.Contains(result.Stdout, notExpected) {
		t.Errorf("Expected stdout to NOT contain %q\n%s", notExpected, describeResult(result))
	}
}

// assertResultStderrContains checks that the command's stderr contains
// expected. A failure names the command and its stdout.
func assertResultStderrContains(t testing.TB, result *CommandResult, expected string) {
	t.Helper()

	if !strings.Contains(result.Stderr, expected) {
		t.Errorf("Expected stderr to contain %q\n%s", expected, describeResult(result))
	}
}

// assertExitCode checks that the command result has the expected exit code.
func assertExitCode(t *testing.T, result *CommandResult, expected int) {
	t.Helper()

	if result.ExitCode != expected {
		t.Errorf("Expected exit code %d, got %d\nStdout: %s\nStderr: %s",
			expected, result.ExitCode, result.Stdout, result.Stderr)
	}
}

// createTestIssue creates a test issue with the [E2E] prefix in the title.
// Returns the issue number and a cleanup function.
func createTestIssue(t *testing.T, cfg *TestConfig, title string) int {
	t.Helper()

	// Prefix with [E2E] for cleanup identification
	fullTitle := fmt.Sprintf("[E2E] %s", title)

	result := runPMU(t, cfg.Dir, "create",
		"--title", fullTitle,
		"--status", "backlog",
		"--priority", "p2",
	)

	if result.ExitCode != 0 {
		t.Fatalf("Failed to create test issue: %s\nStderr: %s", result.Stdout, result.Stderr)
	}

	issueNum := extractIssueNumber(t, result.Stdout)
	return issueNum
}

// extractIssueNumber parses an issue number from command output.
// Handles both URL format (https://github.com/owner/repo/issues/123)
// and plain formats like "Created issue #123" or just the number.
func extractIssueNumber(t *testing.T, output string) int {
	t.Helper()

	// Try URL format first
	urlPattern := regexp.MustCompile(`/issues/(\d+)`)
	if matches := urlPattern.FindStringSubmatch(output); len(matches) > 1 {
		num, err := strconv.Atoi(matches[1])
		if err == nil {
			return num
		}
	}

	// Try "#123" format
	hashPattern := regexp.MustCompile(`#(\d+)`)
	if matches := hashPattern.FindStringSubmatch(output); len(matches) > 1 {
		num, err := strconv.Atoi(matches[1])
		if err == nil {
			return num
		}
	}

	// Try plain number at end of line
	numberPattern := regexp.MustCompile(`(\d+)\s*$`)
	if matches := numberPattern.FindStringSubmatch(output); len(matches) > 1 {
		num, err := strconv.Atoi(matches[1])
		if err == nil {
			return num
		}
	}

	t.Fatalf("Could not extract issue number from output: %s", output)
	return 0
}

// waitForProjectSync waits for GitHub's eventual consistency by retrying
// a command until the expected content appears or timeout is reached.
// Uses 2-second intervals between retries for GitHub API eventual consistency.
func waitForProjectSync(t *testing.T, cfg *TestConfig, maxRetries int, args []string, expectedContent string) *CommandResult {
	t.Helper()

	for i := 0; i < maxRetries; i++ {
		result := runPMU(t, cfg.Dir, args...)
		if result.ExitCode == 0 && strings.Contains(result.Stdout, expectedContent) {
			return result
		}
		if i < maxRetries-1 {
			t.Logf("Retry %d/%d: waiting for project sync...", i+1, maxRetries)
			// Sleep 2 seconds between retries for GitHub eventual consistency
			time.Sleep(2 * time.Second)
		}
	}

	// Return last result even if it doesn't contain expected content
	return runPMU(t, cfg.Dir, args...)
}

// deleteTestIssue closes and deletes a test issue.
// Uses gh issue commands directly since we need to delete from the repository.
func deleteTestIssue(t *testing.T, issueNum int) {
	t.Helper()

	repo := userFixture.Repo

	// Close the issue first
	stdout, stderr, err := runGH("issue", "close",
		"--repo", repo,
		strconv.Itoa(issueNum),
		"--reason", "not planned",
	)
	if err != nil {
		t.Logf("Warning: failed to close test issue #%d: %v\nOutput: %s%s", issueNum, err, stdout, stderr)
	}

	// Try to delete (requires admin permissions)
	_, _, _ = runGH("issue", "delete",
		"--repo", repo,
		strconv.Itoa(issueNum),
		"--yes",
	) // Ignore errors - deletion may not be available
}

// getIssueLabels retrieves labels for an issue using gh CLI.
// Returns a slice of label names.
func getIssueLabels(t *testing.T, issueNum int) []string {
	t.Helper()

	repo := userFixture.Repo
	output, _, err := runGH("issue", "view",
		"--repo", repo,
		strconv.Itoa(issueNum),
		"--json", "labels",
		"--jq", ".labels[].name",
	)
	if err != nil {
		t.Fatalf("Failed to get labels for issue #%d: %v", issueNum, err)
	}
	labelsStr := strings.TrimSpace(string(output))
	if labelsStr == "" {
		return []string{}
	}
	return strings.Split(labelsStr, "\n")
}

// Label reads retry on the same schedule as waitForProjectSync: GitHub
// applies labels with eventual consistency, so one just written can be missed.
const (
	labelReadAttempts = 5
	labelReadInterval = 2 * time.Second
)

// assertHasLabel verifies an issue has a specific label, re-reading it up to
// labelReadAttempts times. Every read goes through getIssueLabels and so
// runGH, which keeps retries paced by the shared limiter (#920).
// Fails the test if the label is still not found.
func assertHasLabel(t *testing.T, issueNum int, expectedLabel string) {
	t.Helper()

	assertHasLabelWith(t, issueNum, expectedLabel,
		func() []string { return getIssueLabels(t, issueNum) },
		time.Sleep)
}

// assertHasLabelWith is assertHasLabel with its label reader and sleep
// injected. It returns on the first read that has expectedLabel, and on
// failure reports the last labels seen and how many reads were made.
func assertHasLabelWith(t testing.TB, issueNum int, expectedLabel string, read func() []string, sleep func(time.Duration)) {
	t.Helper()

	var labels []string
	for attempt := 1; attempt <= labelReadAttempts; attempt++ {
		labels = read()
		for _, label := range labels {
			if label == expectedLabel {
				return
			}
		}
		if attempt < labelReadAttempts {
			sleep(labelReadInterval)
		}
	}
	t.Errorf("Issue #%d missing expected label %q after %d attempts, last seen: %v",
		issueNum, expectedLabel, labelReadAttempts, labels)
}

// extractProjectNumber parses a project number from init command output.
// Handles format: "Created project: name (#NN)"
func extractProjectNumber(t *testing.T, output string) int {
	t.Helper()

	pattern := regexp.MustCompile(`#(\d+)\)`)
	if matches := pattern.FindStringSubmatch(output); len(matches) > 1 {
		num, err := strconv.Atoi(matches[1])
		if err == nil {
			return num
		}
	}
	return 0
}

// deleteTestProject deletes a project the user fixture's tests created.
func deleteTestProject(t *testing.T, projectNumber int) {
	t.Helper()
	deleteFixtureProject(t, userFixture, projectNumber)
}

// deleteFixtureProject deletes a project a test created under f's owner. It
// never deletes the fixture's template project.
func deleteFixtureProject(t *testing.T, f Fixture, projectNumber int) {
	t.Helper()

	if projectNumber <= 0 || projectNumber == f.TemplateProject {
		return
	}

	stdout, stderr, err := runGH("project", "delete",
		strconv.Itoa(projectNumber),
		"--owner", f.Owner,
	)
	if err != nil {
		t.Logf("Warning: failed to delete test project #%d: %v\nOutput: %s%s", projectNumber, err, stdout, stderr)
	} else {
		t.Logf("Deleted test project #%d", projectNumber)
	}
}

// parseCopiedProjectNumber reads the new project's number from the stdout of
// gh project copy --format json.
func parseCopiedProjectNumber(stdout []byte) (int, error) {
	var copied struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(stdout, &copied); err != nil {
		return 0, fmt.Errorf("parse gh project copy output: %w\n%s", err, stdout)
	}
	if copied.Number <= 0 {
		return 0, fmt.Errorf("gh project copy output has no project number: %s", stdout)
	}
	return copied.Number, nil
}

// templateCopyInfix separates the repository's name from the nanosecond
// timestamp in the title copyTemplateProject gives each copy. Orphan cleanup
// reads the same title shape (templateCopyCreated).
const templateCopyInfix = "-copy-"

// copyTemplateProject copies f's template project with gh project copy and
// returns the copy's number and title. Unlike gh pmu init --source-project it
// changes nothing in the copy, so the copy's fields are the template's.
//
// The copy is deleted when the test ends, also when the test fails. Its
// cleanup is registered before the copy is made and finds the copy by its
// title when its number never became known (gh failed after creating it, or
// printed output parseCopiedProjectNumber cannot read). The title is therefore
// unique to this call, never the repository's name: a project init created,
// in this run or a concurrent one, must not match it. Orphan cleanup
// (isOrphanProject) collects a copy left behind by a failed delete or by a
// test process that died before its cleanup ran, by this title's shape, once
// the timestamp in it is older than templateCopyOrphanAge.
func copyTemplateProject(t *testing.T, f Fixture) (number int, title string) {
	t.Helper()

	title = fmt.Sprintf("%s%s%d", f.RepoName(), templateCopyInfix, time.Now().UnixNano())
	t.Cleanup(func() { deleteProjectCopy(t, f, title, number) })

	stdout, stderr, err := runGH("project", "copy", strconv.Itoa(f.TemplateProject),
		"--source-owner", f.Owner,
		"--target-owner", f.Owner,
		"--title", title,
		"--format", "json",
	)
	if err != nil {
		t.Fatalf("Failed to copy template project #%d: %v\nOutput: %s%s", f.TemplateProject, err, stdout, stderr)
	}
	t.Logf("gh project copy: %s", bytes.TrimSpace(stdout))
	if number, err = parseCopiedProjectNumber(stdout); err != nil {
		t.Fatalf("Copied template project #%d as %q but cannot tell the copy's number: %v", f.TemplateProject, title, err)
	}
	return number, title
}

// ghRunner runs a gh command: runGH in the suite, a fake in the unit tests of
// the copy cleanup.
type ghRunner func(args ...string) (stdout, stderr []byte, err error)

// deleteProjectCopy deletes the project copyTemplateProject made under f's
// owner: by number when it is known, otherwise every project carrying the
// copy's unique title. A copy that cannot be looked up, or whose delete fails
// while it still exists, fails the test, naming the copy to delete by hand.
func deleteProjectCopy(t *testing.T, f Fixture, title string, number int) {
	t.Helper()
	removeProjectCopy(t, f, title, number, runGH)
}

// removeProjectCopy is deleteProjectCopy with the gh runner passed in.
func removeProjectCopy(t testing.TB, f Fixture, title string, number int, gh ghRunner) {
	t.Helper()

	if number > 0 {
		deleteCopyNumbered(t, f, title, number, gh)
		return
	}
	stdout, stderr, err := gh("project", "list",
		"--owner", f.Owner,
		"--format", "json",
		"--limit", "1000",
	)
	if err != nil {
		t.Errorf("Could not list %s's projects to delete the copy titled %q, delete it by hand: %v\nOutput: %s%s", f.Owner, title, err, stdout, stderr)
		return
	}
	numbers, err := projectNumbersTitled(stdout, title)
	if err != nil {
		t.Errorf("Could not read %s's projects to delete the copy titled %q, delete it by hand: %v", f.Owner, title, err)
		return
	}
	if len(numbers) == 0 {
		t.Logf("No project titled %q under %s: the copy was not created", title, f.Owner)
	}
	for _, n := range numbers {
		deleteCopyNumbered(t, f, title, n, gh)
	}
}

// deleteCopyNumbered deletes project number, the copy titled title, under f's
// owner. It never deletes the fixture's template project. A failed delete
// fails the test, naming the copy to delete by hand, unless gh project view
// then reports the copy gone (a test that deleted it itself, as
// TestDeleteProjectCopy_FindsCopyByTitleWhenNumberUnknown does): a copy left
// on the owner's account is never only logged.
func deleteCopyNumbered(t testing.TB, f Fixture, title string, number int, gh ghRunner) {
	t.Helper()

	if number <= 0 || number == f.TemplateProject {
		return
	}
	stdout, stderr, err := gh("project", "delete", strconv.Itoa(number), "--owner", f.Owner)
	if err == nil {
		t.Logf("Deleted test project #%d", number)
		return
	}
	viewOut, viewErrOut, viewErr := gh("project", "view", strconv.Itoa(number), "--owner", f.Owner, "--format", "json")
	if viewErr != nil {
		exists, classifyErr := classifyProjectView(viewOut, viewErrOut, viewErr)
		if classifyErr == nil && !exists {
			t.Logf("Copy #%d titled %q is already gone", number, title)
			return
		}
	}
	t.Errorf("Could not delete %s's copy #%d titled %q, delete it by hand: %v\nOutput: %s%s", f.Owner, number, title, err, stdout, stderr)
}

// projectNumbersTitled returns the numbers of the projects in the stdout of
// gh project list --format json whose title is exactly title.
func projectNumbersTitled(stdout []byte, title string) ([]int, error) {
	var resp struct {
		Projects []e2eProject `json:"projects"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return nil, fmt.Errorf("parse gh project list output: %w\n%s", err, stdout)
	}
	var numbers []int
	for _, p := range resp.Projects {
		if p.Title == title {
			numbers = append(numbers, p.Number)
		}
	}
	return numbers, nil
}

// boardOption is one option of a single-select project field, as the board
// reports it.
type boardOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// optionIDs maps each option's name to its ID.
func optionIDs(options []boardOption) map[string]string {
	ids := make(map[string]string, len(options))
	for _, o := range options {
		ids[o.Name] = o.ID
	}
	return ids
}

// priorityOptionsQuery reads a project's Priority field through
// repositoryOwner, which resolves for a user and for an organization.
const priorityOptionsQuery = `query($owner:String!,$number:Int!){repositoryOwner(login:$owner){... on ProjectV2Owner{projectV2(number:$number){field(name:"Priority"){... on ProjectV2SingleSelectField{id name options{id name}}}}}}}`

// boardPriorityOptions reads the options of project number's Priority field
// under f's owner from the API, in board order.
func boardPriorityOptions(f Fixture, number int) ([]boardOption, error) {
	stdout, stderr, err := runGH("api", "graphql",
		"-f", "query="+priorityOptionsQuery,
		"-f", "owner="+f.Owner,
		"-F", "number="+strconv.Itoa(number),
	)
	if err != nil {
		return nil, fmt.Errorf("gh api graphql: %w\nOutput: %s%s", err, stdout, stderr)
	}
	return parsePriorityOptions(stdout)
}

// parsePriorityOptions reads the Priority field's options from a
// priorityOptionsQuery response. A project that is missing, or whose Priority
// field is missing or not single-select, is an error, never an empty list.
func parsePriorityOptions(stdout []byte) ([]boardOption, error) {
	var resp struct {
		Data struct {
			RepositoryOwner *struct {
				ProjectV2 *struct {
					Field *struct {
						ID      string        `json:"id"`
						Options []boardOption `json:"options"`
					} `json:"field"`
				} `json:"projectV2"`
			} `json:"repositoryOwner"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return nil, fmt.Errorf("parse Priority options: %w\n%s", err, stdout)
	}
	owner := resp.Data.RepositoryOwner
	if owner == nil || owner.ProjectV2 == nil {
		return nil, fmt.Errorf("response has no project: %s", stdout)
	}
	field := owner.ProjectV2.Field
	if field == nil || field.ID == "" {
		return nil, fmt.Errorf("project has no single-select Priority field: %s", stdout)
	}
	return field.Options, nil
}

// checkPreconditions returns why the fixture tests must not run: the core or
// GraphQL quota is below minRemaining, a selected fixture's template project
// has drifted from what the tests assume, or either could not be read. The
// quota is read first, and costs none, so a run short of quota sends nothing
// else.
func checkPreconditions(selected map[string]bool, minRemaining int, gh ghRunner) error {
	core, graphQL, err := readRemainingQuota(gh)
	if err != nil {
		return fmt.Errorf("cannot read gh api rate_limit: %w", err)
	}
	if err := ratelimit.CheckQuota(core, graphQL, minRemaining); err != nil {
		return err
	}
	for _, f := range allFixtures {
		if !selected[f.Name] || f.Template == nil {
			continue
		}
		fields, err := readTemplateFields(f, gh)
		if err != nil {
			return fmt.Errorf("cannot read the %s fixture's template project #%d: %w", f.Name, f.TemplateProject, err)
		}
		if err := compareTemplateFields(f, fields); err != nil {
			return err
		}
	}
	return nil
}

// readRemainingQuota reads the remaining core and GraphQL quota with gh api
// rate_limit.
func readRemainingQuota(gh ghRunner) (core, graphQL int, err error) {
	stdout, stderr, err := gh("api", "rate_limit")
	if err != nil {
		return 0, 0, fmt.Errorf("%w\nOutput: %s%s", err, stdout, stderr)
	}
	return parseRateLimit(stdout)
}

// parseRateLimit reads the remaining core and GraphQL counts from a gh api
// rate_limit response. A response without either count is an error, never zero
// or a pass.
func parseRateLimit(stdout []byte) (core, graphQL int, err error) {
	type resource struct {
		Remaining *int `json:"remaining"`
	}
	var resp struct {
		Resources struct {
			Core    resource `json:"core"`
			GraphQL resource `json:"graphql"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return 0, 0, fmt.Errorf("parse rate_limit response: %w\n%s", err, stdout)
	}
	c, g := resp.Resources.Core.Remaining, resp.Resources.GraphQL.Remaining
	if c == nil || g == nil {
		return 0, 0, fmt.Errorf("response has no core and graphql remaining counts: %s", stdout)
	}
	return *c, *g, nil
}

// projectField is one field of a project board, with its options when it is
// single-select.
type projectField struct {
	Name    string        `json:"name"`
	Options []boardOption `json:"options"`
}

// templateFieldsQuery reads the names of a project's fields, and the option
// names of its single-select fields, in one query. A project holds at most 50
// fields, so one page of 100 is all of them.
const templateFieldsQuery = `query($owner:String!,$number:Int!){repositoryOwner(login:$owner){... on ProjectV2Owner{projectV2(number:$number){fields(first:100){nodes{... on ProjectV2FieldCommon{name} ... on ProjectV2SingleSelectField{options{name}}}}}}}}`

// readTemplateFields reads the fields of f's template project from the API.
func readTemplateFields(f Fixture, gh ghRunner) ([]projectField, error) {
	stdout, stderr, err := gh("api", "graphql",
		"-f", "query="+templateFieldsQuery,
		"-f", "owner="+f.Owner,
		"-F", "number="+strconv.Itoa(f.TemplateProject),
	)
	if err != nil {
		return nil, fmt.Errorf("gh api graphql: %w\nOutput: %s%s", err, stdout, stderr)
	}
	return parseTemplateFields(stdout)
}

// parseTemplateFields reads the fields from a templateFieldsQuery response. A
// response without the project's field list is an error, never an empty list.
func parseTemplateFields(stdout []byte) ([]projectField, error) {
	var resp struct {
		Data struct {
			RepositoryOwner *struct {
				ProjectV2 *struct {
					Fields *struct {
						Nodes []projectField `json:"nodes"`
					} `json:"fields"`
				} `json:"projectV2"`
			} `json:"repositoryOwner"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return nil, fmt.Errorf("parse project fields: %w\n%s", err, stdout)
	}
	owner := resp.Data.RepositoryOwner
	if owner == nil || owner.ProjectV2 == nil || owner.ProjectV2.Fields == nil {
		return nil, fmt.Errorf("response has no project fields: %s", stdout)
	}
	return owner.ProjectV2.Fields.Nodes, nil
}

// compareTemplateFields reports how fields, read from f's template project,
// differ from what f.Template declares: each field that is missing, and each
// Priority option that is unexpected or missing. The order of the options does
// not matter.
func compareTemplateFields(f Fixture, fields []projectField) error {
	byName := make(map[string]projectField, len(fields))
	for _, field := range fields {
		byName[field.Name] = field
	}
	var problems []string
	for _, name := range f.Template.Fields {
		if _, ok := byName[name]; !ok {
			problems = append(problems, fmt.Sprintf("no %q field", name))
		}
	}
	if priority, ok := byName["Priority"]; ok {
		have := optionIDs(priority.Options)
		want := make(map[string]bool, len(f.Template.PriorityOptions))
		for _, name := range f.Template.PriorityOptions {
			want[name] = true
			if _, ok := have[name]; !ok {
				problems = append(problems, fmt.Sprintf("field %q has missing option %q", priority.Name, name))
			}
		}
		for _, o := range priority.Options {
			if !want[o.Name] {
				problems = append(problems, fmt.Sprintf("field %q has unexpected option %q", priority.Name, o.Name))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%s fixture: template project #%d has drifted: %s (want the fields %s, and exactly the Priority options %s)",
		f.Name, f.TemplateProject, strings.Join(problems, "; "),
		strings.Join(f.Template.Fields, ", "), strings.Join(f.Template.PriorityOptions, ", "))
}

// initFailureTrailerHeader opens the structured trailer init writes to stderr
// when it fails (cmd/init_failure.go printInitFailureTrailer).
const initFailureTrailerHeader = "gh-pmu init failed:"

// parseInitFailureTrailer returns the key=value pairs of the init failure
// trailer in stderr (destinationProjectNumber, failedStep, configRewritten).
// ok is false when stderr holds no trailer.
func parseInitFailureTrailer(stderr string) (fields map[string]string, ok bool) {
	lines := strings.Split(strings.ReplaceAll(stderr, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != initFailureTrailerHeader {
			continue
		}
		fields = map[string]string{}
		for _, entry := range lines[i+1:] {
			key, value, found := strings.Cut(strings.TrimSpace(entry), "=")
			if !found || !strings.HasPrefix(entry, "  ") {
				break
			}
			fields[key] = value
		}
		return fields, true
	}
	return nil, false
}

// projectNotFoundMarker is the GraphQL error gh prints for a project number
// the owner does not have. Recorded from gh version 2.82.0 (2025-10-15):
//
//	$ gh project view 99999 --owner <user fixture owner>
//	GraphQL: Could not resolve to a ProjectV2 with the number 99999. (user.projectV2)
//	(stderr, exit status 1)
const projectNotFoundMarker = "Could not resolve to a ProjectV2"

// projectExists reports whether project number exists under f's owner. An
// error that is not gh's not-found error is returned, never read as absent.
func projectExists(f Fixture, number int) (bool, error) {
	stdout, stderr, err := runGH("project", "view", strconv.Itoa(number),
		"--owner", f.Owner, "--format", "json")
	if err == nil {
		return true, nil
	}
	return classifyProjectView(stdout, stderr, err)
}

// classifyProjectView turns a failed gh project view into projectExists'
// answer: not found is (false, nil), anything else an error.
func classifyProjectView(stdout, stderr []byte, err error) (bool, error) {
	if strings.Contains(string(stderr), projectNotFoundMarker) {
		return false, nil
	}
	return false, fmt.Errorf("gh project view: %w\nOutput: %s%s", err, stdout, stderr)
}

// readInitConfig reads the .gh-pmu.json init wrote and returns its project,
// repositories and metadata sections, failing the test if it cannot be parsed.
func readInitConfig(t *testing.T, path string) (project map[string]interface{}, repos []interface{}, metadata map[string]interface{}) {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("Failed to parse config: %v\n%s", err, data)
	}
	project, _ = cfg["project"].(map[string]interface{})
	repos, _ = cfg["repositories"].([]interface{})
	metadata, _ = cfg["metadata"].(map[string]interface{})
	return project, repos, metadata
}

// repoLinkedProjects returns the numbers of the projects linked to repo
// (owner/name), read from the repository's projectsV2 connection.
func repoLinkedProjects(repo string) ([]int, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, fmt.Errorf("repository %q is not owner/name", repo)
	}
	stdout, stderr, err := runGH("api", "graphql",
		"-f", "query=query($owner:String!,$name:String!){repository(owner:$owner,name:$name){projectsV2(first:100){nodes{number}}}}",
		"-f", "owner="+owner,
		"-f", "name="+name,
	)
	if err != nil {
		return nil, fmt.Errorf("gh api graphql: %w\nOutput: %s%s", err, stdout, stderr)
	}
	var resp struct {
		Data struct {
			Repository struct {
				ProjectsV2 struct {
					Nodes []struct {
						Number int `json:"number"`
					} `json:"nodes"`
				} `json:"projectsV2"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return nil, fmt.Errorf("parse linked projects: %w\n%s", err, stdout)
	}
	numbers := make([]int, 0, len(resp.Data.Repository.ProjectsV2.Nodes))
	for _, n := range resp.Data.Repository.ProjectsV2.Nodes {
		numbers = append(numbers, n.Number)
	}
	return numbers, nil
}

// containsInt reports whether xs contains x.
func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// TestBranchInfo holds information about a test branch
type TestBranchInfo struct {
	Name         string
	TrackerIssue int
}

// setupTestBranch creates a test branch for tests that need to move issues.
// Returns branch info and a cleanup function. The cleanup function should be
// deferred to ensure the branch is closed even if the test fails.
func setupTestBranch(t *testing.T, cfg *TestConfig) (*TestBranchInfo, func()) {
	t.Helper()

	// Generate unique branch name with timestamp
	branchName := fmt.Sprintf("release/e2e-%d", time.Now().UnixNano())

	// Start the branch
	result := runPMU(t, cfg.Dir, "branch", "start", "--name", branchName)
	if result.ExitCode != 0 {
		t.Fatalf("Failed to start test branch: %s\nStderr: %s", result.Stdout, result.Stderr)
	}

	trackerNum := extractIssueNumber(t, result.Stdout)

	info := &TestBranchInfo{
		Name:         branchName,
		TrackerIssue: trackerNum,
	}

	cleanup := func() {
		// Close the branch
		runPMU(t, cfg.Dir, "branch", "close", "--yes")
		// Clean up tracker issue
		if trackerNum > 0 {
			runCleanupAfterTest(t, trackerNum)
		}
	}

	return info, cleanup
}

// assignIssueToBranch assigns an issue to the current branch.
// This is required before moving issues to in_progress when IDPF validation is enabled.
func assignIssueToBranch(t *testing.T, cfg *TestConfig, issueNum int) {
	t.Helper()

	result := runPMU(t, cfg.Dir, "move", fmt.Sprintf("%d", issueNum), "--branch", "current")
	if result.ExitCode != 0 {
		t.Fatalf("Failed to assign issue #%d to branch: %s\nStderr: %s", issueNum, result.Stdout, result.Stderr)
	}
}

// recordingTB captures Errorf calls so an assertion helper's failure path can
// be tested without failing the enclosing test.
type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// Fatalf records the failure and, unlike testing.T, returns to the caller.
func (r *recordingTB) Fatalf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// labelReads returns a reader that yields each label set in turn, repeating
// the last one, and counts how many times it was called.
func labelReads(sets ...[]string) (func() []string, *int) {
	calls := 0
	return func() []string {
		i := calls
		if i >= len(sets) {
			i = len(sets) - 1
		}
		calls++
		return sets[i]
	}, &calls
}

func TestAssertHasLabelWith_ReturnsOnFirstMatchWithoutSleeping(t *testing.T) {
	rec := &recordingTB{TB: t}
	read, calls := labelReads([]string{"bug", "epic"})
	var sleeps []time.Duration

	assertHasLabelWith(rec, 7, "epic", read, func(d time.Duration) { sleeps = append(sleeps, d) })

	if len(rec.errors) != 0 || *calls != 1 || len(sleeps) != 0 {
		t.Errorf("want 1 read, no sleep, no error; got reads=%d sleeps=%v errors=%v", *calls, sleeps, rec.errors)
	}
}

func TestAssertHasLabelWith_RetriesUntilLabelAppears(t *testing.T) {
	rec := &recordingTB{TB: t}
	read, calls := labelReads([]string{}, []string{"bug"}, []string{"bug", "story"})
	var sleeps []time.Duration

	assertHasLabelWith(rec, 7, "story", read, func(d time.Duration) { sleeps = append(sleeps, d) })

	if len(rec.errors) != 0 || *calls != 3 {
		t.Errorf("want success on the third read; got reads=%d errors=%v", *calls, rec.errors)
	}
	if len(sleeps) != 2 || sleeps[0] != 2*time.Second || sleeps[1] != 2*time.Second {
		t.Errorf("want two 2s sleeps between three reads, got %v", sleeps)
	}
}

func TestAssertHasLabelWith_GivesUpAfterFiveAttemptsReportingLastLabels(t *testing.T) {
	rec := &recordingTB{TB: t}
	read, calls := labelReads([]string{}, []string{"bug"}, []string{"bug", "branch"})
	var sleeps []time.Duration

	assertHasLabelWith(rec, 42, "epic", read, func(d time.Duration) { sleeps = append(sleeps, d) })

	if *calls != 5 || len(sleeps) != 4 {
		t.Errorf("want 5 reads and 4 sleeps, got reads=%d sleeps=%d", *calls, len(sleeps))
	}
	if len(rec.errors) != 1 {
		t.Fatalf("want exactly one failure, got %v", rec.errors)
	}
	msg := rec.errors[0]
	for _, want := range []string{"#42", `"epic"`, "[bug branch]", "5 attempts"} {
		if !strings.Contains(msg, want) {
			t.Errorf("failure message missing %q: %s", want, msg)
		}
	}
}

// failedResult is a CommandResult whose every part is distinguishable in a
// failure message.
func failedResult() *CommandResult {
	return &CommandResult{
		Args:     []string{"list", "--status", "backlog"},
		Stdout:   "#12 First issue",
		Stderr:   "warning: slow response",
		ExitCode: 0,
	}
}

// assertFailureNamesCommand fails t unless rec holds exactly one failure that
// names the args, stdout and stderr of failedResult and the wanted substring.
func assertFailureNamesCommand(t *testing.T, rec *recordingTB, substring string) {
	t.Helper()
	if len(rec.errors) != 1 {
		t.Fatalf("want exactly one failure, got %v", rec.errors)
	}
	msg := rec.errors[0]
	for _, want := range []string{"gh pmu list --status backlog", "#12 First issue", "warning: slow response", strconv.Quote(substring)} {
		if !strings.Contains(msg, want) {
			t.Errorf("failure message missing %q: %s", want, msg)
		}
	}
}

func TestAssertResultContains_FailureNamesArgsStdoutAndStderr(t *testing.T) {
	rec := &recordingTB{TB: t}
	assertResultContains(rec, failedResult(), "#99")
	assertFailureNamesCommand(t, rec, "#99")
}

func TestAssertResultContains_PassesWhenStdoutHasSubstring(t *testing.T) {
	rec := &recordingTB{TB: t}
	assertResultContains(rec, failedResult(), "#12")
	if len(rec.errors) != 0 {
		t.Errorf("want no failure, got %v", rec.errors)
	}
}

func TestAssertResultNotContains_FailureNamesArgsStdoutAndStderr(t *testing.T) {
	rec := &recordingTB{TB: t}
	assertResultNotContains(rec, failedResult(), "#12")
	assertFailureNamesCommand(t, rec, "#12")
}

func TestAssertResultNotContains_PassesWhenStdoutLacksSubstring(t *testing.T) {
	rec := &recordingTB{TB: t}
	assertResultNotContains(rec, failedResult(), "#99")
	if len(rec.errors) != 0 {
		t.Errorf("want no failure, got %v", rec.errors)
	}
}

func TestAssertResultStderrContains_FailureNamesArgsStdoutAndStderr(t *testing.T) {
	rec := &recordingTB{TB: t}
	assertResultStderrContains(rec, failedResult(), "--repo")
	assertFailureNamesCommand(t, rec, "--repo")
}

func TestAssertResultStderrContains_PassesWhenStderrHasSubstring(t *testing.T) {
	rec := &recordingTB{TB: t}
	assertResultStderrContains(rec, failedResult(), "slow response")
	if len(rec.errors) != 0 {
		t.Errorf("want no failure, got %v", rec.errors)
	}
}

func TestRunPMU_RecordsCommandArgs(t *testing.T) {
	result := runPMU(t, t.TempDir(), "--help")

	if strings.Join(result.Args, " ") != "--help" {
		t.Errorf("want Args [--help], got %q", result.Args)
	}
}

func TestParseInitFailureTrailer_ReadsEveryKeyAfterOtherStderr(t *testing.T) {
	stderr := "warning: could not link repository: boom\r\n" +
		"gh-pmu init failed:\r\n" +
		"  destinationProjectNumber=123\r\n" +
		"  failedStep=write-config\r\n" +
		"  configRewritten=true\r\n" +
		"Error: failed to write config: access denied\r\n"

	fields, ok := parseInitFailureTrailer(stderr)

	if !ok {
		t.Fatalf("want a trailer, got none from %q", stderr)
	}
	want := map[string]string{"destinationProjectNumber": "123", "failedStep": "write-config", "configRewritten": "true"}
	if len(fields) != len(want) {
		t.Errorf("want exactly %v, got %v", want, fields)
	}
	for k, v := range want {
		if fields[k] != v {
			t.Errorf("%s: want %q, got %q", k, v, fields[k])
		}
	}
}

func TestParseInitFailureTrailer_ReportsNoTrailer(t *testing.T) {
	if fields, ok := parseInitFailureTrailer("Error: config already exists\n"); ok {
		t.Errorf("want no trailer, got %v", fields)
	}
}

func TestParsePriorityOptions_ReadsOptionsInBoardOrder(t *testing.T) {
	// Recorded stdout of priorityOptionsQuery against the user fixture's
	// template project, gh version 2.82.0 (2025-10-15).
	recorded := `{"data":{"repositoryOwner":{"projectV2":{"field":{"id":"PVTSSF_lAHOAATLPs4BM2I6zg8AyRU","name":"Priority","options":[{"id":"79628723","name":"P0"},{"id":"0a877460","name":"P1"},{"id":"da944a9c","name":"P2"}]}}}}}`

	options, err := parsePriorityOptions([]byte(recorded))

	if err != nil {
		t.Fatalf("want options, got error: %v", err)
	}
	want := []boardOption{{ID: "79628723", Name: "P0"}, {ID: "0a877460", Name: "P1"}, {ID: "da944a9c", Name: "P2"}}
	if len(options) != len(want) {
		t.Fatalf("want %v, got %v", want, options)
	}
	for i := range want {
		if options[i] != want[i] {
			t.Errorf("option %d: want %v, got %v", i, want[i], options[i])
		}
	}
}

func TestParsePriorityOptions_MissingProjectOrFieldIsAnError(t *testing.T) {
	for name, stdout := range map[string]string{
		"no owner":          `{"data":{"repositoryOwner":null}}`,
		"no project":        `{"data":{"repositoryOwner":{"projectV2":null}}}`,
		"no Priority field": `{"data":{"repositoryOwner":{"projectV2":{"field":null}}}}`,
		"not single-select": `{"data":{"repositoryOwner":{"projectV2":{"field":{}}}}}`,
		"not JSON":          `HTTP 502`,
	} {
		if options, err := parsePriorityOptions([]byte(stdout)); err == nil {
			t.Errorf("%s: want an error, got options %v", name, options)
		}
	}
}

func TestProjectNumbersTitled_MatchesWholeTitleOnly(t *testing.T) {
	// The first entry is recorded from `gh project list --owner <user fixture
	// owner> --format json --limit 1000`, gh version 2.82.0 (2025-10-15): the
	// user fixture's template project, with its owner, number and title read
	// from userFixture (fixture_test.go holds those literals). The owner's other
	// projects are left out, and the second entry is written by hand to share
	// the first one's title prefix.
	f := userFixture
	stdout := `{"projects":[` +
		fmt.Sprintf(`{"closed":false,"fields":{"totalCount":20},"id":"PVT_kwHOAATLPs4BM2I6","items":{"totalCount":18},"number":%d,"owner":{"login":%q,"type":"User"},"public":false,"readme":"","shortDescription":"","title":%q,"url":"https://github.com/users/%s/projects/%d"},`,
			f.TemplateProject, f.Owner, f.ProjectName, f.Owner, f.TemplateProject) +
		fmt.Sprintf(`{"number":300,"title":%q}`, f.ProjectName+"-copy-1") +
		`],"totalCount":2}`

	numbers, err := projectNumbersTitled([]byte(stdout), f.ProjectName)
	if err != nil || len(numbers) != 1 || numbers[0] != f.TemplateProject {
		t.Errorf("want [%d], got %v (error %v)", f.TemplateProject, numbers, err)
	}

	numbers, err = projectNumbersTitled([]byte(stdout), f.ProjectName[:len(f.ProjectName)-1])
	if err != nil || len(numbers) != 0 {
		t.Errorf("want no match for a title prefix, got %v (error %v)", numbers, err)
	}
}

func TestProjectNumbersTitled_UnreadableListIsAnError(t *testing.T) {
	if numbers, err := projectNumbersTitled([]byte("HTTP 502"), "any"); err == nil {
		t.Errorf("want an error, got numbers %v", numbers)
	}
}

// TestDeleteProjectCopy_FindsCopyByTitleWhenNumberUnknown runs the cleanup
// path copyTemplateProject takes when the copy exists but its number was never
// read, against a live copy: the unit tests cannot show that a title lookup
// finds a project gh has just created. The cleanup copyTemplateProject
// registered then fails to delete the copy, sees it gone and only logs that.
func TestDeleteProjectCopy_FindsCopyByTitleWhenNumberUnknown(t *testing.T) {
	f := requireFixture(t, userFixture)
	number, title := copyTemplateProject(t, f)

	deleteProjectCopy(t, f, title, 0)

	exists, err := projectExists(f, number)
	if err != nil {
		t.Fatalf("Failed to check whether copy #%d still exists: %v", number, err)
	}
	if exists {
		t.Errorf("Expected the copy titled %q (#%d) to be deleted by its title, it still exists", title, number)
	}
}

// fakeCopyGH answers the gh commands the copy cleanup runs: project list with
// listed, project delete with deleteErr, and project view with viewStderr and
// viewErr. It records every command it was given.
type fakeCopyGH struct {
	listed     string
	deleteErr  error
	viewStderr string
	viewErr    error
	calls      [][]string
}

func (g *fakeCopyGH) run(args ...string) (stdout, stderr []byte, err error) {
	g.calls = append(g.calls, args)
	switch {
	case len(args) > 1 && args[1] == "list":
		return []byte(g.listed), nil, nil
	case len(args) > 1 && args[1] == "delete":
		if g.deleteErr != nil {
			return nil, []byte("HTTP 502: Bad Gateway"), g.deleteErr
		}
		return nil, nil, nil
	case len(args) > 1 && args[1] == "view":
		return []byte("{}"), []byte(g.viewStderr), g.viewErr
	}
	return nil, nil, fmt.Errorf("unexpected gh command %v", args)
}

// copyCleanupCases are the two ways the copy cleanup reaches a delete: by the
// number copyTemplateProject read, and by the title when that number is
// unknown. A hand-written copy number 300 stands for the copy.
func copyCleanupCases(title string) map[string]struct {
	number int
	listed string
} {
	return map[string]struct {
		number int
		listed string
	}{
		"number known":   {number: 300},
		"found by title": {listed: fmt.Sprintf(`{"projects":[{"number":300,"title":%q}],"totalCount":1}`, title)},
	}
}

func TestRemoveProjectCopy_FailedDeleteOfExistingCopyFailsTheTest(t *testing.T) {
	f := userFixture
	title := f.RepoName() + templateCopyInfix + "1"
	for name, c := range copyCleanupCases(title) {
		gh := &fakeCopyGH{listed: c.listed, deleteErr: errors.New("exit status 1")}
		rec := &recordingTB{TB: t}

		removeProjectCopy(rec, f, title, c.number, gh.run)

		if len(rec.errors) != 1 {
			t.Errorf("%s: want the failed delete of a copy that still exists to fail the test once, got %v", name, rec.errors)
			continue
		}
		for _, want := range []string{"#300", strconv.Quote(title), "delete it by hand", "HTTP 502"} {
			if !strings.Contains(rec.errors[0], want) {
				t.Errorf("%s: failure message missing %q: %s", name, want, rec.errors[0])
			}
		}
	}
}

func TestRemoveProjectCopy_FailedDeleteOfCopyAlreadyGonePasses(t *testing.T) {
	f := userFixture
	title := f.RepoName() + templateCopyInfix + "1"
	for name, c := range copyCleanupCases(title) {
		gh := &fakeCopyGH{
			listed:     c.listed,
			deleteErr:  errors.New("exit status 1"),
			viewStderr: projectNotFoundMarker + " with the number 300. (user.projectV2)",
			viewErr:    errors.New("exit status 1"),
		}
		rec := &recordingTB{TB: t}

		removeProjectCopy(rec, f, title, c.number, gh.run)

		if len(rec.errors) != 0 {
			t.Errorf("%s: want no failure when the copy is already gone, got %v", name, rec.errors)
		}
	}
}

func TestRemoveProjectCopy_FailedDeleteWithUnreadableViewFailsTheTest(t *testing.T) {
	f := userFixture
	title := f.RepoName() + templateCopyInfix + "1"
	gh := &fakeCopyGH{
		deleteErr:  errors.New("exit status 1"),
		viewStderr: "HTTP 502: Bad Gateway",
		viewErr:    errors.New("exit status 1"),
	}
	rec := &recordingTB{TB: t}

	removeProjectCopy(rec, f, title, 300, gh.run)

	if len(rec.errors) != 1 {
		t.Errorf("want a failed delete whose copy cannot be looked up to fail the test once, got %v", rec.errors)
	}
}

func TestRemoveProjectCopy_NeverDeletesTheTemplate(t *testing.T) {
	f := userFixture
	gh := &fakeCopyGH{}
	rec := &recordingTB{TB: t}

	removeProjectCopy(rec, f, f.ProjectName, f.TemplateProject, gh.run)

	if len(gh.calls) != 0 || len(rec.errors) != 0 {
		t.Errorf("want no gh command and no failure for the template, got calls %v errors %v", gh.calls, rec.errors)
	}
}

func TestParseCopiedProjectNumber_ReadsNumberFromRecordedCopyOutput(t *testing.T) {
	// Recorded stdout of `gh project copy <user fixture template> --source-owner
	// <user fixture owner> --target-owner <user fixture owner> --title
	// gh-pmu-e2e-test-copy-1796580651997671400 --format json`, gh version 2.82.0
	// (2025-10-15), as copyTemplateProject logged it (surrounding whitespace
	// trimmed), with the owner read from userFixture (fixture_test.go holds
	// that literal). The copy was deleted by the test run that made it.
	owner := userFixture.Owner
	recorded := fmt.Sprintf(`{"closed":false,"fields":{"totalCount":13},"id":"PVT_kwHOAATLPs4Bu2cz","items":{"totalCount":0},"number":269,"owner":{"login":%q,"type":"User"},"public":false,"readme":"","shortDescription":"","title":"gh-pmu-e2e-test-copy-1796580651997671400","url":"https://github.com/users/%s/projects/269"}`, owner, owner)

	number, err := parseCopiedProjectNumber([]byte(recorded))

	if err != nil || number != 269 {
		t.Errorf("want 269, got %d (error %v)", number, err)
	}
}

func TestParseCopiedProjectNumber_OutputWithoutNumberIsAnError(t *testing.T) {
	for name, stdout := range map[string]string{
		"no number": `{"title":"gh-pmu-e2e-test"}`,
		"empty":     ``,
		"not JSON":  `HTTP 502`,
	} {
		if number, err := parseCopiedProjectNumber([]byte(stdout)); err == nil {
			t.Errorf("%s: want an error, got number %d", name, number)
		}
	}
}

func TestClassifyProjectView_NotFoundIsAbsent(t *testing.T) {
	// Recorded stderr of `gh project view 99999 --owner <user fixture owner>`,
	// gh version 2.82.0 (2025-10-15), which exited with status 1.
	recordedStderr := "GraphQL: Could not resolve to a ProjectV2 with the number 99999. (user.projectV2)\n"
	exists, err := classifyProjectView(nil, []byte(recordedStderr), errors.New("exit status 1"))
	if exists || err != nil {
		t.Errorf("want (false, nil), got (%v, %v)", exists, err)
	}
}

func TestClassifyProjectView_OtherFailureIsAnError(t *testing.T) {
	exists, err := classifyProjectView(nil, []byte("HTTP 502: Bad Gateway\n"), errors.New("exit status 1"))
	if exists || err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Errorf("want (false, error naming the output), got (%v, %v)", exists, err)
	}
}

// fakePreflightGH answers the reads checkPreconditions makes: gh api
// rate_limit with rateLimit (ample quota when empty) and rateLimitErr, and the
// template project's fields with template and templateErr. It records every
// command.
// Its rate_limit responses take the shape of recordedRateLimit. Its template
// responses are written by hand in the shape of the vendored GraphQL schema,
// not recorded from the API.
type fakePreflightGH struct {
	rateLimit    string
	rateLimitErr error
	template     string
	templateErr  error
	calls        []string
}

// rateLimitResponse is a gh api rate_limit response with the given remaining
// counts.
func rateLimitResponse(core, graphQL int) string {
	return fmt.Sprintf(`{"resources":{"core":{"limit":5000,"remaining":%d},"graphql":{"limit":5000,"remaining":%d}}}`, core, graphQL)
}

func (g *fakePreflightGH) run(args ...string) (stdout, stderr []byte, err error) {
	call := strings.Join(args, " ")
	g.calls = append(g.calls, call)
	if call == "api rate_limit" {
		switch {
		case g.rateLimitErr != nil:
			return nil, []byte("HTTP 502: Bad Gateway"), g.rateLimitErr
		case g.rateLimit != "":
			return []byte(g.rateLimit), nil, nil
		}
		return []byte(rateLimitResponse(4990, 4980)), nil, nil
	}
	if strings.HasPrefix(call, "api graphql ") {
		if g.templateErr != nil {
			return nil, []byte("HTTP 502: Bad Gateway"), g.templateErr
		}
		return []byte(g.template), nil, nil
	}
	return nil, nil, fmt.Errorf("unexpected gh command %v", args)
}

// templateResponse is a templateFieldsQuery response holding the given field
// nodes.
func templateResponse(nodes ...string) string {
	return `{"data":{"repositoryOwner":{"projectV2":{"fields":{"nodes":[` + strings.Join(nodes, ",") + `]}}}}}`
}

// singleSelectNode is one single-select field of a templateResponse.
func singleSelectNode(name string, options ...string) string {
	quoted := make([]string, len(options))
	for i, o := range options {
		quoted[i] = fmt.Sprintf(`{"name":%q}`, o)
	}
	return fmt.Sprintf(`{"name":%q,"options":[%s]}`, name, strings.Join(quoted, ","))
}

// stubPreflight makes requireFixture check its preconditions against gh, with
// only the user fixture selected and a quota floor of 1000, until the test
// ends.
func stubPreflight(t *testing.T, gh ghRunner) {
	t.Helper()
	selected, preflight, floor := selectedFixtures, fixturePreflight, minRemainingQuota
	t.Cleanup(func() { selectedFixtures, fixturePreflight, minRemainingQuota = selected, preflight, floor })
	minRemainingQuota = 1000
	selectedFixtures = map[string]bool{userFixture.Name: true}
	fixturePreflight = newFixturePreflight(gh)
}

// requireUserFixtureTwice is requireFixtureTwice for the user fixture.
func requireUserFixtureTwice(t *testing.T, g *fakePreflightGH) string {
	t.Helper()
	return requireFixtureTwice(t, g, userFixture)
}

// requireFixtureTwice calls requireFixture as two tests would and returns the
// failure both got. It fails t unless both failed with one message and the
// second call sent nothing.
func requireFixtureTwice(t *testing.T, g *fakePreflightGH, f Fixture) string {
	t.Helper()
	first, second := &recordingTB{TB: t}, &recordingTB{TB: t}

	requireFixture(first, f)
	sent := len(g.calls)
	requireFixture(second, f)

	if len(first.errors) != 1 || len(second.errors) != 1 {
		t.Fatalf("want requireFixture to fail both tests once, got %q and %q", first.errors, second.errors)
	}
	if first.errors[0] != second.errors[0] {
		t.Errorf("want one message for every test, got %q and %q", first.errors[0], second.errors[0])
	}
	if len(g.calls) != sent {
		t.Errorf("want no further gh command after the first test, got %q", g.calls[sent:])
	}
	return first.errors[0]
}

func TestPreflight_DriftedPriorityOptionsFailRequireFixture(t *testing.T) {
	status := singleSelectNode("Status", "Backlog", "Done")
	for name, c := range map[string]struct {
		options []string
		want    string
	}{
		"unexpected option": {[]string{"P0", "P1", "P2", "P3"}, `unexpected option "P3"`},
		"missing option":    {[]string{"P0", "P2"}, `missing option "P1"`},
	} {
		t.Run(name, func(t *testing.T) {
			g := &fakePreflightGH{template: templateResponse(status, singleSelectNode("Priority", c.options...))}
			stubPreflight(t, g.run)

			msg := requireUserFixtureTwice(t, g)

			for _, want := range []string{"user fixture", `"Priority"`, c.want} {
				if !strings.Contains(msg, want) {
					t.Errorf("failure message missing %q: %s", want, msg)
				}
			}
		})
	}
}

func TestPreflight_TemplateMatchingTheDeclaredOptionsPasses(t *testing.T) {
	g := &fakePreflightGH{template: templateResponse(
		`{"name":"Title"}`,
		singleSelectNode("Status", "Backlog", "Done"),
		singleSelectNode("Priority", "P2", "P0", "P1"),
	)}
	stubPreflight(t, g.run)
	rec := &recordingTB{TB: t}

	requireFixture(rec, userFixture)

	if len(rec.errors) != 0 {
		t.Errorf("want no failure, got %q", rec.errors)
	}
	templateRead := []string{
		"api graphql ",
		"query=" + templateFieldsQuery,
		"owner=" + userFixture.Owner,
		fmt.Sprintf("number=%d", userFixture.TemplateProject),
	}
	if len(g.calls) != 2 {
		t.Fatalf("want the rate_limit read and then the template read, got %q", g.calls)
	}
	for _, want := range templateRead {
		if !strings.Contains(g.calls[1], want) {
			t.Errorf("template read missing %q: %s", want, g.calls[1])
		}
	}
}

func TestPreflight_MissingTemplateFieldFailsRequireFixture(t *testing.T) {
	status := singleSelectNode("Status", "Backlog", "Done")
	priority := singleSelectNode("Priority", "P0", "P1", "P2")
	for missing, fields := range map[string][]string{
		"Status":   {priority},
		"Priority": {status},
	} {
		t.Run(missing, func(t *testing.T) {
			g := &fakePreflightGH{template: templateResponse(fields...)}
			stubPreflight(t, g.run)

			msg := requireUserFixtureTwice(t, g)

			for _, want := range []string{"user fixture", fmt.Sprintf("no %q field", missing)} {
				if !strings.Contains(msg, want) {
					t.Errorf("failure message missing %q: %s", want, msg)
				}
			}
			if strings.Contains(msg, "missing option") {
				t.Errorf("a missing field must not be reported as missing options: %s", msg)
			}
		})
	}
}

func TestPreflight_LowQuotaFailsRequireFixtureBeforeTheTemplateRead(t *testing.T) {
	for resource, response := range map[string]string{
		"core":    rateLimitResponse(999, 4980),
		"GraphQL": rateLimitResponse(4990, 999),
	} {
		t.Run(resource, func(t *testing.T) {
			g := &fakePreflightGH{rateLimit: response}
			stubPreflight(t, g.run)

			msg := requireUserFixtureTwice(t, g)

			if want := resource + " has 999 remaining"; !strings.Contains(msg, want) {
				t.Errorf("failure message missing %q: %s", want, msg)
			}
			if len(g.calls) != 1 || g.calls[0] != "api rate_limit" {
				t.Errorf("want only the rate_limit read, got %q", g.calls)
			}
		})
	}
}

func TestPreflight_LowQuotaFailsTheOrgFixtureToo(t *testing.T) {
	g := &fakePreflightGH{rateLimit: rateLimitResponse(12, 4980)}
	stubPreflight(t, g.run)
	selectedFixtures = map[string]bool{orgFixture.Name: true}

	msg := requireFixtureTwice(t, g, orgFixture)

	if want := "core has 12 remaining"; !strings.Contains(msg, want) {
		t.Errorf("failure message missing %q: %s", want, msg)
	}
}

func TestPreflight_UnreadableRateLimitFailsRequireFixture(t *testing.T) {
	for name, g := range map[string]*fakePreflightGH{
		"gh fails":            {rateLimitErr: errors.New("exit status 1")},
		"not JSON":            {rateLimit: `HTTP 502`},
		"no resources":        {rateLimit: `{}`},
		"no graphql resource": {rateLimit: `{"resources":{"core":{"remaining":4990}}}`},
		"no remaining count":  {rateLimit: `{"resources":{"core":{},"graphql":{}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			stubPreflight(t, g.run)
			// A floor of 0 passes any count that was read, so only the failed
			// read can fail the check.
			minRemainingQuota = 0

			msg := requireUserFixtureTwice(t, g)

			if want := "cannot read gh api rate_limit"; !strings.Contains(msg, want) {
				t.Errorf("failure message missing %q: %s", want, msg)
			}
			if len(g.calls) != 1 {
				t.Errorf("want only the rate_limit read, got %q", g.calls)
			}
		})
	}
}

func TestPreflight_UnreadableTemplateFailsRequireFixture(t *testing.T) {
	for name, g := range map[string]*fakePreflightGH{
		"gh fails":       {templateErr: errors.New("exit status 1")},
		"not JSON":       {template: `HTTP 502`},
		"no project":     {template: `{"data":{"repositoryOwner":{"projectV2":null}}}`},
		"no field list":  {template: `{"data":{"repositoryOwner":{"projectV2":{}}}}`},
		"no owner found": {template: `{"data":{"repositoryOwner":null}}`},
	} {
		t.Run(name, func(t *testing.T) {
			stubPreflight(t, g.run)

			msg := requireUserFixtureTwice(t, g)

			want := fmt.Sprintf("cannot read the user fixture's template project #%d", userFixture.TemplateProject)
			if !strings.Contains(msg, want) {
				t.Errorf("failure message missing %q: %s", want, msg)
			}
		})
	}
}

func TestPreflight_TestMainSetsTheConfiguredQuotaFloor(t *testing.T) {
	cfg, err := ratelimit.ConfigFromEnv(os.Getenv)
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}

	if minRemainingQuota != cfg.MinRemainingQuota {
		t.Errorf("quota floor = %d, want %d from %s", minRemainingQuota, cfg.MinRemainingQuota, ratelimit.EnvMinRemainingQuota)
	}
}

// The other preflight tests answer templateFieldsQuery with a fake gh, which
// accepts any query, so the query is checked against the vendored schema here.
func TestPreflight_TemplateFieldsQueryMatchesTheVendoredSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(getProjectRoot(), "testdata", "graphql", "schema.docs.graphql"))
	if err != nil {
		t.Fatalf("read the vendored schema: %v", err)
	}
	schema, err := githubschema.Load(&ast.Source{Name: "github.docs", Input: string(raw)})
	if err != nil {
		t.Fatalf("load the vendored schema: %v", err)
	}

	if _, errs := gqlparser.LoadQueryWithRules(schema, templateFieldsQuery, nil); len(errs) > 0 {
		t.Errorf("templateFieldsQuery does not match the schema: %v", errs)
	}
}

// recordedRateLimit is the stdout of gh api rate_limit, recorded on 2026-12-24
// and trimmed to resources.core, resources.graphql and rate. The other keys of
// resources (search, code_search and so on) are left out.
const recordedRateLimit = `{"resources":{"core":{"limit":5000,"used":19,"remaining":4981,"reset":1798147740},"graphql":{"limit":5000,"used":711,"remaining":4289,"reset":1798147630}},"rate":{"limit":5000,"used":19,"remaining":4981,"reset":1798147740}}`

func TestPreflight_ParseRateLimitReadsTheRecordedResponse(t *testing.T) {
	core, graphQL, err := parseRateLimit([]byte(recordedRateLimit))

	if err != nil || core != 4981 || graphQL != 4289 {
		t.Errorf("want core 4981 and graphql 4289, got %d and %d (error %v)", core, graphQL, err)
	}
}

// useUnansweringGH puts a stand-in gh that does not answer alone on PATH, so
// nothing the test runs can reach GitHub. The stand-in runs sleep as a child,
// which keeps the output pipes open after the stand-in itself is killed.
//
// With nothing to pace, the shared limiter is replaced by one that does not
// wait, until the test ends, so the time a test measures holds only the gh
// call, whatever intervals the run sets (#1169).
func useUnansweringGH(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in gh is a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n/bin/sleep 10\n"), 0o700); err != nil {
		t.Fatalf("write the stand-in gh: %v", err)
	}
	t.Setenv("PATH", dir)
	shared := limiter
	t.Cleanup(func() { limiter = shared })
	limiter = ratelimit.New(ratelimit.Config{}, ratelimit.RealClock{})
}

func TestRunGH_GivesUpOnAGHThatDoesNotAnswer(t *testing.T) {
	useUnansweringGH(t)
	timeout := ghCallTimeout
	t.Cleanup(func() { ghCallTimeout = timeout })
	ghCallTimeout = 200 * time.Millisecond
	start := time.Now()

	_, _, err := runGH("issue", "view", "1")

	if err == nil || !strings.Contains(err.Error(), "no answer from gh within 200ms") {
		t.Errorf("want an error saying gh did not answer within 200ms, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("want the call to give up, it took %s", elapsed)
	}
}

func TestPreflight_ReadGivesUpOnAGHThatDoesNotAnswer(t *testing.T) {
	useUnansweringGH(t)
	timeout := preflightReadTimeout
	t.Cleanup(func() { preflightReadTimeout = timeout })
	preflightReadTimeout = 200 * time.Millisecond
	start := time.Now()

	_, _, err := readRemainingQuota(runPreflightGH)

	if err == nil || !strings.Contains(err.Error(), "no answer from gh within 200ms") {
		t.Errorf("want an error saying gh did not answer within 200ms, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("want the read to give up, it took %s", elapsed)
	}
}
