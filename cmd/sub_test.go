package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
)

func TestSubCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("sub")) {
		t.Error("Expected help output to mention 'sub'")
	}
}

func TestSubAddCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub add command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("add")) {
		t.Error("Expected help output to mention 'add'")
	}
}

func TestSubAddCommand_RequiresTwoArgs(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add", "123"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when only one argument provided")
	}
}

func TestSubAddCommand_RequiresParentAndChild(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when no arguments provided")
	}
}

func TestSubCreateCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "create", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub create command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("create")) {
		t.Error("Expected help output to mention 'create'")
	}
}

func TestSubCreateCommand_HasParentFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("parent")
	if flag == nil {
		t.Fatal("Expected --parent flag to exist")
	}
}

func TestSubCreateCommand_HasTitleFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("title")
	if flag == nil {
		t.Fatal("Expected --title flag to exist")
	}
}

func TestSubCreateCommand_RequiresParentFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "create", "--title", "Test"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when --parent not provided")
	}
}

func TestSubCreateCommand_RequiresTitleFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "create", "--parent", "123"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when --title not provided")
	}
}

// TestSubCreate_DryRunWritesNothing: --dry-run resolves the parent and prints
// the plan without sending CreateIssue or AddSubIssue (#929). Offline: the
// scenario harness redirects every request to a local mock server.
func TestSubCreate_DryRunWritesNothing(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondTo("GetIssue", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{
			"issue": map[string]interface{}{
				"id": "parent-node", "number": 10, "title": "Parent epic", "state": "OPEN",
				"url":       "https://github.com/test-org/test-repo/issues/10",
				"author":    map[string]interface{}{"login": "someone"},
				"assignees": map[string]interface{}{"nodes": []interface{}{}},
				"labels":    map[string]interface{}{"nodes": []interface{}{}},
				"milestone": map[string]interface{}{"title": ""},
			},
		},
	}))
	_, cleanup := setupTestEnvironment(t, handler)
	defer cleanup()

	cmd := newSubCreateCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"--parent", "10", "--title", "Dry child", "--label", "task", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("sub create --dry-run: unexpected error: %v\n%s", err, buf.String())
	}

	for _, op := range []string{"CreateIssue", "AddSubIssue"} {
		if n := len(handler.requestsFor(op)); n != 0 {
			t.Errorf("dry run sent %d %s mutation(s); ops: %v", n, op, handler.operationNames())
		}
	}
	for _, want := range []string{"Dry run", "test-org/test-repo", "Parent epic", "Dry child", "task"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("expected %q in dry-run output, got:\n%s", want, buf.String())
		}
	}
}

// The sub-issue exists and is linked once created; failing to add it to
// --project printed a warning and exited 0. It is a partial success, and
// re-running would create a duplicate (#938).
func TestSubCreate_ProjectAddFailureIsPartialSuccess(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic"}))
	handler.respondTo("GetRepositoryID", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{"id": "repo-node-1"},
	}))
	handler.respondTo("CreateIssue", gqlData(map[string]interface{}{
		"createIssue": map[string]interface{}{
			"issue": map[string]interface{}{
				"id": "issue-node-new", "number": 21, "title": "Child", "body": "", "state": "OPEN",
				"url": "https://github.com/test-org/test-repo/issues/21",
			},
		},
	}))
	handler.respondTo("AddSubIssue", gqlData(map[string]interface{}{
		"addSubIssue": map[string]interface{}{
			"issue":    map[string]interface{}{"id": "issue-10"},
			"subIssue": map[string]interface{}{"id": "issue-node-new"},
		},
	}))
	projectMissing := map[string]interface{}{"errors": []interface{}{map[string]interface{}{"message": "Could not resolve to a ProjectV2 with the number 5."}}}
	handler.respondTo("GetUserProject", projectMissing)
	handler.respondTo("GetOrgProject", projectMissing)

	_, cleanup := setupTestEnvironment(t, handler)
	defer cleanup()

	cmd := newSubCreateCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)

	err := runSubCreate(cmd, &subCreateOptions{parent: "10", title: "Child", project: "5"})
	if !api.IsPartialSuccess(err) {
		t.Fatalf("expected a partial-success error when adding to the project fails, got: %v (output %q)", err, buf.String())
	}
	if !strings.Contains(err.Error(), "#21") || !strings.Contains(err.Error(), "project 5") {
		t.Errorf("error should name the created issue and the project step, got: %v", err)
	}
}

// #924: sub create --project accepts owner/number as well as its bare number.
func subCreateDryRunWithProject(t *testing.T, args ...string) (*mockGraphQLHandler, string, error) {
	t.Helper()
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic"}))
	handler.respondTo("GetUserProject", userProjectFixture("proj-x", "Board"))
	_, cleanup := setupTestEnvironment(t, handler)
	t.Cleanup(cleanup)

	cmd := newSubCreateCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs(append([]string{"--parent", "10", "--title", "Child", "--dry-run"}, args...))
	err := cmd.Execute()
	return handler, buf.String(), err
}

func projectLookupOwner(h *mockGraphQLHandler) (string, float64) {
	reqs := h.requestsFor("GetUserProject")
	if len(reqs) == 0 {
		return "", 0
	}
	owner, _ := reqs[0].Variables["owner"].(string)
	number, _ := reqs[0].Variables["number"].(float64)
	return owner, number
}

func TestSubCreate_ProjectOwnerNumberSelectsThatProject(t *testing.T) {
	h, out, err := subCreateDryRunWithProject(t, "--project", "other-org/7")
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if owner, number := projectLookupOwner(h); owner != "other-org" || number != 7 {
		t.Errorf("project looked up as %q #%v, want other-org #7", owner, number)
	}
	if !strings.Contains(out, "(other-org #7)") {
		t.Errorf("expected dry run to name other-org #7, got:\n%s", out)
	}
}

func TestSubCreate_BareProjectNumberKeepsLocalOwner(t *testing.T) {
	h, out, err := subCreateDryRunWithProject(t, "--project", "5")
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	owner, number := projectLookupOwner(h)
	if owner == "" || owner == "other-org" || number != 5 {
		t.Errorf("bare --project 5 looked up as %q #%v, want the configured owner #5", owner, number)
	}
}

func TestSubCreate_InvalidProjectRejectedBeforeAnyWrite(t *testing.T) {
	h, _, err := subCreateDryRunWithProject(t, "--project", "other-org/nope")
	if err == nil || !strings.Contains(err.Error(), "--project") {
		t.Fatalf("expected invalid --project rejected naming the flag, got: %v", err)
	}
	if n := len(h.requestsFor("CreateIssue")); n != 0 {
		t.Errorf("sent %d CreateIssue for an invalid --project", n)
	}
}

func TestSubCreate_CrossRepoWithoutProjectDoesNotRefuse(t *testing.T) {
	// Without --project, sub create adds to no project at all, so there is no
	// wrong-board fallback to refuse (#924).
	_, out, err := subCreateDryRunWithProject(t, "--repo", "other-org/elsewhere")
	if err != nil {
		t.Fatalf("sub create must not refuse a cross-repo child without --project: %v\n%s", err, out)
	}
}

// #945: sub add accepts several children and links them in one request.

func batchSubIssueResponse(failures map[int]string, n int) map[string]interface{} {
	data := map[string]interface{}{}
	var errs []interface{}
	for i := 0; i < n; i++ {
		alias := fmt.Sprintf("a%d", i)
		if msg, failed := failures[i]; failed {
			data[alias] = nil
			errs = append(errs, map[string]interface{}{"message": msg, "path": []interface{}{alias}})
			continue
		}
		data[alias] = map[string]interface{}{"subIssue": map[string]interface{}{"id": fmt.Sprintf("child-%d", i)}}
	}
	resp := map[string]interface{}{"data": data}
	if len(errs) > 0 {
		resp["errors"] = errs
	}
	return resp
}

func parentIssueFixture(number int) map[string]interface{} {
	return gqlData(map[string]interface{}{
		"repository": map[string]interface{}{"issue": map[string]interface{}{"parent": map[string]interface{}{
			"id": "issue-" + strconv.Itoa(number), "number": number, "title": "Some parent", "state": "OPEN",
			"url": "https://github.com/test-org/test-repo/issues/" + strconv.Itoa(number),
		}}},
	})
}

func runSubAddScenario(t *testing.T, handler *mockGraphQLHandler, args ...string) (string, error) {
	t.Helper()
	_, cleanup := setupTestEnvironment(t, handler)
	t.Cleanup(cleanup)
	cmd := newSubAddCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	err := runSubAdd(cmd, args, &subAddOptions{})
	return buf.String(), err
}

func TestSubAdd_MultiChildLinksAllInOneMutation(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic", 15: "Child A", 16: "Child B", 17: "Child C"}))
	handler.respondTo("BatchAddSubIssues", batchSubIssueResponse(nil, 3))

	out, err := runSubAddScenario(t, handler, "10", "15", "16", "17")

	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if n := len(handler.requestsFor("BatchAddSubIssues")); n != 1 {
		t.Errorf("BatchAddSubIssues requests = %d, want 1 for 3 children", n)
	}
	if n := len(handler.requestsFor("AddSubIssue")); n != 0 {
		t.Errorf("multi-child add sent %d single AddSubIssue mutations", n)
	}
	for _, want := range []string{"✓ #15: Child A", "✓ #16: Child B", "✓ #17: Child C", "Summary: 3 linked, 0 already linked, 0 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output:\n%s", want, out)
		}
	}
}

func TestSubAdd_MultiChildAlreadyLinkedToThisParentIsNotAFailure(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic", 15: "Child A", 16: "Child B"}))
	handler.respondTo("BatchAddSubIssues", batchSubIssueResponse(map[int]string{1: "Issue may not contain duplicate sub-issues"}, 2))
	handler.respondTo("GetParentIssue", parentIssueFixture(10))

	out, err := runSubAddScenario(t, handler, "10", "15", "16")

	if err != nil {
		t.Fatalf("already linked to this parent must not fail the command: %v\n%s", err, out)
	}
	for _, want := range []string{"✓ #15: Child A", "✓ #16: already linked", "Summary: 1 linked, 1 already linked, 0 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output:\n%s", want, out)
		}
	}
}

func TestSubAdd_MultiChildOtherParentFailsNonZero(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic", 15: "Child A", 16: "Child B"}))
	handler.respondTo("BatchAddSubIssues", batchSubIssueResponse(map[int]string{0: "Issue may only have one parent"}, 2))
	handler.respondTo("GetParentIssue", parentIssueFixture(99))

	out, err := runSubAddScenario(t, handler, "10", "15", "16")

	if err == nil {
		t.Fatalf("a child with a different parent must exit non-zero:\n%s", out)
	}
	for _, want := range []string{"✗ #15: already has a parent (#99)", "✓ #16: Child B", "Summary: 1 linked, 0 already linked, 1 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output:\n%s", want, out)
		}
	}
}

