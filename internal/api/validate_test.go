package api

import (
	"errors"
	"strings"
	"testing"

	graphql "github.com/cli/shurcooL-graphql"
)

func TestValidateOwner_Valid(t *testing.T) {
	valid := []string{
		"a",
		"A",
		"octocat",
		"Rubrical-Works",
		"user123",
		"a-b-c",
		strings.Repeat("a", 39),
	}
	for _, v := range valid {
		if err := validateOwner(v); err != nil {
			t.Errorf("validateOwner(%q) unexpected error: %v", v, err)
		}
	}
}

func TestValidateOwner_Invalid(t *testing.T) {
	invalid := []string{
		"",
		"-leading",
		"trailing-",
		"has space",
		"has.dot",
		"has/slash",
		`has\backslash`,
		`has"quote`,
		strings.Repeat("a", 40),
		"a\u0000b",
	}
	for _, v := range invalid {
		if err := validateOwner(v); err == nil {
			t.Errorf("validateOwner(%q) expected error, got nil", v)
		}
	}
}

// #1194: the API layer takes every user login as an owner, so a repository or
// project owned by an Enterprise Managed Users account is not refused.
func TestValidateOwner_AcceptsEMUOwner(t *testing.T) {
	valid := []string{
		"mona-cat_octo",
		"octo_admin",
		"2abvd19d_admin",
		strings.Repeat("a", 30) + "_abcdefgh",
	}
	for _, v := range valid {
		if err := validateOwner(v); err != nil {
			t.Errorf("validateOwner(%q) unexpected error: %v", v, err)
		}
		if err := validateOwnerRepo(v, "repo"); err != nil {
			t.Errorf("validateOwnerRepo(%q) unexpected error: %v", v, err)
		}
	}
}

// The suffix does not loosen what else an owner may hold: a malformed suffix, a
// login over 39 characters and GraphQL-breaking characters stay rejected.
func TestValidateOwner_RejectsMalformedEMUOwner(t *testing.T) {
	invalid := []string{
		"_octo",
		"mona_",
		"mona__octo",
		"mona_cat_octo",
		"mona-_octo",
		"mona_ab",
		"mona_abcdefghi",
		"mona_oc-to",
		"mona_octo\n",
		`mona_octo"`,
		`mona\_octo`,
		"mona_octo) { __schema",
		strings.Repeat("a", 31) + "_abcdefgh",
	}
	for _, v := range invalid {
		err := validateOwner(v)
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("validateOwner(%q) = %v, want an invalid input error", v, err)
			continue
		}
		if !strings.Contains(err.Error(), "owner contains invalid characters") {
			t.Errorf("validateOwner(%q) expected an invalid-characters error, got: %v", v, err)
		}
	}
}

// #1194: GetRepositoryID sends the request for an Enterprise Managed Users owner.
func TestGetRepositoryID_SendsRequestForEMUOwner(t *testing.T) {
	var sent interface{}
	client := NewClientWithGraphQL(&queryMockClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			sent = variables["owner"]
			return nil
		},
	})

	if _, err := client.GetRepositoryID("mona-cat_octo", "repo"); err != nil {
		t.Fatalf("GetRepositoryID unexpected error: %v", err)
	}
	if want := graphql.String("mona-cat_octo"); sent != want {
		t.Errorf("owner variable = %#v, want %q", sent, want)
	}
}

// #1194: the project views query calls validateOwner directly, without a repo.
func TestGetProjectViewsPage_SendsRequestForEMUOwner(t *testing.T) {
	var sent interface{}
	client := NewClientWithGraphQL(&queryMockClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			sent = variables["owner"]
			return nil
		},
	})

	// The mock fills nothing in, so the answer reads as "owner not found"; only
	// a refusal by the validator is a failure here.
	if _, _, err := client.getProjectViewsPage("mona-cat_octo", 1, nil); errors.Is(err, ErrInvalidInput) {
		t.Fatalf("getProjectViewsPage refused the owner: %v", err)
	}
	if want := graphql.String("mona-cat_octo"); sent != want {
		t.Errorf("owner variable = %#v, want %q", sent, want)
	}
}