func TestSubAdd_MultiChildUnresolvableChildReportedOthersLinked(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic", 15: "Child A"}))
	handler.respondTo("BatchAddSubIssues", batchSubIssueResponse(nil, 1))

	out, err := runSubAddScenario(t, handler, "10", "15", "999")

	if err == nil {
		t.Fatalf("an unresolvable child must exit non-zero:\n%s", out)
	}
	if !strings.Contains(out, "✓ #15: Child A") || !strings.Contains(out, "✗ #999:") {
		t.Errorf("expected #15 linked and #999 reported failed:\n%s", out)
	}
	reqs := handler.requestsFor("BatchAddSubIssues")
	if len(reqs) != 1 {
		t.Fatalf("BatchAddSubIssues requests = %d, want 1", len(reqs))
	}
	if strings.Contains(reqs[0].Query, "input1") {
		t.Errorf("the unresolvable child must not be sent: %s", reqs[0].Query)
	}
}

// sub list discarded parent and sibling fetch errors, so a failed call printed
// "no parent" / "no siblings" and exited 0 (#939). Like the children fetch,
// they now fail the command.
func TestSubList_RelationFetchFailureReturnsError(t *testing.T) {
	gqlError := func(msg string) map[string]interface{} {
		return map[string]interface{}{"errors": []interface{}{map[string]interface{}{"message": msg}}}
	}
	parent := gqlData(map[string]interface{}{
		"repository": map[string]interface{}{"issue": map[string]interface{}{
			"parent": map[string]interface{}{"id": "issue-10", "number": 10, "title": "Parent epic", "state": "OPEN", "url": "https://github.com/test-org/test-repo/issues/10"},
		}},
	})
	cases := []struct {
		name     string
		relation string
		setup    func(*mockGraphQLHandler)
		want     string
	}{
		{"parent", "parent", func(h *mockGraphQLHandler) {
			h.respondTo("GetParentIssue", gqlError("parent lookup timed out"))
		}, "parent lookup timed out"},
		{"siblings", "siblings", func(h *mockGraphQLHandler) {
			h.respondTo("GetParentIssue", parent)
			h.respondTo("GetSubIssues", gqlError("sibling lookup timed out"))
		}, "sibling lookup timed out"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := newMockGraphQLHandler()
			handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{15: "Child"}))
			tc.setup(handler)
			_, cleanup := setupTestEnvironment(t, handler)
			defer cleanup()

			cmd := newSubListCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			cmd.SetErr(&buf)

			err := runSubList(cmd, []string{"15"}, &subListOptions{state: "all", relation: tc.relation})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error carrying %q, got: %v (output %q)", tc.want, err, buf.String())
			}
		})
	}
}

// runCrossRepoSiblings runs `sub list 15 --relation siblings` for the child
// test-org/test-repo#15, whose parent is other-org/epics#10 (#1127). Issue #10
// of the child's repository is a different issue with children of its own.
func runCrossRepoSiblings(t *testing.T, siblings ...map[string]interface{}) (*mockGraphQLHandler, string) {
	t.Helper()
	subIssuesResponse := func(nodes []map[string]interface{}) map[string]interface{} {
		return gqlData(map[string]interface{}{
			"repository": map[string]interface{}{"issue": map[string]interface{}{"subIssues": map[string]interface{}{
				"nodes":    nodes,
				"pageInfo": map[string]interface{}{"hasNextPage": false, "endCursor": ""},
			}}},
		})
	}

	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{15: "Child"}))
	handler.respondToFunc("GetParentIssue", func(req graphQLRequest) interface{} {
		parent := map[string]interface{}{
			"id": "epic-10", "number": 10, "title": "Parent epic", "state": "OPEN",
			"url": "https://github.com/other-org/epics/issues/10",
		}
		// As GraphQL does, answer only what the query selects.
		if strings.Contains(req.Query, "owner{login}") {
			parent["repository"] = map[string]interface{}{"name": "epics", "owner": map[string]interface{}{"login": "other-org"}}
		}
		return gqlData(map[string]interface{}{
			"repository": map[string]interface{}{"issue": map[string]interface{}{"parent": parent}},
		})
	})
	handler.respondToFunc("GetSubIssues", func(req graphQLRequest) interface{} {
		if req.Variables["owner"] == "other-org" && req.Variables["repo"] == "epics" {
			return subIssuesResponse(siblings)
		}
		return subIssuesResponse([]map[string]interface{}{
			siblingNode("unrelated-30", 30, "Unrelated issue", "test-org", "test-repo"),
		})
	})
	_, cleanup := setupTestEnvironment(t, handler)
	t.Cleanup(cleanup)

	cmd := newSubListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	if err := runSubList(cmd, []string{"15"}, &subListOptions{state: "all", relation: "siblings"}); err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, buf.String())
	}
	return handler, buf.String()
}

// siblingNode builds one node of a GetSubIssues response in any repository.
func siblingNode(id string, number int, title, owner, repo string) map[string]interface{} {
	return map[string]interface{}{
		"id": id, "number": number, "title": title, "state": "OPEN",
		"url":        "https://github.com/" + owner + "/" + repo + "/issues/" + strconv.Itoa(number),
		"repository": map[string]interface{}{"name": repo, "owner": map[string]interface{}{"login": owner}},
	}
}

func TestSubList_SiblingsOfCrossRepoParentAreThatParentsChildren(t *testing.T) {
	handler, out := runCrossRepoSiblings(t,
		siblingNode("epic-20", 20, "Epic sibling", "other-org", "epics"),
	)

	reqs := handler.requestsFor("GetSubIssues")
	if len(reqs) != 1 {
		t.Fatalf("GetSubIssues requests = %d, want 1", len(reqs))
	}
	vars := reqs[0].Variables
	if vars["owner"] != "other-org" || vars["repo"] != "epics" || vars["number"] != float64(10) {
		t.Errorf("sibling lookup queried %v/%v#%v, want the parent other-org/epics#10", vars["owner"], vars["repo"], vars["number"])
	}
	if !strings.Contains(out, "other-org/epics#20 - Epic sibling") {
		t.Errorf("expected the parent's child in the sibling list:\n%s", out)
	}
}

func TestSubList_SiblingsExcludeOnlyTheCurrentIssue(t *testing.T) {
	// The parent's children include the current issue itself and an issue of
	// another repository that happens to share its number.
	_, out := runCrossRepoSiblings(t,
		siblingNode("issue-15", 15, "Child", "test-org", "test-repo"),
		siblingNode("epic-15", 15, "Same-number sibling", "other-org", "epics"),
	)

	if !strings.Contains(out, "other-org/epics#15 - Same-number sibling") {
		t.Errorf("expected the other repository's #15 to be kept as a sibling:\n%s", out)
	}
	if strings.Contains(out, "test-repo#15") || strings.Contains(out, "#15 - Child") {
		t.Errorf("the current issue must not be listed as its own sibling:\n%s", out)
	}
}

func TestSubListCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "list", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub list command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("list")) {
		t.Error("Expected help output to mention 'list'")
	}
}

func TestSubListCommand_RequiresParentArg(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "list"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when parent issue not provided")
	}
}

func TestSubListCommand_HasJSONFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "list"})
	if err != nil {
		t.Fatalf("sub list command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("json")
	if flag == nil {
		t.Fatal("Expected --json flag to exist")
	}
}

func TestSubRemoveCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub remove command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("remove")) {
		t.Error("Expected help output to mention 'remove'")
	}
}

func TestSubRemoveCommand_RequiresTwoArgs(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove", "123"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when only one argument provided")
	}
}

func TestSubRemoveCommand_RequiresParentAndChild(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when no arguments provided")
	}
}

// Cross-repository sub-issue tests

func TestSubCreateCommand_HasRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("repo")
	if flag == nil {
		t.Fatal("Expected --repo flag to exist")
	}

	// Verify short flag
	if flag.Shorthand != "R" {
		t.Errorf("Expected --repo shorthand to be 'R', got '%s'", flag.Shorthand)
	}
}

func TestSubCreateCommand_RepoFlagHelpText(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "create", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub create help failed: %v", err)
	}

	output := buf.String()
	// Verify cross-repo example is shown
	if !bytes.Contains([]byte(output), []byte("--repo owner/repo2")) {
		t.Error("Expected help to show cross-repo example with --repo flag")
	}
}

func TestSubAddCommand_HelpShowsCrossRepoExample(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub add help failed: %v", err)
	}

	output := buf.String()
	// Verify cross-repo format is documented
	if !bytes.Contains([]byte(output), []byte("owner/repo#")) {
		t.Error("Expected help to document owner/repo#number format for cross-repo")
	}
}

func TestSubAddCommand_HasRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "add"})
	if err != nil {
		t.Fatalf("sub add command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("repo")
	if flag == nil {
		t.Fatal("Expected --repo flag to exist")
	}

	// Verify short flag
	if flag.Shorthand != "R" {
		t.Errorf("Expected --repo shorthand to be 'R', got '%s'", flag.Shorthand)
	}
}

func TestSubAddCommand_AcceptsURLs(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub add help failed: %v", err)
	}

	output := buf.String()
	// Verify URL format is documented
	if !bytes.Contains([]byte(output), []byte("https://github.com/")) {
		t.Error("Expected help to document GitHub URL format")
	}
}

// Additional newSubAddCommand Flag Tests (IT-3.2)

// #945: sub add takes one parent and any number of children, as sub remove does.
func TestSubAddCommand_AcceptsMultipleChildren(t *testing.T) {
	subCmd, _, err := NewRootCommand().Find([]string{"sub", "add"})
	if err != nil {
		t.Fatalf("sub add command not found: %v", err)
	}
	if err := subCmd.Args(subCmd, []string{"1", "2", "3", "4"}); err != nil {
		t.Errorf("sub add should accept a parent and several children: %v", err)
	}
	if err := subCmd.Args(subCmd, []string{"1"}); err == nil {
		t.Error("sub add with only a parent should be rejected")
	}
}

func TestSubAddCommand_HelpShowsMultiChildUsage(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add", "--help"})
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("help failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "add <parent-issue> <child-issue>...") {
		t.Errorf("usage should show several children, got:\n%s", out)
	}
	if !strings.Contains(out, "gh pmu sub add 10 15 16 17") {
		t.Errorf("help should give a multi-child example, got:\n%s", out)
	}
}

func singleChildDuplicateHandler(parentOfChild int) *mockGraphQLHandler {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "Parent epic", 15: "Child task"}))
	handler.respondTo("AddSubIssue", map[string]interface{}{
		"errors": []interface{}{map[string]interface{}{"message": "Issue may not contain duplicate sub-issues"}},
	})
	handler.respondTo("GetParentIssue", parentIssueFixture(parentOfChild))
	return handler
}

func TestSubAdd_SingleChildAlreadyLinkedToThisParentExitsZero(t *testing.T) {
	handler := singleChildDuplicateHandler(10)

	out, err := runSubAddScenario(t, handler, "10", "15")

	if err != nil {
		t.Fatalf("already linked to this parent must exit 0, got: %v\n%s", err, out)
	}
	if !strings.Contains(out, "#15 is already a sub-issue of #10") {
		t.Errorf("expected the already-linked report, got:\n%s", out)
	}
}

func TestSubAdd_SingleChildOtherParentErrorUnchanged(t *testing.T) {
	handler := singleChildDuplicateHandler(99)

	_, err := runSubAddScenario(t, handler, "10", "15")

	if err == nil || err.Error() != "issue #15 is already a sub-issue (issues can only have one parent)" {
		t.Errorf("different parent must keep the pre-#945 error exactly, got: %v", err)
	}
}

func TestSubAddCommand_RepoFlagType(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "add"})
	if err != nil {
		t.Fatalf("sub add command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("repo")
	if flag == nil {
		t.Fatal("Expected --repo flag to exist")
	}

	// Verify it's a string flag
	if flag.Value.Type() != "string" {
		t.Errorf("Expected --repo to be string, got %s", flag.Value.Type())
	}
}

func TestSubAddCommand_RepoFlagInHelp(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "add", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub add --help failed: %v", err)
	}

	output := buf.String()
	// Verify --repo is documented
	if !strings.Contains(output, "--repo") {
		t.Error("Expected help to mention --repo flag")
	}
	// Verify shorthand is documented
	if !strings.Contains(output, "-R") {
		t.Error("Expected help to mention -R shorthand")
	}
	// Verify owner/repo format is mentioned
	if !strings.Contains(output, "owner/repo") {
		t.Error("Expected help to mention owner/repo format")
	}
}

// ============================================================================
// subCreateOptions Tests
// ============================================================================

func TestSubCreateOptions_Defaults(t *testing.T) {
	// Get the command to verify default values
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	// Check inherit-labels default (should be false - sub-issues should not inherit parent labels)
	inheritLabels := subCmd.Flags().Lookup("inherit-labels")
	if inheritLabels == nil {
		t.Fatal("Expected --inherit-labels flag to exist")
	}
	if inheritLabels.DefValue != "false" {
		t.Errorf("Expected --inherit-labels default to be 'false', got '%s'", inheritLabels.DefValue)
	}

	// Check inherit-assignees default (should be false)
	inheritAssign := subCmd.Flags().Lookup("inherit-assignees")
	if inheritAssign == nil {
		t.Fatal("Expected --inherit-assignees flag to exist")
	}
	if inheritAssign.DefValue != "false" {
		t.Errorf("Expected --inherit-assignees default to be 'false', got '%s'", inheritAssign.DefValue)
	}

	// Check inherit-milestone default (should be true)
	inheritMilestone := subCmd.Flags().Lookup("inherit-milestone")
	if inheritMilestone == nil {
		t.Fatal("Expected --inherit-milestone flag to exist")
	}
	if inheritMilestone.DefValue != "true" {
		t.Errorf("Expected --inherit-milestone default to be 'true', got '%s'", inheritMilestone.DefValue)
	}
}

// #867 finding 2: --inherit-assignees / --inherit-milestone were defined but
// never read, so parent assignees/milestone were never inherited despite the
// advertised (and default-true for milestone) behavior. These tests exercise the
// extracted resolution helpers that runSubCreate now wires in.

func TestResolveInheritedAssignees(t *testing.T) {
	parent := []api.Actor{{Login: "alice"}, {Login: "bob"}}

	tests := []struct {
		name        string
		explicit    []string
		inherit     bool
		isCrossRepo bool
		expected    []string
	}{
		{"inherit off keeps explicit only", []string{"carol"}, false, false, []string{"carol"}},
		{"inherit on merges parent", []string{"carol"}, true, false, []string{"carol", "alice", "bob"}},
		{"inherit on cross-repo skips parent", []string{"carol"}, true, true, []string{"carol"}},
		{"inherit on no explicit", nil, true, false, []string{"alice", "bob"}},
		{"dedupes overlap", []string{"alice"}, true, false, []string{"alice", "bob"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveInheritedAssignees(tt.explicit, parent, tt.inherit, tt.isCrossRepo)
			if len(got) != len(tt.expected) {
				t.Fatalf("resolveInheritedAssignees() = %v, want %v", got, tt.expected)
			}
			for i := range got {
				if got[i] != tt.expected[i] {
					t.Errorf("resolveInheritedAssignees()[%d] = %q, want %q", i, got[i], tt.expected[i])
				}
			}
		})
	}
}