// Enterprise Managed Users logins carry an underscore and the enterprise's
// shortcode after the IdP username ("mona-cat_octo"), and the setup user is
// SHORT-CODE_admin ("octo_admin", "2abvd19d_admin") — the examples GitHub's
// documentation gives (#1042).
func TestValidateLogin_AcceptsEMULogin(t *testing.T) {
	valid := []string{
		"mona-cat_octo",
		"octo_admin",
		"2abvd19d_admin",
		"a_abc",
		"octocat",
		"a",
		strings.Repeat("a", 39),
		strings.Repeat("a", 30) + "_abcdefgh",
	}
	for _, v := range valid {
		if err := validateLogin(v); err != nil {
			t.Errorf("validateLogin(%q) unexpected error: %v", v, err)
		}
	}
}

// The underscore is admitted only as the separator before one alphanumeric
// suffix of three to eight characters; everything else stays rejected so the
// value cannot add a search qualifier.
func TestValidateLogin_RejectsInvalidCharacters(t *testing.T) {
	invalid := []string{
		"alice is:closed",
		"alice\tlabel:x",
		"-alice",
		"alice-",
		`a"b`,
		"_octo",
		"alice_",
		"alice_ab",
		"alice_abcdefghi",
		"alice-_octo",
		"alice_oc-to",
		"alice_octo_admin",
		"alice__octo",
		"alice_octo\n",
	}
	for _, v := range invalid {
		err := validateLogin(v)
		if err == nil {
			t.Errorf("validateLogin(%q) expected error, got nil", v)
			continue
		}
		if !strings.Contains(err.Error(), "contains invalid characters") {
			t.Errorf("validateLogin(%q) expected an invalid-characters error, got: %v", v, err)
		}
	}
}

// An empty login is reported as empty, not as carrying invalid characters:
// there is no character to point at (#1042).
func TestValidateLogin_RejectsEmptyLoginWithEmptyMessage(t *testing.T) {
	err := validateLogin("")
	if err == nil {
		t.Fatal(`validateLogin("") expected error, got nil`)
	}
	if !strings.Contains(err.Error(), "cannot be empty") {
		t.Errorf(`validateLogin("") expected an empty-value error, got: %v`, err)
	}
	if strings.Contains(err.Error(), "invalid characters") {
		t.Errorf(`validateLogin("") must not report invalid characters, got: %v`, err)
	}
}

// A login, suffix included, is at most 39 characters.
func TestValidateLogin_RejectsOverLongLogin(t *testing.T) {
	for _, v := range []string{strings.Repeat("a", 40), strings.Repeat("a", 31) + "_abcdefgh"} {
		err := validateLogin(v)
		if err == nil {
			t.Errorf("validateLogin(%q) expected error, got nil", v)
			continue
		}
		if !strings.Contains(err.Error(), "exceeds 39 characters") {
			t.Errorf("validateLogin(%q) expected a length error, got: %v", v, err)
		}
	}
}

func TestValidateRepo_Valid(t *testing.T) {
	valid := []string{
		"a",
		"gh-pmu",
		"repo.with.dots",
		"repo_with_underscores",
		"Mixed-Case_1.0",
		".github",
		strings.Repeat("a", 100),
	}
	for _, v := range valid {
		if err := validateRepo(v); err != nil {
			t.Errorf("validateRepo(%q) unexpected error: %v", v, err)
		}
	}
}

func TestValidateRepo_Invalid(t *testing.T) {
	invalid := []string{
		"",
		"has space",
		"has/slash",
		`has\backslash`,
		`has"quote`,
		strings.Repeat("a", 101),
		"tab\there",
		// Path segments, not repository names (#1175).
		".",
		"..",
	}
	for _, v := range invalid {
		if err := validateRepo(v); err == nil {
			t.Errorf("validateRepo(%q) expected error, got nil", v)
		}
	}
}