func TestResolveInheritedMilestone(t *testing.T) {
	parent := &api.Milestone{Title: "Sprint 5"}

	tests := []struct {
		name        string
		explicit    string
		parent      *api.Milestone
		inherit     bool
		isCrossRepo bool
		expected    string
	}{
		{"explicit wins", "Sprint 9", parent, true, false, "Sprint 9"},
		{"inherit parent when empty", "", parent, true, false, "Sprint 5"},
		{"inherit off yields empty", "", parent, false, false, ""},
		{"cross-repo skips parent", "", parent, true, true, ""},
		{"nil parent yields empty", "", nil, true, false, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveInheritedMilestone(tt.explicit, tt.parent, tt.inherit, tt.isCrossRepo)
			if got != tt.expected {
				t.Errorf("resolveInheritedMilestone() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestSubRemoveBatchError(t *testing.T) {
	// #871 finding 5: batch `sub remove` previously returned nil on partial failure
	// (error only when successCount == 0), inconsistent with the single-child path.
	// Any failure must now yield a non-nil error.
	tests := []struct {
		name                 string
		success, fail, total int
		wantErr              bool
	}{
		{"all succeeded", 3, 0, 3, false},
		{"partial failure", 2, 1, 3, true},
		{"all failed", 0, 3, 3, true},
		{"none processed", 0, 0, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := subRemoveBatchError(tt.success, tt.fail, tt.total)
			if (err != nil) != tt.wantErr {
				t.Errorf("subRemoveBatchError(%d,%d,%d) err=%v, wantErr=%v", tt.success, tt.fail, tt.total, err, tt.wantErr)
			}
		})
	}
}

func TestSubCreateCommand_HasBodyFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("body")
	if flag == nil {
		t.Fatal("Expected --body flag to exist")
	}

	if flag.Shorthand != "b" {
		t.Errorf("Expected --body shorthand to be 'b', got '%s'", flag.Shorthand)
	}
}

func TestSubCreateCommand_HasBodyFileFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("body-file")
	if flag == nil {
		t.Fatal("Expected --body-file flag to exist")
	}

	if flag.Shorthand != "F" {
		t.Errorf("Expected --body-file shorthand to be 'F', got '%s'", flag.Shorthand)
	}
}

func TestSubCreate_BodyAndBodyFileMutualExclusivity(t *testing.T) {
	// Create temp config
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create temp body file
	tmpfile, err := os.CreateTemp("", "body-*.md")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	_, _ = tmpfile.WriteString("Body from file")
	_ = tmpfile.Close()
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"sub", "create",
		"--parent", "1",
		"--title", "Test",
		"--body", "inline body",
		"--body-file", tmpfile.Name(),
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err = cmd.Execute()

	if err == nil {
		t.Fatal("Expected error when using --body and --body-file together")
	}
	if !strings.Contains(err.Error(), "cannot use --body and --body-file together") {
		t.Errorf("Expected mutual exclusivity error, got: %v", err)
	}
}

func TestSubCreate_BodyFileNotFound(t *testing.T) {
	// Create temp config
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"sub", "create",
		"--parent", "1",
		"--title", "Test",
		"--body-file", "nonexistent-file-that-does-not-exist.md",
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()

	if err == nil {
		t.Fatal("Expected error when body file doesn't exist")
	}
	if !strings.Contains(err.Error(), "failed to read body file") {
		t.Errorf("Expected 'failed to read body file' error, got: %v", err)
	}
}

// ============================================================================
// outputSubListJSON Tests
// ============================================================================

func TestOutputSubListJSON_EmptyList(t *testing.T) {
	parent := &api.Issue{
		Number: 10,
		Title:  "Parent Issue",
	}
	subIssues := []api.SubIssue{}

	var buf bytes.Buffer
	err := outputSubListJSON(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	output := buf.Bytes()

	var result SubListJSONOutput
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	if result.Parent.Number != 10 {
		t.Errorf("Expected parent number 10, got %d", result.Parent.Number)
	}
	if result.Parent.Title != "Parent Issue" {
		t.Errorf("Expected parent title 'Parent Issue', got '%s'", result.Parent.Title)
	}
	if result.Summary.Total != 0 {
		t.Errorf("Expected total 0, got %d", result.Summary.Total)
	}
	if result.Summary.Open != 0 {
		t.Errorf("Expected open 0, got %d", result.Summary.Open)
	}
	if result.Summary.Closed != 0 {
		t.Errorf("Expected closed 0, got %d", result.Summary.Closed)
	}
	if len(result.SubIssues) != 0 {
		t.Errorf("Expected 0 sub-issues, got %d", len(result.SubIssues))
	}
}

func TestOutputSubListJSON_SummaryCounts(t *testing.T) {
	parent := &api.Issue{
		Number: 10,
		Title:  "Parent Issue",
	}
	subIssues := []api.SubIssue{
		{Number: 1, Title: "Open 1", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		{Number: 2, Title: "Open 2", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		{Number: 3, Title: "Closed 1", State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
	}

	var buf bytes.Buffer
	err := outputSubListJSON(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	output := buf.Bytes()

	var result SubListJSONOutput
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	// Verify summary counts match acceptance criteria
	if result.Summary.Total != 3 {
		t.Errorf("Expected total=3, got %d", result.Summary.Total)
	}
	if result.Summary.Open != 2 {
		t.Errorf("Expected open=2, got %d", result.Summary.Open)
	}
	if result.Summary.Closed != 1 {
		t.Errorf("Expected closed=1, got %d", result.Summary.Closed)
	}
}

func TestOutputSubListJSON_RepositoryField(t *testing.T) {
	parent := &api.Issue{
		Number: 10,
		Title:  "Parent Issue",
	}
	subIssues := []api.SubIssue{
		{
			Number:     1,
			Title:      "Sub in other repo",
			State:      "OPEN",
			URL:        "https://github.com/other/repo/issues/1",
			Repository: api.Repository{Owner: "other", Name: "repo"},
		},
		{
			Number:     2,
			Title:      "Sub with empty repo",
			State:      "OPEN",
			URL:        "https://github.com/owner/repo/issues/2",
			Repository: api.Repository{Owner: "", Name: ""},
		},
	}

	var buf bytes.Buffer
	err := outputSubListJSON(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	output := buf.Bytes()

	var result SubListJSONOutput
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	if len(result.SubIssues) != 2 {
		t.Fatalf("Expected 2 sub-issues, got %d", len(result.SubIssues))
	}

	// First sub-issue should have full repo
	if result.SubIssues[0].Repository != "other/repo" {
		t.Errorf("Expected repository 'other/repo', got '%s'", result.SubIssues[0].Repository)
	}

	// Second sub-issue with empty repo should have empty string
	if result.SubIssues[1].Repository != "" {
		t.Errorf("Expected empty repository, got '%s'", result.SubIssues[1].Repository)
	}
}

func TestOutputSubListJSON_AllFields(t *testing.T) {
	parent := &api.Issue{
		Number: 42,
		Title:  "Epic Issue",
	}
	subIssues := []api.SubIssue{
		{
			Number:     100,
			Title:      "Task One",
			State:      "OPEN",
			URL:        "https://github.com/owner/repo/issues/100",
			Repository: api.Repository{Owner: "owner", Name: "repo"},
		},
	}

	var buf bytes.Buffer
	err := outputSubListJSON(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	output := buf.Bytes()

	var result SubListJSONOutput
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	// Verify all fields are present
	sub := result.SubIssues[0]
	if sub.Number != 100 {
		t.Errorf("Expected number 100, got %d", sub.Number)
	}
	if sub.Title != "Task One" {
		t.Errorf("Expected title 'Task One', got '%s'", sub.Title)
	}
	if sub.State != "OPEN" {
		t.Errorf("Expected state 'OPEN', got '%s'", sub.State)
	}
	if sub.URL != "https://github.com/owner/repo/issues/100" {
		t.Errorf("Expected URL 'https://github.com/owner/repo/issues/100', got '%s'", sub.URL)
	}
	if sub.Repository != "owner/repo" {
		t.Errorf("Expected repository 'owner/repo', got '%s'", sub.Repository)
	}
}

// ============================================================================
// outputSubListTable Tests
// ============================================================================

func TestOutputSubListTable_EmptyList(t *testing.T) {
	parent := &api.Issue{
		Number: 10,
		Title:  "Parent Issue",
		Repository: api.Repository{
			Owner: "owner",
			Name:  "repo",
		},
	}
	subIssues := []api.SubIssue{}

	var buf bytes.Buffer
	err := outputSubListTable(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	if !strings.Contains(outputStr, "No sub-issues found") {
		t.Error("Expected 'No sub-issues found' message for empty list")
	}
}

func TestOutputSubListTable_SingleRepo(t *testing.T) {
	parent := &api.Issue{
		Number: 10,
		Title:  "Parent Issue",
		Repository: api.Repository{
			Owner: "owner",
			Name:  "repo",
		},
	}
	subIssues := []api.SubIssue{
		{Number: 1, Title: "Task 1", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		{Number: 2, Title: "Task 2", State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
	}

	var buf bytes.Buffer
	err := outputSubListTable(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	// Should show parent info
	if !strings.Contains(outputStr, "#10") {
		t.Error("Expected parent issue number in output")
	}
	if !strings.Contains(outputStr, "Parent Issue") {
		t.Error("Expected parent title in output")
	}

	// Should show sub-issues without repo prefix (same repo)
	if !strings.Contains(outputStr, "#1") {
		t.Error("Expected sub-issue #1 in output")
	}
	if !strings.Contains(outputStr, "#2") {
		t.Error("Expected sub-issue #2 in output")
	}

	// Should show progress
	if !strings.Contains(outputStr, "1/2 complete") {
		t.Error("Expected progress '1/2 complete' in output")
	}

	// Check state indicators
	if !strings.Contains(outputStr, "[ ]") {
		t.Error("Expected open indicator '[ ]' in output")
	}
	if !strings.Contains(outputStr, "[x]") {
		t.Error("Expected closed indicator '[x]' in output")
	}
}

func TestOutputSubListTable_CrossRepo(t *testing.T) {
	parent := &api.Issue{
		Number: 10,
		Title:  "Parent Issue",
		Repository: api.Repository{
			Owner: "owner",
			Name:  "repo",
		},
	}
	subIssues := []api.SubIssue{
		{Number: 1, Title: "Same repo task", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		{Number: 100, Title: "Cross repo task", State: "OPEN", Repository: api.Repository{Owner: "other", Name: "project"}},
	}

	var buf bytes.Buffer
	err := outputSubListTable(&buf, subIssues, parent)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	// Should show repo info for cross-repo sub-issues
	if !strings.Contains(outputStr, "other/project#100") {
		t.Error("Expected cross-repo sub-issue to show 'other/project#100'")
	}

	// Should also show repo for same-repo when there are cross-repo issues
	if !strings.Contains(outputStr, "owner/repo#1") {
		t.Error("Expected same-repo sub-issue to show 'owner/repo#1' when cross-repo exists")
	}
}

func TestOutputSubListTable_ProgressCalculation(t *testing.T) {
	parent := &api.Issue{
		Number:     10,
		Title:      "Parent Issue",
		Repository: api.Repository{Owner: "owner", Name: "repo"},
	}

	tests := []struct {
		name     string
		subs     []api.SubIssue
		expected string
	}{
		{
			name: "all open",
			subs: []api.SubIssue{
				{Number: 1, State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
				{Number: 2, State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
				{Number: 3, State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
			},
			expected: "0/3 complete",
		},
		{
			name: "all closed",
			subs: []api.SubIssue{
				{Number: 1, State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
				{Number: 2, State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
			},
			expected: "2/2 complete",
		},
		{
			name: "mixed",
			subs: []api.SubIssue{
				{Number: 1, State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
				{Number: 2, State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
				{Number: 3, State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
				{Number: 4, State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
			},
			expected: "2/4 complete",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := outputSubListTable(&buf, tt.subs, parent)

			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}

			outputStr := buf.String()

			if !strings.Contains(outputStr, tt.expected) {
				t.Errorf("Expected progress '%s' in output, got: %s", tt.expected, outputStr)
			}
		})
	}
}

// ============================================================================
// Additional Command Flag Tests
// ============================================================================

func TestSubCreateCommand_FlagShorthands(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	tests := []struct {
		flag      string
		shorthand string
	}{
		{"parent", "p"},
		{"title", "t"},
		{"body", "b"},
		{"repo", "R"},
		{"label", "l"},
		{"assignee", "a"},
		{"milestone", "m"},
	}

	for _, tt := range tests {
		t.Run(tt.flag, func(t *testing.T) {
			flag := subCmd.Flags().Lookup(tt.flag)
			if flag == nil {
				t.Fatalf("Expected --%s flag to exist", tt.flag)
			}
			if flag.Shorthand != tt.shorthand {
				t.Errorf("Expected --%s shorthand to be '%s', got '%s'", tt.flag, tt.shorthand, flag.Shorthand)
			}
		})
	}
}

func TestSubCreateCommand_HasProjectFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("project")
	if flag == nil {
		t.Fatal("Expected --project flag to exist")
	}
}

func TestSubCreateCommand_HasLabelFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("label")
	if flag == nil {
		t.Fatal("Expected --label flag to exist")
	}
	if flag.Shorthand != "l" {
		t.Errorf("Expected --label shorthand 'l', got '%s'", flag.Shorthand)
	}
}

func TestSubCreateCommand_HasAssigneeFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("assignee")
	if flag == nil {
		t.Fatal("Expected --assignee flag to exist")
	}
	if flag.Shorthand != "a" {
		t.Errorf("Expected --assignee shorthand 'a', got '%s'", flag.Shorthand)
	}
}

func TestSubCreateCommand_HasMilestoneFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "create"})
	if err != nil {
		t.Fatalf("sub create command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("milestone")
	if flag == nil {
		t.Fatal("Expected --milestone flag to exist")
	}
	if flag.Shorthand != "m" {
		t.Errorf("Expected --milestone shorthand 'm', got '%s'", flag.Shorthand)
	}
}

// ============================================================================
// Sub List Command Enhancement Tests (#118-120, #124)
// ============================================================================

func TestSubListCommand_HasStateFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "list"})
	if err != nil {
		t.Fatalf("sub list command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("state")
	if flag == nil {
		t.Fatal("Expected --state flag to exist")
	}
	if flag.Shorthand != "s" {
		t.Errorf("Expected --state shorthand 's', got '%s'", flag.Shorthand)
	}
	if flag.DefValue != "all" {
		t.Errorf("Expected --state default 'all', got '%s'", flag.DefValue)
	}
}

func TestSubListCommand_HasLimitFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "list"})
	if err != nil {
		t.Fatalf("sub list command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("limit")
	if flag == nil {
		t.Fatal("Expected --limit flag to exist")
	}
	if flag.Shorthand != "n" {
		t.Errorf("Expected --limit shorthand 'n', got '%s'", flag.Shorthand)
	}
	if flag.DefValue != "0" {
		t.Errorf("Expected --limit default '0', got '%s'", flag.DefValue)
	}
}

func TestSubListCommand_HasRelationFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "list"})
	if err != nil {
		t.Fatalf("sub list command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("relation")
	if flag == nil {
		t.Fatal("Expected --relation flag to exist")
	}
	if flag.DefValue != "children" {
		t.Errorf("Expected --relation default 'children', got '%s'", flag.DefValue)
	}
}

func TestSubListCommand_HelpDocumentsNewFlags(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "list", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub list help failed: %v", err)
	}

	output := buf.String()

	// Check that new flags are documented
	tests := []string{
		"-s, --state",
		"-n, --limit",
		"--relation",
		"open",
		"closed",
		"parent",
		"siblings",
	}

	for _, expected := range tests {
		if !strings.Contains(output, expected) {
			t.Errorf("Expected help to contain '%s'", expected)
		}
	}
}

func TestSubListCommand_HasRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "list"})
	if err != nil {
		t.Fatalf("sub list command not found: %v", err)
	}

	flag := subCmd.Flags().Lookup("repo")
	if flag == nil {
		t.Fatal("Expected --repo flag to exist")
	}

	// Verify short flag
	if flag.Shorthand != "R" {
		t.Errorf("Expected --repo shorthand to be 'R', got '%s'", flag.Shorthand)
	}

	// Verify it's a string flag
	if flag.Value.Type() != "string" {
		t.Errorf("Expected --repo to be string, got %s", flag.Value.Type())
	}
}

func TestSubListCommand_RepoFlagInHelp(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "list", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub list --help failed: %v", err)
	}

	output := buf.String()

	// Verify --repo is documented
	if !strings.Contains(output, "--repo") {
		t.Error("Expected help to mention --repo flag")
	}
	// Verify shorthand is documented
	if !strings.Contains(output, "-R") {
		t.Error("Expected help to mention -R shorthand")
	}
	// Verify owner/repo format is mentioned
	if !strings.Contains(output, "owner/repo") {
		t.Error("Expected help to mention owner/repo format")
	}
}

// ============================================================================
// filterSubIssuesByState Tests
// ============================================================================

func TestFilterSubIssuesByState_All(t *testing.T) {
	subIssues := []api.SubIssue{
		{Number: 1, State: "OPEN"},
		{Number: 2, State: "CLOSED"},
		{Number: 3, State: "OPEN"},
	}

	filtered := filterSubIssuesByState(subIssues, "all")
	if len(filtered) != 3 {
		t.Errorf("Expected 3 results for 'all', got %d", len(filtered))
	}
}

func TestFilterSubIssuesByState_Open(t *testing.T) {
	subIssues := []api.SubIssue{
		{Number: 1, State: "OPEN"},
		{Number: 2, State: "CLOSED"},
		{Number: 3, State: "OPEN"},
	}

	filtered := filterSubIssuesByState(subIssues, "open")
	if len(filtered) != 2 {
		t.Errorf("Expected 2 results for 'open', got %d", len(filtered))
	}

	for _, sub := range filtered {
		if sub.State != "OPEN" {
			t.Errorf("Expected all filtered issues to be OPEN, got %s", sub.State)
		}
	}
}

func TestFilterSubIssuesByState_Closed(t *testing.T) {
	subIssues := []api.SubIssue{
		{Number: 1, State: "OPEN"},
		{Number: 2, State: "CLOSED"},
		{Number: 3, State: "OPEN"},
		{Number: 4, State: "CLOSED"},
	}

	filtered := filterSubIssuesByState(subIssues, "closed")
	if len(filtered) != 2 {
		t.Errorf("Expected 2 results for 'closed', got %d", len(filtered))
	}

	for _, sub := range filtered {
		if sub.State != "CLOSED" {
			t.Errorf("Expected all filtered issues to be CLOSED, got %s", sub.State)
		}
	}
}

func TestFilterSubIssuesByState_Empty(t *testing.T) {
	subIssues := []api.SubIssue{}

	filtered := filterSubIssuesByState(subIssues, "open")
	if len(filtered) != 0 {
		t.Errorf("Expected 0 results for empty input, got %d", len(filtered))
	}
}

// ============================================================================
// outputSubListJSONExtended Tests
// ============================================================================

func TestOutputSubListJSONExtended_ChildrenOnly(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number: 10,
			Title:  "Test Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/10",
		},
		Children: []api.SubIssue{
			{Number: 1, Title: "Child 1", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
			{Number: 2, Title: "Child 2", State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		},
		Summary: SubListSummary{Total: 2, Open: 1, Closed: 1},
	}

	var buf bytes.Buffer
	err := outputSubListJSONExtended(&buf, result, "children")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var jsonResult SubListJSONExtended
	if err := json.Unmarshal(buf.Bytes(), &jsonResult); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	if jsonResult.Issue.Number != 10 {
		t.Errorf("Expected issue number 10, got %d", jsonResult.Issue.Number)
	}
	if len(jsonResult.Children) != 2 {
		t.Errorf("Expected 2 children, got %d", len(jsonResult.Children))
	}
	if jsonResult.Parent != nil {
		t.Error("Expected no parent in output")
	}
	if jsonResult.Summary.Total != 2 {
		t.Errorf("Expected total 2, got %d", jsonResult.Summary.Total)
	}
	if jsonResult.Summary.Open != 1 {
		t.Errorf("Expected open 1, got %d", jsonResult.Summary.Open)
	}
	if jsonResult.Summary.Closed != 1 {
		t.Errorf("Expected closed 1, got %d", jsonResult.Summary.Closed)
	}
}

func TestOutputSubListJSONExtended_WithParent(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number: 10,
			Title:  "Test Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/10",
		},
		Parent: &api.Issue{
			Number: 5,
			Title:  "Parent Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/5",
		},
	}

	var buf bytes.Buffer
	err := outputSubListJSONExtended(&buf, result, "parent")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var jsonResult SubListJSONExtended
	if err := json.Unmarshal(buf.Bytes(), &jsonResult); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	if jsonResult.Parent == nil {
		t.Fatal("Expected parent in output")
	}
	if jsonResult.Parent.Number != 5 {
		t.Errorf("Expected parent number 5, got %d", jsonResult.Parent.Number)
	}
	if jsonResult.Parent.Title != "Parent Issue" {
		t.Errorf("Expected parent title 'Parent Issue', got '%s'", jsonResult.Parent.Title)
	}
}

func TestOutputSubListJSONExtended_WithSiblings(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number: 10,
			Title:  "Test Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/10",
		},
		Parent: &api.Issue{
			Number: 5,
			Title:  "Parent Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/5",
		},
		Siblings: []api.SubIssue{
			{Number: 11, Title: "Sibling 1", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
			{Number: 12, Title: "Sibling 2", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		},
	}

	var buf bytes.Buffer
	err := outputSubListJSONExtended(&buf, result, "siblings")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var jsonResult SubListJSONExtended
	if err := json.Unmarshal(buf.Bytes(), &jsonResult); err != nil {
		t.Fatalf("Failed to parse JSON output: %v", err)
	}

	if len(jsonResult.Siblings) != 2 {
		t.Errorf("Expected 2 siblings, got %d", len(jsonResult.Siblings))
	}
}

// countedSubClient answers sub list for issue #10, which has parent #1 and
// the sub-issues in subs.
type countedSubClient struct{ subs []api.SubIssue }

func (c countedSubClient) GetIssue(owner, repo string, number int) (*api.Issue, error) {
	return &api.Issue{ID: "I10", Number: number, Title: "Epic", State: "OPEN"}, nil
}

func (c countedSubClient) GetSubIssues(owner, repo string, number int) ([]api.SubIssue, error) {
	return c.subs, nil
}

func (c countedSubClient) GetParentIssue(owner, repo string, number int) (*api.Issue, error) {
	return &api.Issue{ID: "I1", Number: 1, Title: "Root", State: "OPEN"}, nil
}

// runCountedSubList runs sub list on an issue with two open and three closed
// sub-issues.
func runCountedSubList(t *testing.T, opts subListOptions) string {
	t.Helper()
	client := countedSubClient{subs: []api.SubIssue{
		{ID: "I11", Number: 11, Title: "one", State: "OPEN"},
		{ID: "I12", Number: 12, Title: "two", State: "CLOSED"},
		{ID: "I13", Number: 13, Title: "three", State: "CLOSED"},
		{ID: "I14", Number: 14, Title: "four", State: "OPEN"},
		{ID: "I15", Number: 15, Title: "five", State: "CLOSED"},
	}}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}
	cmd := newSubListCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := runSubListWithDeps(cmd, []string{"10"}, &opts, cfg, func() (subListClient, error) { return client, nil })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return out.String()
}

// #1150: --limit and --state choose the sub-issues shown, not the ones counted.
func TestSubList_CountsAreTheParentsUnderLimitAndState(t *testing.T) {
	tests := []struct {
		name  string
		opts  subListOptions
		shown int
	}{
		{"unfiltered", subListOptions{state: "all"}, 5},
		{"limit", subListOptions{state: "all", limit: 1}, 1},
		{"state open", subListOptions{state: "open"}, 2},
		{"state closed", subListOptions{state: "closed"}, 3},
		{"state and limit", subListOptions{state: "open", limit: 1}, 1},
	}
	for _, tt := range tests {
		for _, relation := range []string{"children", "all"} {
			t.Run(tt.name+"/"+relation, func(t *testing.T) {
				opts := tt.opts
				opts.relation = relation

				table := runCountedSubList(t, opts)
				opts.json = true
				var got SubListJSONExtended
				if err := json.Unmarshal([]byte(runCountedSubList(t, opts)), &got); err != nil {
					t.Fatalf("failed to parse JSON: %v", err)
				}

				if !strings.Contains(table, "Progress: 3/5 complete") {
					t.Errorf("expected progress over all 5 sub-issues, got:\n%s", table)
				}
				if want := (SubListSummary{Total: 5, Open: 2, Closed: 3}); got.Summary != want {
					t.Errorf("summary = %+v, want %+v", got.Summary, want)
				}
				if len(got.Children) != tt.shown {
					t.Errorf("expected %d sub-issues shown, got %d", tt.shown, len(got.Children))
				}
			})
		}
	}
}

// #1150: a parent whose sub-issues --state all hides still has them.
func TestSubList_StateHidingEverySubIssueKeepsTheProgress(t *testing.T) {
	client := countedSubClient{subs: []api.SubIssue{
		{ID: "I12", Number: 12, Title: "two", State: "CLOSED"},
		{ID: "I13", Number: 13, Title: "three", State: "CLOSED"},
	}}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}
	cmd := newSubListCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := runSubListWithDeps(cmd, []string{"10"}, &subListOptions{relation: "children", state: "open"}, cfg,
		func() (subListClient, error) { return client, nil })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if want := "Children:\n  No matching sub-issues.\n\nProgress: 2/2 complete\n"; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q in output, got:\n%s", want, out.String())
	}
}

// ============================================================================
// outputSubListTableExtended Tests
// ============================================================================

func TestOutputSubListTableExtended_ChildrenOnly(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number: 10,
			Title:  "Test Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/10",
			Repository: api.Repository{
				Owner: "owner",
				Name:  "repo",
			},
		},
		Children: []api.SubIssue{
			{Number: 1, Title: "Child 1", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
			{Number: 2, Title: "Child 2", State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		},
		Summary: SubListSummary{Total: 2, Open: 1, Closed: 1},
	}

	var buf bytes.Buffer
	err := outputSubListTableExtended(&buf, result, "children")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	// Should show issue info
	if !strings.Contains(outputStr, "#10") {
		t.Error("Expected issue number in output")
	}

	// Should show children section
	if !strings.Contains(outputStr, "Children:") {
		t.Error("Expected 'Children:' section in output")
	}

	// Should show progress
	if !strings.Contains(outputStr, "1/2 complete") {
		t.Error("Expected progress '1/2 complete' in output")
	}

	// Should NOT show parent or siblings sections
	if strings.Contains(outputStr, "Parent:") {
		t.Error("Unexpected 'Parent:' section in output")
	}
	if strings.Contains(outputStr, "Siblings:") {
		t.Error("Unexpected 'Siblings:' section in output")
	}
}

func TestOutputSubListTableExtended_ParentRelation(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number: 10,
			Title:  "Test Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/10",
		},
		Parent: &api.Issue{
			Number: 5,
			Title:  "Parent Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/5",
		},
	}

	var buf bytes.Buffer
	err := outputSubListTableExtended(&buf, result, "parent")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	// Should show parent section
	if !strings.Contains(outputStr, "Parent:") {
		t.Error("Expected 'Parent:' section in output")
	}
	if !strings.Contains(outputStr, "#5") {
		t.Error("Expected parent number #5 in output")
	}
	if !strings.Contains(outputStr, "Parent Issue") {
		t.Error("Expected parent title in output")
	}
}

func TestOutputSubListTableExtended_AllRelations(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number:     10,
			Title:      "Test Issue",
			State:      "OPEN",
			URL:        "https://github.com/owner/repo/issues/10",
			Repository: api.Repository{Owner: "owner", Name: "repo"},
		},
		Parent: &api.Issue{
			Number: 5,
			Title:  "Parent Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/5",
		},
		Children: []api.SubIssue{
			{Number: 20, Title: "Child 1", State: "OPEN", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		},
		Siblings: []api.SubIssue{
			{Number: 11, Title: "Sibling 1", State: "CLOSED", Repository: api.Repository{Owner: "owner", Name: "repo"}},
		},
	}

	var buf bytes.Buffer
	err := outputSubListTableExtended(&buf, result, "all")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	// Should show all sections
	if !strings.Contains(outputStr, "Parent:") {
		t.Error("Expected 'Parent:' section in output")
	}
	if !strings.Contains(outputStr, "Children:") {
		t.Error("Expected 'Children:' section in output")
	}
	if !strings.Contains(outputStr, "Siblings:") {
		t.Error("Expected 'Siblings:' section in output")
	}
}

func TestOutputSubListTableExtended_NoParent(t *testing.T) {
	result := SubListResult{
		Issue: &api.Issue{
			Number: 10,
			Title:  "Test Issue",
			State:  "OPEN",
			URL:    "https://github.com/owner/repo/issues/10",
		},
		Parent: nil, // No parent
	}

	var buf bytes.Buffer
	err := outputSubListTableExtended(&buf, result, "siblings")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	outputStr := buf.String()

	// Should indicate no parent
	if !strings.Contains(outputStr, "No parent issue") {
		t.Error("Expected 'No parent issue' message in output")
	}
}

// ============================================================================
// Sub Remove Command Enhancement Tests (#121-122)
// ============================================================================

func TestSubRemoveCommand_RejectsForceAsUnknownFlag(t *testing.T) {
	for _, flagArg := range []string{"--force", "-f"} {
		t.Run(flagArg, func(t *testing.T) {
			cmd := NewRootCommand()
			cmd.SetArgs([]string{"sub", "remove", "10", "15", flagArg})

			buf := new(bytes.Buffer)
			cmd.SetOut(buf)
			cmd.SetErr(buf)

			err := cmd.Execute()
			if err == nil {
				t.Fatalf("Expected sub remove %s to be rejected, got no error", flagArg)
			}
			if !strings.Contains(err.Error(), "unknown") {
				t.Errorf("Expected unknown flag error for %s, got: %v", flagArg, err)
			}
		})
	}
}