// #1175: an owner can be an Enterprise Managed Users account, whose login holds
// an underscore.
func TestValidateOwnerRepo_AcceptsEMUOwner(t *testing.T) {
	for _, owner := range []string{"mona-cat_octo", "octo_admin", "octocat"} {
		if err := ValidateOwnerRepo(owner, "repo"); err != nil {
			t.Errorf("ValidateOwnerRepo(%q) unexpected error: %v", owner, err)
		}
	}
}

func TestValidateOwnerRepo_Invalid(t *testing.T) {
	tests := []struct{ owner, repo string }{
		{"", "repo"},
		{"_octo", "repo"},
		{"mona_", "repo"},
		{"mona__octo", "repo"},
		{"mona_cat_octo", "repo"},
		{"mona-_octo", "repo"},
		{"mona_ab", "repo"},
		{"mona_abcdefghi", "repo"},
		{"mona_oc-to", "repo"},
		{strings.Repeat("a", 40), "repo"},
		{strings.Repeat("a", 35) + "_octo", "repo"},
		{"mona?x=1", "repo"},
		{"..", "repo"},
		{"mona_octo", ".."},
	}
	for _, tt := range tests {
		if err := ValidateOwnerRepo(tt.owner, tt.repo); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ValidateOwnerRepo(%q, %q) = %v, want an invalid input error", tt.owner, tt.repo, err)
		}
	}
}

func TestValidateLabelName_Valid(t *testing.T) {
	valid := []string{
		"bug",
		"help wanted",
		"good first issue",
		"priority:high",
		"v1.0",
		"area/backend",
		"P0",
	}
	for _, v := range valid {
		if err := validateLabelName(v); err != nil {
			t.Errorf("validateLabelName(%q) unexpected error: %v", v, err)
		}
	}
}

func TestValidateLabelName_Invalid(t *testing.T) {
	invalid := []string{
		"",
		"has\nnewline",
		"has\rcarriage",
		"has\ttab",
		`has"doublequote`,
		`has\backslash`,
		"has\u0000null",
		strings.Repeat("x", 51),
	}
	for _, v := range invalid {
		if err := validateLabelName(v); err == nil {
			t.Errorf("validateLabelName(%q) expected error, got nil", v)
		}
	}
}

func TestValidateNodeID_Valid(t *testing.T) {
	valid := []string{
		"MDU6SXNzdWUxMjM=",
		"I_kwDOA123",
		"PVTI_lADOA1234567890",
		"abcABC012_-=",
	}
	for _, v := range valid {
		if err := validateNodeID(v); err != nil {
			t.Errorf("validateNodeID(%q) unexpected error: %v", v, err)
		}
	}
}

func TestValidateNodeID_Invalid(t *testing.T) {
	invalid := []string{
		"",
		"has space",
		`has"quote`,
		`has\backslash`,
		"has\nnewline",
	}
	for _, v := range invalid {
		if err := validateNodeID(v); err == nil {
			t.Errorf("validateNodeID(%q) expected error, got nil", v)
		}
	}
}

// End-to-end: a label name containing characters that would be dangerous in
// a quoted GraphQL string is rejected at the validator boundary before
// reaching the raw-query builder. The Client has no rawGQL client configured —
// if validation did not fire first, the call would fail with "raw GraphQL
// client not initialized" instead of the validator's "unsafe character" message.
func TestGetLabelIDs_RejectsDangerousLabel(t *testing.T) {
	c := &Client{}
	_, err := c.getLabelIDs("octocat", "gh-pmu", []string{`evil"}) { } injected(x: "`})
	if err == nil {
		t.Fatal("getLabelIDs expected error for dangerous label, got nil")
	}
	if !strings.Contains(err.Error(), "unsafe character") {
		t.Errorf("expected validator error mentioning 'unsafe character', got: %v", err)
	}
}

func TestGetLabelIDs_RejectsInvalidOwner(t *testing.T) {
	c := &Client{}
	_, err := c.getLabelIDs(`bad"owner`, "gh-pmu", []string{"bug"})
	if err == nil {
		t.Fatal("getLabelIDs expected error for invalid owner, got nil")
	}
	if !strings.Contains(err.Error(), "owner contains invalid characters") {
		t.Errorf("expected validator error mentioning owner, got: %v", err)
	}
}