func TestSubRemoveCommand_AcceptsMultipleChildren(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "remove"})
	if err != nil {
		t.Fatalf("sub remove command not found: %v", err)
	}

	// Check that Args allows minimum of 2 arguments (parent + at least one child)
	// The command should accept more than 2 args
	argsFunc := subCmd.Args
	if argsFunc == nil {
		t.Fatal("Expected Args function to be set")
	}

	// Test that 2 args is valid
	err = argsFunc(subCmd, []string{"10", "15"})
	if err != nil {
		t.Errorf("Expected 2 args to be valid, got error: %v", err)
	}

	// Test that 3 args is valid (parent + 2 children)
	err = argsFunc(subCmd, []string{"10", "15", "16"})
	if err != nil {
		t.Errorf("Expected 3 args to be valid, got error: %v", err)
	}

	// Test that 5 args is valid (parent + 4 children)
	err = argsFunc(subCmd, []string{"10", "15", "16", "17", "18"})
	if err != nil {
		t.Errorf("Expected 5 args to be valid, got error: %v", err)
	}

	// Test that 1 arg is invalid
	err = argsFunc(subCmd, []string{"10"})
	if err == nil {
		t.Error("Expected 1 arg to be invalid")
	}

	// Test that 0 args is invalid
	err = argsFunc(subCmd, []string{})
	if err == nil {
		t.Error("Expected 0 args to be invalid")
	}
}

func TestSubRemoveCommand_HelpDocumentsBatchRemoval(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub remove help failed: %v", err)
	}

	output := buf.String()

	// Check that help mentions multiple children
	if !strings.Contains(output, "child-issue>...") {
		t.Error("Expected help to show <child-issue>... indicating multiple args")
	}

	// Check that help shows batch example
	if !strings.Contains(output, "15 16 17") {
		t.Error("Expected help to show batch removal example with multiple issues")
	}

}

func TestSubRemoveCommand_UsageDescription(t *testing.T) {
	cmd := NewRootCommand()
	subCmd, _, err := cmd.Find([]string{"sub", "remove"})
	if err != nil {
		t.Fatalf("sub remove command not found: %v", err)
	}

	// Check that the short description mentions links (plural)
	if !strings.Contains(subCmd.Short, "links") {
		t.Error("Expected short description to mention 'links' (plural)")
	}

	// Check that the long description mentions batch operation
	if !strings.Contains(subCmd.Long, "Multiple") || !strings.Contains(subCmd.Long, "batch") {
		t.Error("Expected long description to mention batch operation")
	}
}

// Additional newSubRemoveCommand Flag Tests (IT-3.3)

func TestSubRemoveCommand_HelpOmitsForceFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub remove --help failed: %v", err)
	}

	output := buf.String()
	if strings.Contains(output, "--force") {
		t.Errorf("Expected sub remove help not to list --force, got:\n%s", output)
	}
	if strings.Contains(output, "confirmation prompts") {
		t.Errorf("Expected sub remove help not to mention confirmation prompts, got:\n%s", output)
	}
}

func TestSubRemoveCommand_HelpShowsHashPrefix(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub remove --help failed: %v", err)
	}

	output := buf.String()
	// Verify # prefix examples are shown
	if !strings.Contains(output, "#10") || !strings.Contains(output, "#15") {
		t.Error("Expected help to show # prefix examples")
	}
}

func TestSubRemoveCommand_HelpShowsCrossRepoExample(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"sub", "remove", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("sub remove --help failed: %v", err)
	}

	output := buf.String()
	// Verify owner/repo# format is shown
	if !strings.Contains(output, "owner/repo#") {
		t.Error("Expected help to show owner/repo#number format")
	}
}

// ============================================================================
// Terminal control character stripping (#1101)
// ============================================================================

// hostileSubListResult holds hostileText in every title sub list can print, each
// behind its own marker. One sub-issue of each list is in another repository, so
// both line formats are printed.
func hostileSubListResult() SubListResult {
	here := api.Repository{Owner: "owner", Name: "repo"}
	there := api.Repository{Owner: "owner", Name: "other"}
	return SubListResult{
		Issue:  &api.Issue{Number: 10, Title: "issue-" + hostileText, State: "OPEN", Repository: here},
		Parent: &api.Issue{Number: 5, Title: "parent-" + hostileText, State: "OPEN", Repository: here},
		Children: []api.SubIssue{
			{Number: 20, Title: "child-" + hostileText, State: "OPEN"},
			{Number: 21, Title: "crosschild-" + hostileText, State: "CLOSED", Repository: there},
		},
		Siblings: []api.SubIssue{
			{Number: 11, Title: "sibling-" + hostileText, State: "OPEN"},
			{Number: 12, Title: "crosssibling-" + hostileText, State: "CLOSED", Repository: there},
		},
	}
}

func TestOutputSubListTableExtended_StripsControlCharactersFromTitles(t *testing.T) {
	children := []string{"child-", "crosschild-"}
	siblings := []string{"sibling-", "crosssibling-"}
	tests := []struct {
		relation string // "children" is what sub list shows without --relation
		markers  []string
	}{
		{"children", append([]string{"issue-"}, children...)},
		{"parent", []string{"issue-", "parent-"}},
		{"siblings", append([]string{"issue-"}, siblings...)},
		{"all", append(append([]string{"issue-", "parent-"}, children...), siblings...)},
	}

	for _, tt := range tests {
		t.Run(tt.relation, func(t *testing.T) {
			var buf bytes.Buffer
			if err := outputSubListTableExtended(&buf, hostileSubListResult(), tt.relation); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			output := buf.String()

			assertNoControlChars(t, output)
			for _, marker := range tt.markers {
				if !strings.Contains(output, marker+strippedHostileText) {
					t.Errorf("%s title is missing from the output: %q", marker, output)
				}
			}
		})
	}
}

func TestOutputSubListTable_StripsControlCharactersFromTitles(t *testing.T) {
	result := hostileSubListResult()

	var buf bytes.Buffer
	if err := outputSubListTable(&buf, result.Children, result.Parent); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	output := buf.String()

	assertNoControlChars(t, output)
	for _, marker := range []string{"parent-", "child-", "crosschild-"} {
		if !strings.Contains(output, marker+strippedHostileText) {
			t.Errorf("%s title is missing from the output: %q", marker, output)
		}
	}
}

// jsonHostileText holds ESC, OSC, C1, DEL and carriage return characters. It
// leaves out the bare C1 byte of hostileText, which JSON cannot carry.
const jsonHostileText = "a\x1b[31m\x1b]0;t\x07\u009b2J\x7f\rb"

func TestOutputSubListJSONExtended_LeavesControlCharactersInTitles(t *testing.T) {
	result := SubListResult{
		Issue:    &api.Issue{Number: 10, Title: "issue-" + jsonHostileText},
		Parent:   &api.Issue{Number: 5, Title: "parent-" + jsonHostileText},
		Children: []api.SubIssue{{Number: 20, Title: "child-" + jsonHostileText}},
		Siblings: []api.SubIssue{{Number: 11, Title: "sibling-" + jsonHostileText}},
	}

	var buf bytes.Buffer
	if err := outputSubListJSONExtended(&buf, result, "all"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got SubListJSONExtended
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if got.Parent == nil || len(got.Children) != 1 || len(got.Siblings) != 1 {
		t.Fatalf("expected a parent, a child and a sibling: %s", buf.String())
	}
	titles := map[string]string{
		"issue-":   got.Issue.Title,
		"parent-":  got.Parent.Title,
		"child-":   got.Children[0].Title,
		"sibling-": got.Siblings[0].Title,
	}
	for marker, title := range titles {
		if want := marker + jsonHostileText; title != want {
			t.Errorf("--json should keep the title as is, got %q, want %q", title, want)
		}
	}
}

// #1106: sub add and sub remove print titles other users can write, so their
// control characters must not reach the terminal.

// hostileSubTitles answers GetIssue with a parent (#10) and two children whose
// titles hold control characters, each behind its own marker.
func hostileSubTitles() func(graphQLRequest) interface{} {
	return issueByNumberFixture(map[int]string{
		10: "P10 " + hostileTitle,
		15: "C15 " + hostileTitle,
		16: "C16 " + hostileTitle,
	})
}

// rawResponseTransport relabels responses so go-gh does not sanitize them.
// go-gh rewrites C0 and C1 controls, though not DEL, in a response whose content
// type is JSON; without this a title would reach the command already rewritten,
// and only its DEL would test the command's own stripping.
type rawResponseTransport struct{ next http.RoundTripper }

func (t rawResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err == nil {
		resp.Header.Set("Content-Type", "text/plain")
	}
	return resp, err
}

// setupRawTitleEnvironment is setupTestEnvironment with titles delivered to the
// command exactly as the handler answers them.
func setupRawTitleEnvironment(t *testing.T, handler *mockGraphQLHandler) {
	t.Helper()
	_, cleanup := setupTestEnvironment(t, handler)
	t.Cleanup(cleanup)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	api.SetTestTransport(rawResponseTransport{&redirectTransport{server: server}})
}

func runSubAddWithRawTitles(t *testing.T, handler *mockGraphQLHandler, args ...string) (string, error) {
	t.Helper()
	setupRawTitleEnvironment(t, handler)
	cmd := newSubAddCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := runSubAdd(cmd, args, &subAddOptions{})
	return buf.String(), err
}

func assertStrippedOutput(t *testing.T, out string, wants ...string) {
	t.Helper()
	assertNoControlChars(t, out)
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output: %q", want, out)
		}
	}
}

func TestSubAdd_SingleChildStripsControlCharsFromTitles(t *testing.T) {
	cases := []struct {
		name  string
		child string
		wants []string
	}{
		{"same repo", "15", []string{
			"Parent: P10 " + hostileTitleStripped + "\n",
			"Child:  C15 " + hostileTitleStripped + "\n",
		}},
		{"cross repo", "other-org/elsewhere#15", []string{
			"Parent: P10 " + hostileTitleStripped + " (",
			"Child:  C15 " + hostileTitleStripped + " (other-org/elsewhere)",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := newMockGraphQLHandler()
			handler.respondToFunc("GetIssue", hostileSubTitles())
			handler.respondTo("AddSubIssue", gqlData(map[string]interface{}{
				"addSubIssue": map[string]interface{}{
					"issue":    map[string]interface{}{"id": "issue-10"},
					"subIssue": map[string]interface{}{"id": "issue-15"},
				},
			}))

			out, err := runSubAddWithRawTitles(t, handler, "10", tc.child)

			if err != nil {
				t.Fatalf("unexpected error: %v\n%q", err, out)
			}
			assertStrippedOutput(t, out, tc.wants...)
		})
	}
}

func TestSubAdd_MultiChildStripsControlCharsFromTitles(t *testing.T) {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", hostileSubTitles())
	handler.respondTo("BatchAddSubIssues", batchSubIssueResponse(nil, 2))

	out, err := runSubAddWithRawTitles(t, handler, "10", "15", "16")

	if err != nil {
		t.Fatalf("unexpected error: %v\n%q", err, out)
	}
	assertStrippedOutput(t, out,
		"parent #10: P10 "+hostileTitleStripped+"\n",
		"#15: C15 "+hostileTitleStripped+"\n",
		"#16: C16 "+hostileTitleStripped+"\n",
	)
}

func TestSubRemove_StripsControlCharsFromTitles(t *testing.T) {
	cases := []struct {
		name     string
		children []string
		wants    []string
	}{
		{"one child", []string{"15"}, []string{
			"Former parent: P10 " + hostileTitleStripped + "\n",
		}},
		{"several children", []string{"15", "16"}, []string{
			"parent #10: P10 " + hostileTitleStripped + "\n",
			"#15: C15 " + hostileTitleStripped + "\n",
			"#16: C16 " + hostileTitleStripped + "\n",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := newMockGraphQLHandler()
			handler.respondToFunc("GetIssue", hostileSubTitles())
			handler.respondTo("RemoveSubIssue", gqlData(map[string]interface{}{
				"removeSubIssue": map[string]interface{}{
					"issue":    map[string]interface{}{"id": "issue-10"},
					"subIssue": map[string]interface{}{"id": "issue-15"},
				},
			}))
			setupRawTitleEnvironment(t, handler)
			cmd := newSubRemoveCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			err := runSubRemove(cmd, append([]string{"10"}, tc.children...), &subRemoveOptions{})

			if err != nil {
				t.Fatalf("unexpected error: %v\n%q", err, buf.String())
			}
			assertStrippedOutput(t, buf.String(), tc.wants...)
		})
	}
}

// #1111: sub create prints titles and a project title other users can write.

// hostileSubCreateHandler answers sub create's calls with a hostile parent
// title, new issue title and project title, each behind its own marker.
func hostileSubCreateHandler() *mockGraphQLHandler {
	handler := newMockGraphQLHandler()
	handler.respondToFunc("GetIssue", issueByNumberFixture(map[int]string{10: "P10 " + hostileTitle}))
	handler.respondTo("GetUserProject", userProjectFixture("proj-x", "Board "+hostileTitle))
	handler.respondTo("GetRepositoryID", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{"id": "repo-node-1"},
	}))
	handler.respondTo("CreateIssue", gqlData(map[string]interface{}{
		"createIssue": map[string]interface{}{
			"issue": map[string]interface{}{
				"id": "issue-node-new", "number": 21, "title": "C21 " + hostileTitle, "body": "", "state": "OPEN",
				"url": "https://github.com/test-org/test-repo/issues/21",
			},
		},
	}))
	return handler
}

func runSubCreateWithRawTitles(t *testing.T, handler *mockGraphQLHandler, opts *subCreateOptions) (string, error) {
	t.Helper()
	setupRawTitleEnvironment(t, handler)
	cmd := newSubCreateCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	err := runSubCreate(cmd, opts)
	return buf.String(), err
}

func TestSubCreate_StripsControlCharsFromTitles(t *testing.T) {
	handler := hostileSubCreateHandler()
	handler.respondTo("AddSubIssue", gqlData(map[string]interface{}{
		"addSubIssue": map[string]interface{}{
			"issue":    map[string]interface{}{"id": "issue-10"},
			"subIssue": map[string]interface{}{"id": "issue-node-new"},
		},
	}))

	out, err := runSubCreateWithRawTitles(t, handler, &subCreateOptions{parent: "10", title: "Child"})

	if err != nil {
		t.Fatalf("unexpected error: %v\n%q", err, out)
	}
	assertStrippedOutput(t, out,
		"  Title:  C21 "+hostileTitleStripped+"\n",
		"  Parent: P10 "+hostileTitleStripped+"\n")
}

func TestSubCreate_LinkFailureStripsControlCharsFromTitle(t *testing.T) {
	handler := hostileSubCreateHandler()
	handler.respondTo("AddSubIssue", map[string]interface{}{
		"errors": []interface{}{map[string]interface{}{"message": "refused"}},
	})

	out, err := runSubCreateWithRawTitles(t, handler, &subCreateOptions{parent: "10", title: "Child"})

	if err == nil {
		t.Fatalf("expected the link failure to be returned: %q", out)
	}
	assertStrippedOutput(t, out, "Created issue #21: C21 "+hostileTitleStripped+"\n")
}

func TestSubCreate_DryRunStripsControlCharsFromParentAndProjectTitles(t *testing.T) {
	out, err := runSubCreateWithRawTitles(t, hostileSubCreateHandler(),
		&subCreateOptions{parent: "10", title: "Child", project: "5", dryRun: true})

	if err != nil {
		t.Fatalf("unexpected error: %v\n%q", err, out)
	}
	assertStrippedOutput(t, out,
		"#10: P10 "+hostileTitleStripped+"\n",
		"  Project:    Board "+hostileTitleStripped+" (")
}

// #1153: sub create reported values it had not checked or set.

// subCreateReportedHandler answers a sub create under parent #10, which has
// milestone "v1" and label "bug". The repository has the one open milestone
// "v1" (#3), and the created issue carries createdMilestone; when that is empty
// its milestone is null, as GitHub answers for an issue without one.
func subCreateReportedHandler(createdMilestone string) *mockGraphQLHandler {
	handler := newMockGraphQLHandler()
	handler.respondTo("GetIssue", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{
			"issue": map[string]interface{}{
				"id": "parent-node", "number": 10, "title": "Parent epic", "state": "OPEN",
				"url":       "https://github.com/test-org/test-repo/issues/10",
				"author":    map[string]interface{}{"login": "someone"},
				"assignees": map[string]interface{}{"nodes": []interface{}{}},
				"labels":    map[string]interface{}{"nodes": []interface{}{map[string]interface{}{"name": "bug"}}},
				"milestone": map[string]interface{}{"title": "v1"},
			},
		},
	}))
	handler.respondTo("GetRepositoryID", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{"id": "repo-node-1"},
	}))
	handler.respondTo("GetMilestones", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{"milestones": map[string]interface{}{
			"nodes":    []interface{}{map[string]interface{}{"id": "milestone-node", "title": "v1", "number": 3}},
			"pageInfo": map[string]interface{}{"hasNextPage": false, "endCursor": ""},
		}},
	}))
	created := map[string]interface{}{
		"id": "issue-node-new", "number": 21, "title": "Child", "body": "", "state": "OPEN",
		"url": "https://github.com/test-org/test-repo/issues/21",
	}
	created["milestone"] = nil
	if createdMilestone != "" {
		created["milestone"] = map[string]interface{}{"title": createdMilestone}
	}
	handler.respondTo("CreateIssue", gqlData(map[string]interface{}{
		"createIssue": map[string]interface{}{"issue": created},
	}))
	handler.respondTo("AddSubIssue", gqlData(map[string]interface{}{
		"addSubIssue": map[string]interface{}{
			"issue":    map[string]interface{}{"id": "parent-node"},
			"subIssue": map[string]interface{}{"id": "issue-node-new"},
		},
	}))
	return handler
}