// A label with a colon (e.g., `priority:high`) is a common valid GitHub label
// and must pass the validator — the round-trip proves we do not over-reject.
func TestGetLabelIDs_AllowsColonInLabel(t *testing.T) {
	if err := validateLabelName("priority:high"); err != nil {
		t.Errorf("label with colon should be accepted, got: %v", err)
	}
	if err := validateLabelName("area/backend"); err != nil {
		t.Errorf("label with slash should be accepted, got: %v", err)
	}
	if err := validateLabelName("good first issue"); err != nil {
		t.Errorf("label with spaces should be accepted, got: %v", err)
	}
}

// #1029: every validator's error matches ErrInvalidInput, so a caller can tell
// rejected input from a failed request, and keeps the message it had.
func TestValidators_ErrorsMatchErrInvalidInput(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		message string
	}{
		{"owner empty", validateOwner(""), "owner cannot be empty"},
		{"owner invalid", validateOwner("has space"), `owner contains invalid characters: "has space"`},
		{"repo empty", validateRepo(""), "repo cannot be empty"},
		{"repo invalid", validateRepo("has space"), `repo contains invalid characters: "has space"`},
		{"owner/repo", validateOwnerRepo("ok", "has/slash"), `repo contains invalid characters: "has/slash"`},
		{"login empty", validateLogin(""), "assignee cannot be empty"},
		{"login invalid", validateLogin("-x"), `assignee contains invalid characters: "-x"`},
		{"login too long", validateLogin(strings.Repeat("a", 40)), "assignee exceeds 39 characters"},
		{"label empty", validateLabelName(""), "label name cannot be empty"},
		{"label too long", validateLabelName(strings.Repeat("a", 51)), "label name exceeds 50 characters"},
		{"label control character", validateLabelName("a\x01b"), "label name contains control character"},
		{"label unsafe character", validateLabelName(`a"b`), "label name contains unsafe character"},
		{"label list", validateLabelNames([]string{"ok", ""}), "labels[1]: label name cannot be empty"},
		{"node ID empty", validateNodeID(""), "node ID cannot be empty"},
		{"node ID invalid", validateNodeID("has space"), `node ID contains invalid characters: "has space"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.err == nil {
				t.Fatal("expected a validation error, got nil")
			}
			if !errors.Is(tt.err, ErrInvalidInput) {
				t.Errorf("errors.Is(err, ErrInvalidInput) = false for %q", tt.err)
			}
			if !strings.Contains(tt.err.Error(), tt.message) {
				t.Errorf("error = %q, want it to contain %q", tt.err, tt.message)
			}
		})
	}
}

// #1029: SearchRepositoryIssues validates before any request and wraps a
// label error with its index; the sentinel is matched through that wrapping.
func TestSearchRepositoryIssues_ValidationErrorsMatchErrInvalidInput(t *testing.T) {
	c := &Client{}
	tests := []struct {
		name        string
		owner, repo string
		filters     SearchFilters
	}{
		{"owner", "bad owner", "repo", SearchFilters{}},
		{"repo", "owner", "bad/repo", SearchFilters{}},
		{"label", "owner", "repo", SearchFilters{Labels: []string{"a\x01b"}}},
		{"assignee", "owner", "repo", SearchFilters{Assignee: "-x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.SearchRepositoryIssues(tt.owner, tt.repo, tt.filters, 0)
			if !errors.Is(err, ErrInvalidInput) {
				t.Errorf("errors.Is(err, ErrInvalidInput) = false for %v", err)
			}
		})
	}
}

// A request failure is not rejected input.
func TestErrInvalidInput_DoesNotMatchOtherErrors(t *testing.T) {
	if errors.Is(ErrNotFound, ErrInvalidInput) {
		t.Error("ErrNotFound matched ErrInvalidInput")
	}
}