// runSubCreateScenario runs the sub create command against handler and returns
// what it wrote to its writers.
func runSubCreateScenario(t *testing.T, handler *mockGraphQLHandler, args ...string) (string, error) {
	t.Helper()
	_, cleanup := setupTestEnvironment(t, handler)
	t.Cleanup(cleanup)

	cmd := newSubCreateCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(append([]string{"--parent", "10", "--title", "Child"}, args...))
	err := cmd.Execute()
	return buf.String(), err
}

func TestSubCreate_ConfirmationOmitsUnknownMilestone(t *testing.T) {
	handler := subCreateReportedHandler("")

	out, err := runSubCreateScenario(t, handler, "--milestone", "no-such-milestone")

	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if strings.Contains(out, "Milestone:") {
		t.Errorf("no milestone was set, so the confirmation must report none, got:\n%s", out)
	}
}

func TestSubCreate_ConfirmationPrintsTheMilestoneThatWasSet(t *testing.T) {
	handler := subCreateReportedHandler("v1")

	out, err := runSubCreateScenario(t, handler, "--milestone", "3")

	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if !strings.Contains(out, "  Milestone: v1\n") {
		t.Errorf("expected the confirmation to name the milestone set, got:\n%s", out)
	}
}

// --dry-run looks up neither labels nor the milestone, so an unknown one is
// accepted and its help must not say they are resolved.
func TestSubCreate_DryRunHelpDoesNotClaimToCheckLabelsOrMilestone(t *testing.T) {
	handler := subCreateReportedHandler("")

	out, err := runSubCreateScenario(t, handler, "--dry-run",
		"--label", "not-a-standard-label", "--milestone", "no-such-milestone")

	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	for _, lookup := range []string{"GetLabelIDs", "GetMilestones"} {
		if n := len(handler.requestsFor(lookup)); n != 0 {
			t.Errorf("dry run sent %d %s; its help says labels and milestone are not checked", n, lookup)
		}
	}
	usage := newSubCreateCommand().Flags().Lookup("dry-run").Usage
	resolved, unchecked, found := strings.Cut(usage, ";")
	if !found || strings.TrimSpace(unchecked) != "labels and milestone are not checked" {
		t.Errorf("--dry-run help must say labels and milestone are not checked, got: %q", usage)
	}
	for _, claim := range []string{"label", "milestone"} {
		if strings.Contains(resolved, claim) {
			t.Errorf("--dry-run help claims to resolve the %s: %q", claim, usage)
		}
	}
}

// GitHub names are case-insensitive, so --repo naming the parent's repository in
// another case is that repository, not another one.
func TestSubCreate_RepoDifferingOnlyInCaseStillInherits(t *testing.T) {
	handler := subCreateReportedHandler("v1")
	handler.respondTo("GetLabelIDs", gqlData(map[string]interface{}{
		"repository": map[string]interface{}{
			"l0": map[string]interface{}{"id": "label-task"},
			"l1": map[string]interface{}{"id": "label-bug"},
		},
	}))

	out, err := runSubCreateScenario(t, handler,
		"--repo", "Test-Org/Test-Repo", "--label", "task", "--inherit-labels")

	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	requests := handler.requestsFor("CreateIssue")
	if len(requests) != 1 {
		t.Fatalf("want one CreateIssue, got %d; ops: %v", len(requests), handler.operationNames())
	}
	input, _ := requests[0].Variables["input"].(map[string]interface{})
	if got := input["milestoneId"]; got != "milestone-node" {
		t.Errorf("parent milestone not inherited: milestoneId = %v", got)
	}
	if lookups := handler.requestsFor("GetLabelIDs"); len(lookups) != 1 ||
		lookups[0].Variables["l0"] != "task" || lookups[0].Variables["l1"] != "bug" {
		t.Errorf("want one lookup of the labels task and bug, got: %v", lookups)
	}
	if got := fmt.Sprint(input["labelIds"]); got != "[label-task label-bug]" {
		t.Errorf("want the requested and inherited labels, got labelIds = %s", got)
	}
	if strings.Contains(out, "cross-repo") {
		t.Errorf("the parent's own repository was reported as another one:\n%s", out)
	}
}

// The issue exists once created, so a failed link is a partial success: a
// plain error invites a retry that creates a duplicate. --project is not
// attempted after it, so it is named too.
func TestSubCreate_LinkFailureIsPartialSuccessNamingTheStepsNotDone(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		steps []string
	}{
		{"link only", nil, []string{"link as sub-issue of #10"}},
		{"with --project", []string{"--project", "5"},
			[]string{"link as sub-issue of #10", "add to project 5 (not attempted)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := subCreateReportedHandler("")
			handler.respondTo("AddSubIssue", map[string]interface{}{
				"errors": []interface{}{map[string]interface{}{"message": "link refused"}},
			})

			out, err := runSubCreateScenario(t, handler, tc.args...)

			var partial *api.PartialSuccessError
			if !errors.As(err, &partial) {
				t.Fatalf("expected a *api.PartialSuccessError, got %T: %v\n%s", err, err, out)
			}
			if !slices.Equal(partial.Steps, tc.steps) {
				t.Errorf("steps not done = %q, want %q", partial.Steps, tc.steps)
			}
			for _, want := range []string{"sub-issue #21", "https://github.com/test-org/test-repo/issues/21", "link refused"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error should contain %q, got: %v", want, err)
				}
			}
		})
	}
}

// runSubListJSONMembers runs sub list --json and returns the members of the
// document, each as it was written.
func runSubListJSONMembers(t *testing.T, opts subListOptions, client subListClient) map[string]json.RawMessage {
	t.Helper()
	opts.json = true
	cfg := &config.Config{Repositories: []string{"owner/repo"}}
	cmd := newSubListCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)

	err := runSubListWithDeps(cmd, []string{"10"}, &opts, cfg, func() (subListClient, error) { return client, nil })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &members); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	return members
}

// #1149: under --relation siblings the summary counts every sibling, whatever
// --state and --limit show, and not the issue itself.
func TestSubList_JSONSummaryCountsSiblings(t *testing.T) {
	// Issue #10 is I10, one of its parent's sub-issues.
	client := countedSubClient{subs: []api.SubIssue{
		{ID: "I10", Number: 10, Title: "itself", State: "OPEN"},
		{ID: "I11", Number: 11, Title: "one", State: "OPEN"},
		{ID: "I12", Number: 12, Title: "two", State: "CLOSED"},
		{ID: "I13", Number: 13, Title: "three", State: "CLOSED"},
	}}
	tests := map[string]subListOptions{
		"unfiltered": {relation: "siblings", state: "all"},
		"limit":      {relation: "siblings", state: "all", limit: 1},
		"state":      {relation: "siblings", state: "open"},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			members := runSubListJSONMembers(t, opts, client)

			var got SubListSummary
			if err := json.Unmarshal(members["summary"], &got); err != nil {
				t.Fatalf("invalid summary: %v", err)
			}
			if want := (SubListSummary{Total: 3, Open: 1, Closed: 2}); got != want {
				t.Errorf("summary = %+v, want %+v", got, want)
			}
		})
	}
}

// #1149: children and siblings are there, as arrays, under every relation.
func TestSubList_JSONAlwaysHasChildrenAndSiblingsArrays(t *testing.T) {
	for _, relation := range []string{"children", "parent", "siblings", "all"} {
		t.Run(relation, func(t *testing.T) {
			members := runSubListJSONMembers(t, subListOptions{relation: relation, state: "all"}, countedSubClient{})

			for _, key := range []string{"children", "siblings"} {
				if string(members[key]) != "[]" {
					t.Errorf("%s = %q, want []", key, members[key])
				}
			}
		})
	}
}

// #1149: with children listed, the summary stays theirs.
func TestSubList_JSONSummaryUnderAllCountsChildren(t *testing.T) {
	// The mock answers for the issue and for its parent alike, so there are two
	// children and, leaving out the issue itself, one sibling.
	client := countedSubClient{subs: []api.SubIssue{
		{ID: "I10", Number: 10, Title: "itself", State: "OPEN"},
		{ID: "I12", Number: 12, Title: "two", State: "CLOSED"},
	}}

	members := runSubListJSONMembers(t, subListOptions{relation: "all", state: "all"}, client)

	var got SubListSummary
	if err := json.Unmarshal(members["summary"], &got); err != nil {
		t.Fatalf("invalid summary: %v", err)
	}
	if want := (SubListSummary{Total: 2, Open: 1, Closed: 1}); got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
}

// unreadableChildrenClient is countedSubClient with sub-issues that cannot be
// read.
type unreadableChildrenClient struct{ countedSubClient }

func (unreadableChildrenClient) GetSubIssues(owner, repo string, number int) ([]api.SubIssue, error) {
	return nil, errors.New("boom")
}

// #1149: --relation parent lists no children, and the summary counts them all
// the same.
func TestSubList_JSONSummaryUnderParentCountsChildren(t *testing.T) {
	client := countedSubClient{subs: []api.SubIssue{
		{ID: "I11", Number: 11, Title: "one", State: "OPEN"},
		{ID: "I12", Number: 12, Title: "two", State: "CLOSED"},
		{ID: "I13", Number: 13, Title: "three", State: "CLOSED"},
	}}

	members := runSubListJSONMembers(t, subListOptions{relation: "parent", state: "open", limit: 1}, client)

	var got SubListSummary
	if err := json.Unmarshal(members["summary"], &got); err != nil {
		t.Fatalf("invalid summary: %v", err)
	}
	if want := (SubListSummary{Total: 3, Open: 1, Closed: 2}); got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
	if string(members["children"]) != "[]" {
		t.Errorf("children = %s, want [] under --relation parent", members["children"])
	}
}

// #1149: children that cannot be read are an error under --relation parent too,
// not a count of 0. The table shows no count there, so it does not read them.
func TestSubList_UnreadableChildrenUnderParent(t *testing.T) {
	cfg := &config.Config{Repositories: []string{"owner/repo"}}
	run := func(asJSON bool) (string, error) {
		cmd := newSubListCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		opts := &subListOptions{relation: "parent", state: "all", json: asJSON}
		err := runSubListWithDeps(cmd, []string{"10"}, opts, cfg,
			func() (subListClient, error) { return unreadableChildrenClient{}, nil })
		return out.String(), err
	}

	out, err := run(true)
	if err == nil || !strings.Contains(err.Error(), "failed to get sub-issues: boom") {
		t.Errorf("--json error = %v, want the failed sub-issue read", err)
	}
	if out != "" {
		t.Errorf("expected no document after a failed read, got %q", out)
	}

	out, err = run(false)
	if err != nil || !strings.Contains(out, "#1 - Root") {
		t.Errorf("table = %q, error = %v, want the parent shown", out, err)
	}
}
