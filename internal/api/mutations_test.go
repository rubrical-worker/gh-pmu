package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	graphql "github.com/cli/shurcooL-graphql"
)

func TestResolveLabelIDs_LookupErrorPropagates(t *testing.T) {
	// #872 finding 3: a label-lookup failure must propagate, not be swallowed into
	// an empty map that then misrejects an existing custom label as "not standard".
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	client.rawGQL = &mockRawGraphQL{err: errors.New("batch label lookup network error")}

	_, err := client.resolveLabelIDs("owner", "repo", []string{"custom-existing-label"})
	if err == nil {
		t.Fatal("expected the lookup error to propagate, got nil")
	}
	if strings.Contains(err.Error(), "is not a standard label") {
		t.Errorf("expected a propagated lookup error, got misleading standard-label rejection: %v", err)
	}
	if !strings.Contains(err.Error(), "look up") {
		t.Errorf("expected the propagated lookup error, got: %v", err)
	}
}

// TestGetLabelIDs_GraphQLErrorsReturnError guards #968: an HTTP 200 response
// carrying GraphQL errors and null repository data must be an error, not an
// empty map — an empty map reads as "every label absent", so resolveLabelIDs
// would reject custom labels as non-standard and re-create existing ones.
func TestGetLabelIDs_GraphQLErrorsReturnError(t *testing.T) {
	client := &Client{rawGQL: &mockRawGraphQL{
		response: []byte(`{"data":{"repository":null},"errors":[{"message":"x"}]}`),
	}}

	ids, err := client.getLabelIDs("owner", "repo", []string{"bug", "custom-existing-label"})
	if err == nil {
		t.Fatalf("expected an error for a response carrying GraphQL errors, got nil and %v", ids)
	}
	if ids != nil {
		t.Errorf("expected no label map alongside the error, got %v", ids)
	}
	if !strings.Contains(err.Error(), "x") {
		t.Errorf("expected the GraphQL error message in the error, got: %v", err)
	}
}

// An alias-scoped error (one label's lookup failing) is still an error: reading
// it as "absent" would make resolveLabelIDs re-create a label that exists (#968).
func TestGetLabelIDs_AliasScopedGraphQLErrorReturnsError(t *testing.T) {
	client := &Client{rawGQL: &mockRawGraphQL{
		response: []byte(`{"data":{"repository":{"l0":{"id":"LA_1"},"l1":null}},"errors":[{"message":"label lookup failed","path":["repository","l1"]}]}`),
	}}

	if _, err := client.getLabelIDs("owner", "repo", []string{"bug", "enhancement"}); err == nil {
		t.Fatal("expected an error for an alias-scoped GraphQL error, got nil")
	}
}

// TestGetLabelIDs_PassesLabelNamesAsVariables guards #968: label names travel
// as GraphQL variables, never interpolated into the query text, so GraphQL
// receives them as values rather than Go-escaped string literals.
func TestGetLabelIDs_PassesLabelNamesAsVariables(t *testing.T) {
	raw := &mockRawGraphQL{
		response: []byte(`{"data":{"repository":{"l0":{"id":"LA_1"},"l1":{"id":"LA_2"}}}}`),
	}
	client := &Client{rawGQL: raw}

	ids, err := client.getLabelIDs("octo-org", "gh-pmu", []string{"bug", "priority:high"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ids["bug"] != "LA_1" || ids["priority:high"] != "LA_2" {
		t.Errorf("expected both labels resolved from their aliases, got %v", ids)
	}

	var body struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(raw.lastQuery), &body); err != nil {
		t.Fatalf("expected a JSON request body carrying query and variables, got %q: %v", raw.lastQuery, err)
	}
	want := map[string]string{"owner": "octo-org", "repo": "gh-pmu", "l0": "bug", "l1": "priority:high"}
	if !reflect.DeepEqual(body.Variables, want) {
		t.Errorf("variables = %v, want %v", body.Variables, want)
	}
	for _, literal := range []string{"octo-org", "gh-pmu", "bug", "priority:high"} {
		if strings.Contains(body.Query, literal) {
			t.Errorf("query text interpolates %q instead of passing it as a variable: %s", literal, body.Query)
		}
	}
	for _, decl := range []string{"$owner: String!", "$repo: String!", "$l0: String!", "$l1: String!"} {
		if !strings.Contains(body.Query, decl) {
			t.Errorf("query does not declare %s: %s", decl, body.Query)
		}
	}
}

func TestCreateIssueWithOptions_AssigneeLookupFailureAborts(t *testing.T) {
	// Reverses #872 finding 4 (#895). That finding made a failed assignee lookup
	// warn with its reason rather than drop silently, and let creation proceed.
	// Visibility improved, but the outcome stayed wrong in a way exit code 0 hid:
	// the caller got a successfully-created issue missing the assignee it asked
	// for. Resolution happens before the createIssue mutation, so failing here
	// creates nothing — no partial state to reconcile, which addresses #872's
	// underlying concern more completely than the warning did.
	var mutateCalled bool
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				v.FieldByName("Repository").FieldByName("ID").SetString("repo-123")
				return nil
			}
			if name == "GetUserID" {
				return errors.New("user lookup failed")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			mutateCalled = true
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	_, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, []string{"ghost"}, "")

	if err == nil {
		t.Fatal("expected creation to abort when an assignee cannot be resolved, got nil error")
	}
	if !strings.Contains(err.Error(), "ghost") {
		t.Errorf("error must name the unresolvable assignee, got: %v", err)
	}
	if mutateCalled {
		t.Error("createIssue must not be sent when an assignee cannot be resolved")
	}
}

// ============================================================================
// Mock GraphQL Client for Testing
// ============================================================================

// mockGraphQLClient implements GraphQLClient interface for testing
type mockGraphQLClient struct {
	queryFunc  func(name string, query interface{}, variables map[string]interface{}) error
	mutateFunc func(name string, mutation interface{}, variables map[string]interface{}) error
}

func (m *mockGraphQLClient) Query(name string, query interface{}, variables map[string]interface{}) error {
	if m.queryFunc != nil {
		return m.queryFunc(name, query, variables)
	}
	return nil
}

func (m *mockGraphQLClient) Mutate(name string, mutation interface{}, variables map[string]interface{}) error {
	if m.mutateFunc != nil {
		return m.mutateFunc(name, mutation, variables)
	}
	return nil
}

// createMockWithField creates a mock that returns a project with a specific field type
func createMockWithField(fieldName, fieldType string, options []FieldOption) *mockGraphQLClient {
	return &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetProjectFields" {
				// Use reflection to populate the query response
				v := reflect.ValueOf(query).Elem()
				node := v.FieldByName("Node")
				projectV2 := node.FieldByName("ProjectV2")
				fields := projectV2.FieldByName("Fields")
				nodes := fields.FieldByName("Nodes")

				// Create a new slice with one element
				nodeType := nodes.Type().Elem()
				newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
				newNode := reflect.New(nodeType).Elem()

				// Set the typename
				if fieldType == "SINGLE_SELECT" {
					newNode.FieldByName("TypeName").SetString("ProjectV2SingleSelectField")
					singleSelect := newNode.FieldByName("ProjectV2SingleSelectField")
					singleSelect.FieldByName("ID").SetString("field-123")
					singleSelect.FieldByName("Name").SetString(fieldName)
					singleSelect.FieldByName("DataType").SetString(fieldType)

					// Set options
					if len(options) > 0 {
						optionsField := singleSelect.FieldByName("Options")
						optType := optionsField.Type().Elem()
						optSlice := reflect.MakeSlice(optionsField.Type(), len(options), len(options))
						for i, opt := range options {
							optVal := reflect.New(optType).Elem()
							optVal.FieldByName("ID").SetString(opt.ID)
							optVal.FieldByName("Name").SetString(opt.Name)
							optSlice.Index(i).Set(optVal)
						}
						optionsField.Set(optSlice)
					}
				} else {
					newNode.FieldByName("TypeName").SetString("ProjectV2Field")
					field := newNode.FieldByName("ProjectV2Field")
					field.FieldByName("ID").SetString("field-123")
					field.FieldByName("Name").SetString(fieldName)
					field.FieldByName("DataType").SetString(fieldType)
				}

				newNodes.Index(0).Set(newNode)
				nodes.Set(newNodes)
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}
}

func TestAddLabelToIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Return a label ID
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				if repo.IsValid() {
					label := repo.FieldByName("Label")
					if label.IsValid() {
						idField := label.FieldByName("ID")
						if idField.IsValid() && idField.CanSet() {
							idField.SetString("label-123")
						}
					}
				}
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "AddLabelsToLabelable" {
				// Mutation succeeds
				return nil
			}
			return errors.New("unexpected mutation")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.AddLabelToIssue("owner", "repo", "issue-id", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestAddLabelToIssue_NonStandardLabel(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Return empty label ID - label not found
				return nil
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.AddLabelToIssue("owner", "repo", "issue-id", "nonexistent")

	if err == nil {
		t.Fatal("Expected error for non-standard label")
	}
	if !strings.Contains(err.Error(), "is not a standard label") {
		t.Errorf("Expected 'is not a standard label' error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "Available standard labels") {
		t.Errorf("Expected error to list available labels, got: %v", err)
	}
}

func TestAddLabelToIssue_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Return a label ID
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				if repo.IsValid() {
					label := repo.FieldByName("Label")
					if label.IsValid() {
						idField := label.FieldByName("ID")
						if idField.IsValid() && idField.CanSet() {
							idField.SetString("label-123")
						}
					}
				}
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "AddLabelsToLabelable" {
				return errors.New("permission denied")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.AddLabelToIssue("owner", "repo", "issue-id", "bug")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to add label") {
		t.Errorf("Expected 'failed to add label' error, got: %v", err)
	}
}

func TestRemoveLabelFromIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Return a label ID
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				if repo.IsValid() {
					label := repo.FieldByName("Label")
					if label.IsValid() {
						idField := label.FieldByName("ID")
						if idField.IsValid() && idField.CanSet() {
							idField.SetString("label-123")
						}
					}
				}
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "RemoveLabelsFromLabelable" {
				// Mutation succeeds
				return nil
			}
			return errors.New("unexpected mutation")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.RemoveLabelFromIssue("owner", "repo", "issue-id", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestRemoveLabelFromIssue_LabelNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Return empty label ID - label not found
				return nil
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.RemoveLabelFromIssue("owner", "repo", "issue-id", "nonexistent")

	if err == nil {
		t.Fatal("Expected error when label not found")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("Expected 'not found' error, got: %v", err)
	}
}

func TestRemoveLabelFromIssue_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Return a label ID
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				if repo.IsValid() {
					label := repo.FieldByName("Label")
					if label.IsValid() {
						idField := label.FieldByName("ID")
						if idField.IsValid() && idField.CanSet() {
							idField.SetString("label-123")
						}
					}
				}
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "RemoveLabelsFromLabelable" {
				return errors.New("permission denied")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.RemoveLabelFromIssue("owner", "repo", "issue-id", "bug")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to remove label") {
		t.Errorf("Expected 'failed to remove label' error, got: %v", err)
	}
}

// ============================================================================
// SetProjectItemField Tests with Mocking
// ============================================================================

func TestSetProjectItemField_FieldNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Return empty fields - no matching field will be found
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "NonExistentField", "value")

	if err == nil {
		t.Fatal("Expected error when field not found")
	}
	if !strings.Contains(err.Error(), "field \"NonExistentField\" not found") {
		t.Errorf("Expected 'field not found' error, got: %v", err)
	}
}

func TestSetProjectItemField_GetFieldsError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("network error")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Status", "Done")

	if err == nil {
		t.Fatal("Expected error when GetProjectFields fails")
	}
	if !strings.Contains(err.Error(), "failed to get project fields") {
		t.Errorf("Expected 'failed to get project fields' error, got: %v", err)
	}
}

func TestSetProjectItemField_SingleSelectField_Success(t *testing.T) {
	options := []FieldOption{
		{ID: "opt-1", Name: "Todo"},
		{ID: "opt-2", Name: "In Progress"},
		{ID: "opt-3", Name: "Done"},
	}
	mock := createMockWithField("Status", "SINGLE_SELECT", options)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Status", "Done")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemField_SingleSelectField_OptionNotFound(t *testing.T) {
	options := []FieldOption{
		{ID: "opt-1", Name: "Todo"},
		{ID: "opt-2", Name: "Done"},
	}
	mock := createMockWithField("Status", "SINGLE_SELECT", options)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Status", "Invalid Option")

	if err == nil {
		t.Fatal("Expected error when option not found")
	}
	if !strings.Contains(err.Error(), "option \"Invalid Option\" not found") {
		t.Errorf("Expected 'option not found' error, got: %v", err)
	}
}

func TestSetProjectItemField_TextField_Success(t *testing.T) {
	mock := createMockWithField("Notes", "TEXT", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Notes", "Some notes")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemField_NumberField_Success(t *testing.T) {
	mock := createMockWithField("Points", "NUMBER", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Points", "5")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemField_NumberField_InvalidValue(t *testing.T) {
	mock := createMockWithField("Points", "NUMBER", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Points", "not-a-number")

	if err == nil {
		t.Fatal("Expected error when number value is invalid")
	}
	if !strings.Contains(err.Error(), "invalid number value") {
		t.Errorf("Expected 'invalid number value' error, got: %v", err)
	}
}

func TestSetProjectItemField_NumberField_FloatValue(t *testing.T) {
	mock := createMockWithField("Points", "NUMBER", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Points", "3.14")

	if err != nil {
		t.Fatalf("Unexpected error for float value: %v", err)
	}
}

func TestSetProjectItemField_UnsupportedFieldType(t *testing.T) {
	mock := createMockWithField("CustomField", "ITERATION", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "CustomField", "some-value")

	if err == nil {
		t.Fatal("Expected error for unsupported field type")
	}
	if !strings.Contains(err.Error(), "unsupported field type") {
		t.Errorf("Expected 'unsupported field type' error, got: %v", err)
	}
}

func TestSetProjectItemField_DateField_Success(t *testing.T) {
	mock := createMockWithField("DueDate", "DATE", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "DueDate", "2024-01-15")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemField_DateField_InvalidFormat(t *testing.T) {
	mock := createMockWithField("DueDate", "DATE", nil)

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "DueDate", "15/01/2024")

	if err == nil {
		t.Fatal("Expected error when date format is invalid")
	}
	if !strings.Contains(err.Error(), "invalid date format") {
		t.Errorf("Expected 'invalid date format' error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "expected YYYY-MM-DD") {
		t.Errorf("Expected format hint in error, got: %v", err)
	}
}

func TestSetProjectItemField_DateField_ClearWithEmpty(t *testing.T) {
	mock := createMockWithField("DueDate", "DATE", nil)
	clearCalled := false
	mock.mutateFunc = func(name string, mutation interface{}, variables map[string]interface{}) error {
		if name == "ClearProjectV2ItemFieldValue" {
			clearCalled = true
			// A named input type is required: the GraphQL library takes the
			// variable's declared type from the Go type name, so an anonymous
			// struct declares "$input:!" (#960).
			input, ok := variables["input"].(ClearProjectV2ItemFieldValueInput)
			if !ok {
				t.Fatalf("Expected input to be ClearProjectV2ItemFieldValueInput, got %T", variables["input"])
			}
			if input.ProjectID != "proj-id" || input.ItemID != "item-id" {
				t.Errorf("Unexpected input: %+v", input)
			}
		}
		return nil
	}

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "DueDate", "")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !clearCalled {
		t.Error("Expected ClearProjectV2ItemFieldValue mutation to be called")
	}
}

func TestSetProjectItemField_MutationError(t *testing.T) {
	mock := createMockWithField("Notes", "TEXT", nil)
	mock.mutateFunc = func(name string, mutation interface{}, variables map[string]interface{}) error {
		return errors.New("mutation failed")
	}

	client := NewClientWithGraphQL(mock)
	err := client.SetProjectItemField("proj-id", "item-id", "Notes", "Some notes")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to set") {
		t.Errorf("Expected 'failed to set' error, got: %v", err)
	}
}

// ============================================================================
// AddIssueToProject Tests with Mocking
// ============================================================================

func TestAddIssueToProject_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "AddProjectV2ItemById" {
				t.Errorf("Expected mutation name 'AddProjectV2ItemById', got '%s'", name)
			}
			// Populate the response via reflection
			v := reflect.ValueOf(mutation).Elem()
			addItem := v.FieldByName("AddProjectV2ItemById")
			item := addItem.FieldByName("Item")
			item.FieldByName("ID").SetString("PVTI_test-item-123")
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	itemID, err := client.AddIssueToProject("proj-id", "issue-id")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if itemID != "PVTI_test-item-123" {
		t.Errorf("Expected item ID 'PVTI_test-item-123', got '%s'", itemID)
	}
}

func TestAddIssueToProject_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.AddIssueToProject("proj-id", "issue-id")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to add issue to project") {
		t.Errorf("Expected 'failed to add issue to project' error, got: %v", err)
	}
}

// ============================================================================
// AddSubIssue Tests with Mocking
// ============================================================================

func TestAddSubIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "AddSubIssue" {
				t.Errorf("Expected mutation name 'AddSubIssue', got '%s'", name)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.AddSubIssue("parent-id", "child-id")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestAddSubIssue_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.AddSubIssue("parent-id", "child-id")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to add sub-issue") {
		t.Errorf("Expected 'failed to add sub-issue' error, got: %v", err)
	}
}

// ============================================================================
// RemoveSubIssue Tests with Mocking
// ============================================================================

func TestRemoveSubIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "RemoveSubIssue" {
				t.Errorf("Expected mutation name 'RemoveSubIssue', got '%s'", name)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.RemoveSubIssue("parent-id", "child-id")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestRemoveSubIssue_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.RemoveSubIssue("parent-id", "child-id")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to remove sub-issue") {
		t.Errorf("Expected 'failed to remove sub-issue' error, got: %v", err)
	}
}

// ============================================================================
// CreateIssue Tests with Mocking
// ============================================================================

func TestCreateIssue_GetRepositoryIDError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("repo not found")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateIssue("owner", "repo", "title", "body", nil)

	if err == nil {
		t.Fatal("Expected error when getRepositoryID fails")
	}
	if !strings.Contains(err.Error(), "failed to get repository ID") {
		t.Errorf("Expected 'failed to get repository ID' error, got: %v", err)
	}
}

func TestCreateIssue_MutationError(t *testing.T) {
	callCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// First call is getRepositoryID - succeed
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			callCount++
			return errors.New("create issue failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateIssue("owner", "repo", "title", "body", nil)

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to create issue") {
		t.Errorf("Expected 'failed to create issue' error, got: %v", err)
	}
}

func TestCreateIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-id-456")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "CreateIssue" {
				t.Errorf("Expected mutation name 'CreateIssue', got '%s'", name)
			}
			// Populate mutation response via reflection
			v := reflect.ValueOf(mutation).Elem()
			ci := v.FieldByName("CreateIssue")
			issue := ci.FieldByName("Issue")
			issue.FieldByName("ID").SetString("I_test-issue-789")
			issue.FieldByName("Number").SetInt(99)
			issue.FieldByName("Title").SetString("title")
			issue.FieldByName("Body").SetString("body")
			issue.FieldByName("State").SetString("OPEN")
			issue.FieldByName("URL").SetString("https://github.com/owner/repo/issues/99")
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	issue, err := client.CreateIssue("owner", "repo", "title", "body", nil)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if issue == nil {
		t.Fatal("Expected issue to be returned")
	}
	// Validate fields from mutation response (not just input pass-through)
	if issue.ID != "I_test-issue-789" {
		t.Errorf("Expected ID 'I_test-issue-789', got '%s'", issue.ID)
	}
	if issue.Number != 99 {
		t.Errorf("Expected Number 99, got %d", issue.Number)
	}
	if issue.Title != "title" {
		t.Errorf("Expected Title 'title', got '%s'", issue.Title)
	}
	if issue.URL != "https://github.com/owner/repo/issues/99" {
		t.Errorf("Expected URL 'https://github.com/owner/repo/issues/99', got '%s'", issue.URL)
	}
	if issue.Repository.Owner != "owner" {
		t.Errorf("Expected owner 'owner', got '%s'", issue.Repository.Owner)
	}
	if issue.Repository.Name != "repo" {
		t.Errorf("Expected repo 'repo', got '%s'", issue.Repository.Name)
	}
}

func TestCreateIssue_WithLabels_ErrorsForNonStandardLabels(t *testing.T) {
	// This test verifies that CreateIssue fails for non-standard labels.
	// Note: Label batch queries use exec.Command("gh api graphql") which bypasses the mock,
	// so we only verify the overall behavior, not the query count.
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// getRepositoryID succeeds, label lookups may not be called via mock
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	// Batch label lookup returns an empty repository (no labels found) so resolution
	// falls through to the standard-label check.
	client.rawGQL = &mockRawGraphQL{response: []byte(`{"data":{"repository":{}}}`)}
	// "custom-label" and "unknown" are not in defaults.yml, so they should cause an error
	_, err := client.CreateIssue("owner", "repo", "title", "body", []string{"custom-label", "unknown"})

	if err == nil {
		t.Fatal("Expected error for non-standard labels")
	}
	if !strings.Contains(err.Error(), "is not a standard label") {
		t.Errorf("Expected 'is not a standard label' error, got: %v", err)
	}
}

func TestCreateIssue_WithLabels_AutoCreatesStandardLabel(t *testing.T) {
	// This test verifies that CreateIssue auto-creates standard labels that don't exist.
	queryCallCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			queryCallCount++
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			if name == "GetLabelID" {
				// First call returns empty (label doesn't exist), second call returns the created label
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				if queryCallCount > 2 {
					// After creation, return the label ID
					label.FieldByName("ID").SetString("label-bug-123")
				}
				// First calls return empty ID (label not found)
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "CreateLabel" {
				// Verify the label is being created with correct properties
				input := variables["input"].(CreateLabelInput)
				if string(input.Name) != "bug" {
					t.Errorf("Expected label name 'bug', got '%s'", input.Name)
				}
				// "bug" label should have color "d73a4a" per defaults.yml
				if string(input.Color) != "d73a4a" {
					t.Errorf("Expected bug label color 'd73a4a', got '%s'", input.Color)
				}
			}
			if name == "CreateIssue" {
				// Return a successful issue creation
				v := reflect.ValueOf(mutation).Elem()
				createIssue := v.FieldByName("CreateIssue")
				issue := createIssue.FieldByName("Issue")
				issue.FieldByName("ID").SetString("issue-123")
				issue.FieldByName("Number").SetInt(1)
				issue.FieldByName("Title").SetString("Test Issue")
				issue.FieldByName("URL").SetString("https://github.com/owner/repo/issues/1")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	// Batch label lookup returns an empty repository so "bug" falls through to the
	// standard-label auto-create path.
	client.rawGQL = &mockRawGraphQL{response: []byte(`{"data":{"repository":{}}}`)}
	// "bug" is a standard label, should be auto-created if missing
	issue, err := client.CreateIssue("owner", "repo", "Test Issue", "body", []string{"bug"})

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if issue == nil {
		t.Fatal("Expected issue to be created")
	}
}

// ============================================================================
// getLabelID Tests with Mocking
// ============================================================================

func TestGetLabelID_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Use reflection to populate the label ID
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	labelID, err := client.getLabelID("owner", "repo", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if labelID != "label-123" {
		t.Errorf("Expected label ID 'label-123', got '%s'", labelID)
	}
}

func TestGetLabelID_QueryError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("network error")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.getLabelID("owner", "repo", "bug")

	if err == nil {
		t.Fatal("Expected error when query fails")
	}
	if !strings.Contains(err.Error(), "failed to get label ID") {
		t.Errorf("Expected 'failed to get label ID' error, got: %v", err)
	}
}

func TestGetLabelID_LabelNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Don't populate the label ID - leave it empty
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.getLabelID("owner", "repo", "nonexistent")

	if err == nil {
		t.Fatal("Expected error when label not found")
	}
	if !strings.Contains(err.Error(), "label \"nonexistent\" not found") {
		t.Errorf("Expected 'label not found' error, got: %v", err)
	}
}

// ============================================================================
// CreateIssueInput Optional Fields Tests
// ============================================================================

func TestCreateIssueInput_LabelsIncludedInMutation(t *testing.T) {
	// Verify that when CreateIssue is called with labels, the mutation input
	// includes label IDs (not just struct zero-value checks)
	var capturedInput CreateIssueInput
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-bug-id")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "CreateIssue" {
				capturedInput = variables["input"].(CreateIssueInput)
				v := reflect.ValueOf(mutation).Elem()
				ci := v.FieldByName("CreateIssue")
				issue := ci.FieldByName("Issue")
				issue.FieldByName("ID").SetString("issue-456")
				issue.FieldByName("Number").SetInt(42)
				issue.FieldByName("Title").SetString("Test Issue")
				issue.FieldByName("URL").SetString("https://github.com/owner/repo/issues/42")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	// Batch label lookup resolves "bug" (l0 alias) directly to its ID.
	client.rawGQL = &mockRawGraphQL{response: []byte(`{"data":{"repository":{"l0":{"id":"label-bug-id"}}}}`)}
	issue, err := client.CreateIssue("owner", "repo", "Test Issue", "body", []string{"bug"})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if issue == nil {
		t.Fatal("Expected issue to be returned")
	}

	// Verify label IDs were included in the mutation input
	if capturedInput.LabelIDs == nil {
		t.Fatal("Expected LabelIDs to be set in mutation input")
	}
	if len(*capturedInput.LabelIDs) != 1 {
		t.Fatalf("Expected 1 label ID, got %d", len(*capturedInput.LabelIDs))
	}
	labelID := fmt.Sprintf("%v", (*capturedInput.LabelIDs)[0])
	if labelID != "label-bug-id" {
		t.Errorf("Expected label ID 'label-bug-id', got '%s'", labelID)
	}

	// Verify no body is omitted when provided
	if string(capturedInput.Body) != "body" {
		t.Errorf("Expected body 'body', got '%s'", capturedInput.Body)
	}
}

// ============================================================================
// CreateProjectField Tests
// ============================================================================

func TestCreateProjectField_TextFieldSuccess(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "CreateProjectV2Field" {
				t.Errorf("Expected mutation name 'CreateProjectV2Field', got '%s'", name)
			}

			// Verify input
			input, ok := variables["input"].(CreateProjectV2FieldInput)
			if !ok {
				t.Fatal("Expected CreateProjectV2FieldInput in variables")
			}
			if string(input.Name) != "PRD" {
				t.Errorf("Expected field name 'PRD', got '%s'", input.Name)
			}
			if string(input.DataType) != "TEXT" {
				t.Errorf("Expected data type 'TEXT', got '%s'", input.DataType)
			}

			// Populate response using reflection
			v := reflect.ValueOf(mutation).Elem()
			createField := v.FieldByName("CreateProjectV2Field")
			projectV2Field := createField.FieldByName("ProjectV2Field")
			field := projectV2Field.FieldByName("ProjectV2Field")
			field.FieldByName("ID").SetString("PVTF_new123")
			field.FieldByName("Name").SetString("PRD")

			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	field, err := client.CreateProjectField("proj-id", "PRD", "TEXT", nil)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if field == nil {
		t.Fatal("Expected field to be returned")
	}
	if field.Name != "PRD" {
		t.Errorf("Expected field name 'PRD', got '%s'", field.Name)
	}
	if field.DataType != "TEXT" {
		t.Errorf("Expected data type 'TEXT', got '%s'", field.DataType)
	}
}

func TestCreateProjectField_SingleSelectSuccess(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			// Verify input has options
			input, ok := variables["input"].(CreateProjectV2FieldInput)
			if !ok {
				t.Fatal("Expected CreateProjectV2FieldInput in variables")
			}
			if string(input.DataType) != "SINGLE_SELECT" {
				t.Errorf("Expected data type 'SINGLE_SELECT', got '%s'", input.DataType)
			}
			if input.SingleSelectOptions == nil || len(*input.SingleSelectOptions) != 2 {
				t.Error("Expected 2 single select options")
			}

			// Populate response
			v := reflect.ValueOf(mutation).Elem()
			createField := v.FieldByName("CreateProjectV2Field")
			projectV2Field := createField.FieldByName("ProjectV2Field")
			singleSelect := projectV2Field.FieldByName("ProjectV2SingleSelectField")
			singleSelect.FieldByName("ID").SetString("PVTSSF_new123")
			singleSelect.FieldByName("Name").SetString("Environment")

			// Set options
			optionsField := singleSelect.FieldByName("Options")
			optType := optionsField.Type().Elem()
			optSlice := reflect.MakeSlice(optionsField.Type(), 2, 2)

			opt1 := reflect.New(optType).Elem()
			opt1.FieldByName("ID").SetString("opt1")
			opt1.FieldByName("Name").SetString("Dev")
			optSlice.Index(0).Set(opt1)

			opt2 := reflect.New(optType).Elem()
			opt2.FieldByName("ID").SetString("opt2")
			opt2.FieldByName("Name").SetString("Prod")
			optSlice.Index(1).Set(opt2)

			optionsField.Set(optSlice)

			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	field, err := client.CreateProjectField("proj-id", "Environment", "SINGLE_SELECT", []string{"Dev", "Prod"})

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if field == nil {
		t.Fatal("Expected field to be returned")
	}
	if field.DataType != "SINGLE_SELECT" {
		t.Errorf("Expected data type 'SINGLE_SELECT', got '%s'", field.DataType)
	}
	if len(field.Options) != 2 {
		t.Errorf("Expected 2 options, got %d", len(field.Options))
	}
}

// TestCreateProjectField_SingleSelectOptionsCarryColorAndDescription guards
// #989: color and description are both non-null on
// ProjectV2SingleSelectFieldOptionInput, so every option must send a valid
// color and a description key — an empty description included.
func TestCreateProjectField_SingleSelectOptionsCarryColorAndDescription(t *testing.T) {
	validColors := map[string]bool{
		"BLUE": true, "GRAY": true, "GREEN": true, "ORANGE": true,
		"PINK": true, "PURPLE": true, "RED": true, "YELLOW": true,
	}

	var sent []map[string]interface{}
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "CreateProjectV2Field" {
				t.Fatalf("expected mutation CreateProjectV2Field, got %q", name)
			}
			// Marshal the input as the wire sees it, so omitempty is in effect.
			raw, err := json.Marshal(variables["input"])
			if err != nil {
				t.Fatalf("cannot marshal input: %v", err)
			}
			var input struct {
				SingleSelectOptions []map[string]interface{} `json:"singleSelectOptions"`
			}
			if err := json.Unmarshal(raw, &input); err != nil {
				t.Fatalf("cannot unmarshal input: %v", err)
			}
			sent = input.SingleSelectOptions
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	if _, err := client.CreateProjectField("proj-id", "Environment", "SINGLE_SELECT", []string{"Dev", "Prod"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(sent) != 2 {
		t.Fatalf("expected 2 options in the captured input, got %d", len(sent))
	}
	for _, opt := range sent {
		color, _ := opt["color"].(string)
		if !validColors[color] {
			t.Errorf("option %v: color %q is not a ProjectV2SingleSelectFieldOptionColor value", opt["name"], color)
		}
		if _, ok := opt["description"].(string); !ok {
			t.Errorf("option %v: no description key in the sent input; the schema declares it String!", opt["name"])
		}
	}
}

func TestCreateProjectField_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateProjectField("proj-id", "TestField", "TEXT", nil)

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to create project field") {
		t.Errorf("Expected 'failed to create project field' error, got: %v", err)
	}
}

// ============================================================================
// Git Command Error Message Tests
// ============================================================================

func TestGitTag_ErrorMessageIncludesGitOutput(t *testing.T) {
	client, cErr := NewClient()
	if cErr != nil {
		t.Skipf("Skipping - requires auth: %v", cErr)
	}

	// Try to create a tag with invalid characters - this will fail
	// Using a tag name with spaces which is invalid
	err := client.GitTag("invalid tag name", "test message")

	if err == nil {
		t.Fatal("Expected error when creating tag with invalid name")
	}

	// Verify error message includes validation failure
	if !strings.Contains(err.Error(), "invalid tag name:") {
		t.Errorf("Expected error to contain 'invalid tag name:', got: %v", err)
	}
}

// ============================================================================
// validateGitRef Tests
// ============================================================================

func TestValidateGitRef_ValidRefs(t *testing.T) {
	validRefs := []string{
		"main",
		"feature/add-login",
		"release/v1.2.3",
		"pmu/sec-fixes",
		"my-branch",
		"my_branch",
		"v1.0.0",
		"a",
	}
	for _, ref := range validRefs {
		if err := validateGitRef(ref); err != nil {
			t.Errorf("validateGitRef(%q) returned error: %v", ref, err)
		}
	}
}

func TestValidateGitRef_InvalidChars(t *testing.T) {
	invalidRefs := []string{
		"branch name",
		"branch\tname",
		"branch@{name}",
		"branch~1",
		"branch^2",
		"branch:name",
		"branch?name",
		"branch*name",
		"branch[0]",
	}
	for _, ref := range invalidRefs {
		err := validateGitRef(ref)
		if err == nil {
			t.Errorf("validateGitRef(%q) should have returned error", ref)
		}
		if !strings.Contains(err.Error(), "invalid characters") {
			t.Errorf("validateGitRef(%q) error should mention 'invalid characters', got: %v", ref, err)
		}
	}
}

func TestValidateGitRef_DashDashPrefix(t *testing.T) {
	err := validateGitRef("--option")
	if err == nil {
		t.Fatal("validateGitRef(\"--option\") should have returned error")
	}
	if !strings.Contains(err.Error(), "cannot start with '--'") {
		t.Errorf("Expected error about '--' prefix, got: %v", err)
	}
}

// TestValidateGitRef_SingleDashPrefix (#979): a ref with one leading dash is
// read by git as an option (`git tag -a -f ...`, `git checkout -b -q`), so it
// must be rejected like the `--` case.
func TestValidateGitRef_SingleDashPrefix(t *testing.T) {
	for _, ref := range []string{"-f", "-option", "-"} {
		err := validateGitRef(ref)
		if err == nil {
			t.Errorf("validateGitRef(%q) should have returned error", ref)
			continue
		}
		if !strings.Contains(err.Error(), "cannot start with '-'") {
			t.Errorf("validateGitRef(%q): expected error about '-' prefix, got: %v", ref, err)
		}
	}
}

func TestValidateGitRef_EmptyString(t *testing.T) {
	err := validateGitRef("")
	if err == nil {
		t.Fatal("validateGitRef(\"\") should have returned error")
	}
	if !strings.Contains(err.Error(), "cannot be empty") {
		t.Errorf("Expected error about empty name, got: %v", err)
	}
}

// ============================================================================
// CloseIssue, ReopenIssue, UpdateIssueBody Tests
// ============================================================================

func TestCloseIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "CloseIssue" {
				t.Errorf("Expected mutation name 'CloseIssue', got '%s'", name)
			}

			// Verify input type is CloseIssueInput (not anonymous struct)
			input, ok := variables["input"].(CloseIssueInput)
			if !ok {
				t.Fatal("Expected CloseIssueInput type in variables, got anonymous struct")
			}
			if input.IssueID.(string) != "issue-123" {
				t.Errorf("Expected IssueID 'issue-123', got '%v'", input.IssueID)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.CloseIssue("issue-123", "")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestCloseIssue_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.CloseIssue("issue-id", "")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to close issue") {
		t.Errorf("Expected 'failed to close issue' error, got: %v", err)
	}
}

func TestReopenIssue_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "ReopenIssue" {
				t.Errorf("Expected mutation name 'ReopenIssue', got '%s'", name)
			}

			// Verify input type is ReopenIssueInput (not anonymous struct)
			input, ok := variables["input"].(ReopenIssueInput)
			if !ok {
				t.Fatal("Expected ReopenIssueInput type in variables, got anonymous struct")
			}
			if input.IssueID.(string) != "issue-456" {
				t.Errorf("Expected IssueID 'issue-456', got '%v'", input.IssueID)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.ReopenIssue("issue-456")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestReopenIssue_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.ReopenIssue("issue-id")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to reopen issue") {
		t.Errorf("Expected 'failed to reopen issue' error, got: %v", err)
	}
}

func TestUpdateIssueBody_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "UpdateIssue" {
				t.Errorf("Expected mutation name 'UpdateIssue', got '%s'", name)
			}

			// Verify input type is UpdateIssueInput (not anonymous struct)
			input, ok := variables["input"].(UpdateIssueInput)
			if !ok {
				t.Fatal("Expected UpdateIssueInput type in variables, got anonymous struct")
			}
			if input.ID.(string) != "issue-789" {
				t.Errorf("Expected ID 'issue-789', got '%v'", input.ID)
			}
			if input.Body == nil || string(*input.Body) != "updated body content" {
				t.Errorf("Expected Body 'updated body content', got %v", input.Body)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateIssueBody("issue-789", "updated body content")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestUpdateIssueBody_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateIssueBody("issue-id", "body")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to update issue body") {
		t.Errorf("Expected 'failed to update issue body' error, got: %v", err)
	}
}

// ============================================================================
// UpdateIssueTitle Tests
// ============================================================================

func TestUpdateIssueTitle_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "UpdateIssue" {
				t.Errorf("Expected mutation name 'UpdateIssue', got '%s'", name)
			}

			// Verify input type is UpdateIssueInput
			input, ok := variables["input"].(UpdateIssueInput)
			if !ok {
				t.Fatal("Expected UpdateIssueInput type in variables")
			}
			if input.ID.(string) != "issue-456" {
				t.Errorf("Expected ID 'issue-456', got '%v'", input.ID)
			}
			if input.Title == nil || string(*input.Title) != "updated title" {
				t.Errorf("Expected Title 'updated title', got %v", input.Title)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateIssueTitle("issue-456", "updated title")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestUpdateIssueTitle_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateIssueTitle("issue-id", "title")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to update issue title") {
		t.Errorf("Expected 'failed to update issue title' error, got: %v", err)
	}
}

// ============================================================================
// SetProjectItemFieldWithFields Tests
// ============================================================================

func TestSetProjectItemFieldWithFields_FieldNotFound(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Status", DataType: "SINGLE_SELECT"},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Priority", "P1", fields)
	if err == nil {
		t.Fatal("Expected error when field not found")
	}
	if !strings.Contains(err.Error(), "field \"Priority\" not found") {
		t.Errorf("Expected 'field not found' error, got: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_SingleSelectField_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{
			ID:       "field-123",
			Name:     "Status",
			DataType: "SINGLE_SELECT",
			Options: []FieldOption{
				{ID: "opt-1", Name: "Todo"},
				{ID: "opt-2", Name: "Done"},
			},
		},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Status", "Done", fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_SingleSelectField_OptionNotFound(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{
			ID:       "field-123",
			Name:     "Status",
			DataType: "SINGLE_SELECT",
			Options: []FieldOption{
				{ID: "opt-1", Name: "Todo"},
				{ID: "opt-2", Name: "Done"},
			},
		},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Status", "Invalid", fields)
	if err == nil {
		t.Fatal("Expected error when option not found")
	}
	if !strings.Contains(err.Error(), "option \"Invalid\" not found") {
		t.Errorf("Expected 'option not found' error, got: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_TextField_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Notes", DataType: "TEXT"},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Notes", "Some notes", fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_NumberField_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Points", DataType: "NUMBER"},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Points", "5", fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_NumberField_InvalidValue(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Points", DataType: "NUMBER"},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Points", "invalid", fields)
	if err == nil {
		t.Fatal("Expected error when number value is invalid")
	}
	if !strings.Contains(err.Error(), "invalid number value") {
		t.Errorf("Expected 'invalid number value' error, got: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_UnsupportedFieldType(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Sprint", DataType: "ITERATION"},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Sprint", "Sprint 1", fields)
	if err == nil {
		t.Fatal("Expected error for unsupported field type")
	}
	if !strings.Contains(err.Error(), "unsupported field type") {
		t.Errorf("Expected 'unsupported field type' error, got: %v", err)
	}
}

func TestSetProjectItemFieldWithFields_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Notes", DataType: "TEXT"},
	}

	err := client.SetProjectItemFieldWithFields("proj-id", "item-id", "Notes", "Some notes", fields)
	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to set") {
		t.Errorf("Expected 'failed to set' error, got: %v", err)
	}
}

// ============================================================================
// BatchUpdateProjectItemFields Tests
// ============================================================================

func TestBatchUpdateProjectItemFields_EmptyUpdates(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Status", DataType: "SINGLE_SELECT"},
	}

	results, err := client.BatchUpdateProjectItemFields("proj-id", []FieldUpdate{}, fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(results) != 0 {
		t.Errorf("Expected 0 results, got %d", len(results))
	}
}

func TestBatchUpdateProjectItemFields_FieldNotFound(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Status", DataType: "SINGLE_SELECT"},
	}

	updates := []FieldUpdate{
		{ItemID: "item-1", FieldName: "NonExistent", Value: "value"},
	}

	results, err := client.BatchUpdateProjectItemFields("proj-id", updates, fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	if results[0].Success {
		t.Error("Expected result to be failure")
	}
	if !strings.Contains(results[0].Error, "not found") {
		t.Errorf("Expected 'not found' in error, got: %v", results[0].Error)
	}
}

func TestBatchUpdateProjectItemFields_SingleSelectOptionNotFound(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{
			ID:       "field-123",
			Name:     "Status",
			DataType: "SINGLE_SELECT",
			Options: []FieldOption{
				{ID: "opt-1", Name: "Todo"},
				{ID: "opt-2", Name: "Done"},
			},
		},
	}

	updates := []FieldUpdate{
		{ItemID: "item-1", FieldName: "Status", Value: "InvalidOption"},
	}

	results, err := client.BatchUpdateProjectItemFields("proj-id", updates, fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	if results[0].Success {
		t.Error("Expected result to be failure")
	}
	if !strings.Contains(results[0].Error, "not found") {
		t.Errorf("Expected 'not found' in error, got: %v", results[0].Error)
	}
}

func TestBatchUpdateProjectItemFields_NumberFieldInvalidValue(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Points", DataType: "NUMBER"},
	}

	updates := []FieldUpdate{
		{ItemID: "item-1", FieldName: "Points", Value: "not-a-number"},
	}

	results, err := client.BatchUpdateProjectItemFields("proj-id", updates, fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	if results[0].Success {
		t.Error("Expected result to be failure")
	}
	if !strings.Contains(results[0].Error, "invalid number value") {
		t.Errorf("Expected 'invalid number value' in error, got: %v", results[0].Error)
	}
}

func TestBatchUpdateProjectItemFields_UnsupportedFieldType(t *testing.T) {
	mock := &mockGraphQLClient{}
	client := NewClientWithGraphQL(mock)

	fields := []ProjectField{
		{ID: "field-123", Name: "Sprint", DataType: "ITERATION"},
	}

	updates := []FieldUpdate{
		{ItemID: "item-1", FieldName: "Sprint", Value: "Sprint 1"},
	}

	// Unsupported field types pass validation but fail in executeBatchMutation
	// Since executeBatchMutation uses exec.Command, it will fail with error
	results, err := client.BatchUpdateProjectItemFields("proj-id", updates, fields)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	// The result should contain an error from the failed batch mutation
	if len(results) != 1 {
		t.Fatalf("Expected 1 result, got %d", len(results))
	}
	// Note: The actual error depends on executeBatchMutation behavior
	// which will return "unsupported field type" error
	if results[0].Success {
		t.Error("Expected result to be failure for unsupported field type")
	}
}

// ============================================================================
// buildBatchMutationRequest Tests
// ============================================================================

func TestBuildBatchMutationRequest_EmptyUpdates(t *testing.T) {
	mutation, body, err := buildBatchMutationRequest("proj-id", []FieldUpdate{})

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if mutation != "" {
		t.Errorf("Expected empty mutation, got '%s'", mutation)
	}
	if body != "" {
		t.Errorf("Expected empty body, got '%s'", body)
	}
}

func TestBuildBatchMutationRequest_TextField(t *testing.T) {
	updates := []FieldUpdate{{
		ItemID:    "item-1",
		FieldName: "Release",
		Value:     "v1.0.0",
		fieldID:   "field-1",
		dataType:  "TEXT",
	}}

	mutation, body, err := buildBatchMutationRequest("proj-id", updates)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify mutation structure
	if !strings.Contains(mutation, "mutation BatchUpdate") {
		t.Error("Mutation should contain 'mutation BatchUpdate'")
	}
	if !strings.Contains(mutation, "updateProjectV2ItemFieldValue") {
		t.Error("Mutation should contain 'updateProjectV2ItemFieldValue'")
	}
	if !strings.Contains(mutation, "$input0: UpdateProjectV2ItemFieldValueInput!") {
		t.Error("Mutation should contain variable declaration")
	}

	// Verify JSON body
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("Failed to parse body as JSON: %v", err)
	}

	variables := parsed["variables"].(map[string]interface{})
	input0 := variables["input0"].(map[string]interface{})
	value := input0["value"].(map[string]interface{})

	if value["text"] != "v1.0.0" {
		t.Errorf("Expected text value 'v1.0.0', got '%v'", value["text"])
	}
	if input0["projectId"] != "proj-id" {
		t.Errorf("Expected projectId 'proj-id', got '%v'", input0["projectId"])
	}
	if input0["itemId"] != "item-1" {
		t.Errorf("Expected itemId 'item-1', got '%v'", input0["itemId"])
	}
	if input0["fieldId"] != "field-1" {
		t.Errorf("Expected fieldId 'field-1', got '%v'", input0["fieldId"])
	}
}

func TestBuildBatchMutationRequest_SingleSelectField(t *testing.T) {
	updates := []FieldUpdate{{
		ItemID:    "item-1",
		FieldName: "Status",
		Value:     "In Progress",
		fieldID:   "field-1",
		optionID:  "option-123",
		dataType:  "SINGLE_SELECT",
	}}

	_, body, err := buildBatchMutationRequest("proj-id", updates)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("Failed to parse body as JSON: %v", err)
	}

	variables := parsed["variables"].(map[string]interface{})
	input0 := variables["input0"].(map[string]interface{})
	value := input0["value"].(map[string]interface{})

	if value["singleSelectOptionId"] != "option-123" {
		t.Errorf("Expected singleSelectOptionId 'option-123', got '%v'", value["singleSelectOptionId"])
	}
}

func TestBuildBatchMutationRequest_NumberField(t *testing.T) {
	updates := []FieldUpdate{{
		ItemID:    "item-1",
		FieldName: "Points",
		Value:     "42.5",
		fieldID:   "field-1",
		dataType:  "NUMBER",
	}}

	_, body, err := buildBatchMutationRequest("proj-id", updates)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("Failed to parse body as JSON: %v", err)
	}

	variables := parsed["variables"].(map[string]interface{})
	input0 := variables["input0"].(map[string]interface{})
	value := input0["value"].(map[string]interface{})

	if value["number"] != 42.5 {
		t.Errorf("Expected number 42.5, got '%v'", value["number"])
	}
}

func TestBuildBatchMutationRequest_DateField(t *testing.T) {
	updates := []FieldUpdate{{
		ItemID:    "item-1",
		FieldName: "DueDate",
		Value:     "2024-01-15",
		fieldID:   "field-1",
		dataType:  "DATE",
	}}

	_, body, err := buildBatchMutationRequest("proj-id", updates)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("Failed to parse body as JSON: %v", err)
	}

	variables := parsed["variables"].(map[string]interface{})
	input0 := variables["input0"].(map[string]interface{})
	value := input0["value"].(map[string]interface{})

	if value["date"] != "2024-01-15" {
		t.Errorf("Expected date '2024-01-15', got '%v'", value["date"])
	}
}

func TestBuildBatchMutationRequest_MultipleBatch(t *testing.T) {
	updates := []FieldUpdate{
		{
			ItemID:    "item-1",
			FieldName: "Status",
			Value:     "Done",
			fieldID:   "field-status",
			optionID:  "opt-done",
			dataType:  "SINGLE_SELECT",
		},
		{
			ItemID:    "item-1",
			FieldName: "Release",
			Value:     "v2.0.0",
			fieldID:   "field-release",
			dataType:  "TEXT",
		},
		{
			ItemID:    "item-2",
			FieldName: "Priority",
			Value:     "P0",
			fieldID:   "field-priority",
			optionID:  "opt-p0",
			dataType:  "SINGLE_SELECT",
		},
	}

	mutation, body, err := buildBatchMutationRequest("proj-id", updates)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify mutation has all variable declarations
	if !strings.Contains(mutation, "$input0") {
		t.Error("Mutation should contain $input0")
	}
	if !strings.Contains(mutation, "$input1") {
		t.Error("Mutation should contain $input1")
	}
	if !strings.Contains(mutation, "$input2") {
		t.Error("Mutation should contain $input2")
	}

	// Verify mutation has all aliases
	if !strings.Contains(mutation, "u0:") {
		t.Error("Mutation should contain alias u0")
	}
	if !strings.Contains(mutation, "u1:") {
		t.Error("Mutation should contain alias u1")
	}
	if !strings.Contains(mutation, "u2:") {
		t.Error("Mutation should contain alias u2")
	}

	// Verify JSON body has all inputs
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("Failed to parse body as JSON: %v", err)
	}

	variables := parsed["variables"].(map[string]interface{})
	if _, ok := variables["input0"]; !ok {
		t.Error("Variables should contain input0")
	}
	if _, ok := variables["input1"]; !ok {
		t.Error("Variables should contain input1")
	}
	if _, ok := variables["input2"]; !ok {
		t.Error("Variables should contain input2")
	}
}

func TestBuildBatchMutationRequest_SpecialCharacters(t *testing.T) {
	updates := []FieldUpdate{{
		ItemID:    "item-1",
		FieldName: "Release",
		Value:     `Test with "quotes" and\nnewlines and special chars: <>&`,
		fieldID:   "field-1",
		dataType:  "TEXT",
	}}

	_, body, err := buildBatchMutationRequest("proj-id", updates)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify the JSON is valid (json.Marshal escapes properly)
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("Failed to parse body as JSON - special characters not properly escaped: %v", err)
	}

	// Verify the value is preserved correctly
	variables := parsed["variables"].(map[string]interface{})
	input0 := variables["input0"].(map[string]interface{})
	value := input0["value"].(map[string]interface{})

	expected := `Test with "quotes" and\nnewlines and special chars: <>&`
	if value["text"] != expected {
		t.Errorf("Expected text '%s', got '%v'", expected, value["text"])
	}
}

func TestBuildBatchMutationRequest_UnsupportedFieldType(t *testing.T) {
	updates := []FieldUpdate{{
		ItemID:    "item-1",
		FieldName: "Unknown",
		Value:     "value",
		fieldID:   "field-1",
		dataType:  "UNKNOWN_TYPE",
	}}

	_, _, err := buildBatchMutationRequest("proj-id", updates)

	if err == nil {
		t.Fatal("Expected error for unsupported field type")
	}
	if !strings.Contains(err.Error(), "unsupported field type") {
		t.Errorf("Error should mention unsupported field type, got: %v", err)
	}
}

// ============================================================================
// CreateLabel Tests
// ============================================================================

func TestCreateLabel_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				// Return a repository ID
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				if repo.IsValid() {
					idField := repo.FieldByName("ID")
					if idField.IsValid() && idField.CanSet() {
						idField.SetString("repo-123")
					}
				}
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "CreateLabel" {
				t.Errorf("Expected mutation name 'CreateLabel', got '%s'", name)
			}

			// Verify input
			input, ok := variables["input"].(CreateLabelInput)
			if !ok {
				t.Fatal("Expected CreateLabelInput in variables")
			}
			if string(input.Name) != "bug" {
				t.Errorf("Expected label name 'bug', got '%s'", input.Name)
			}
			if string(input.Color) != "d73a4a" {
				t.Errorf("Expected color 'd73a4a', got '%s'", input.Color)
			}
			if string(input.Description) != "Something isn't working" {
				t.Errorf("Expected description, got '%s'", input.Description)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.CreateLabel("owner", "repo", "bug", "d73a4a", "Something isn't working")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestCreateLabel_GetRepositoryIDError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("repo not found")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.CreateLabel("owner", "repo", "bug", "d73a4a", "")

	if err == nil {
		t.Fatal("Expected error when getRepositoryID fails")
	}
	if !strings.Contains(err.Error(), "failed to get repository ID") {
		t.Errorf("Expected 'failed to get repository ID' error, got: %v", err)
	}
}

func TestCreateLabel_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				if repo.IsValid() {
					idField := repo.FieldByName("ID")
					if idField.IsValid() && idField.CanSet() {
						idField.SetString("repo-123")
					}
				}
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("label already exists")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.CreateLabel("owner", "repo", "bug", "d73a4a", "")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to create label") {
		t.Errorf("Expected 'failed to create label' error, got: %v", err)
	}
}

// ============================================================================
// LabelExists Tests
// ============================================================================

func TestLabelExists_LabelFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	exists, err := client.LabelExists("owner", "repo", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !exists {
		t.Error("Expected LabelExists to return true")
	}
}

func TestLabelExists_LabelNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Don't populate the label ID - label not found
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	exists, err := client.LabelExists("owner", "repo", "nonexistent")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if exists {
		t.Error("Expected LabelExists to return false for nonexistent label")
	}
}

func TestLabelExists_QueryError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("network error")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.LabelExists("owner", "repo", "bug")

	if err == nil {
		t.Fatal("Expected error when query fails")
	}
}

// ============================================================================
// EnsureLabelExists Tests
// ============================================================================

func TestEnsureLabelExists_LabelAlreadyExists(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	labelID, err := client.EnsureLabelExists("owner", "repo", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if labelID != "label-123" {
		t.Errorf("Expected label ID 'label-123', got '%s'", labelID)
	}
}

func TestEnsureLabelExists_CreatesStandardLabel(t *testing.T) {
	queryCallCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			queryCallCount++
			if name == "GetLabelID" {
				if queryCallCount == 1 {
					// First call - label doesn't exist
					return nil
				}
				// Second call - label was created
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("new-label-123")
			}
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "CreateLabel" {
				// Verify the color matches the standard "bug" label definition
				input := variables["input"].(CreateLabelInput)
				if string(input.Color) != "d73a4a" {
					t.Errorf("Expected bug label color 'd73a4a', got '%s'", input.Color)
				}
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	// Use "bug" which is a standard label defined in defaults.yml
	labelID, err := client.EnsureLabelExists("owner", "repo", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if labelID != "new-label-123" {
		t.Errorf("Expected label ID 'new-label-123', got '%s'", labelID)
	}
}

func TestEnsureLabelExists_ErrorsForNonStandardLabel(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				// Label doesn't exist
				return nil
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.EnsureLabelExists("owner", "repo", "custom-label")

	if err == nil {
		t.Fatal("Expected error for non-standard label")
	}
	if !strings.Contains(err.Error(), "is not a standard label") {
		t.Errorf("Expected 'is not a standard label' error, got: %v", err)
	}
}

func TestEnsureLabelExists_CreateLabelFails(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			// Don't populate label ID - label not found
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("permission denied")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.EnsureLabelExists("owner", "repo", "bug")

	if err == nil {
		t.Fatal("Expected error when CreateLabel fails")
	}
}

// ============================================================================
// DeleteLabel Tests
// ============================================================================

func TestDeleteLabel_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "DeleteLabel" {
				t.Errorf("Expected mutation name 'DeleteLabel', got '%s'", name)
			}

			input, ok := variables["input"].(DeleteLabelInput)
			if !ok {
				t.Fatal("Expected DeleteLabelInput in variables")
			}
			if input.ID.(string) != "label-123" {
				t.Errorf("Expected label ID 'label-123', got '%v'", input.ID)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.DeleteLabel("owner", "repo", "bug")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestDeleteLabel_LabelNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Don't populate label ID - label not found
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.DeleteLabel("owner", "repo", "nonexistent")

	if err == nil {
		t.Fatal("Expected error when label not found")
	}
	if !strings.Contains(err.Error(), "failed to get label ID") {
		t.Errorf("Expected 'failed to get label ID' error, got: %v", err)
	}
}

func TestDeleteLabel_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("permission denied")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.DeleteLabel("owner", "repo", "bug")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to delete label") {
		t.Errorf("Expected 'failed to delete label' error, got: %v", err)
	}
}

// ============================================================================
// UpdateLabel Tests
// ============================================================================

func TestUpdateLabel_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "UpdateLabel" {
				t.Errorf("Expected mutation name 'UpdateLabel', got '%s'", name)
			}

			input, ok := variables["input"].(UpdateLabelInput)
			if !ok {
				t.Fatal("Expected UpdateLabelInput in variables")
			}
			if input.ID.(string) != "label-123" {
				t.Errorf("Expected label ID 'label-123', got '%v'", input.ID)
			}
			if string(input.Name) != "bug-renamed" {
				t.Errorf("Expected new name 'bug-renamed', got '%s'", input.Name)
			}
			if string(input.Color) != "ff0000" {
				t.Errorf("Expected color 'ff0000', got '%s'", input.Color)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateLabel("owner", "repo", "bug", "bug-renamed", "ff0000", "New description")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestUpdateLabel_LabelNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Don't populate label ID - label not found
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateLabel("owner", "repo", "nonexistent", "new-name", "ff0000", "")

	if err == nil {
		t.Fatal("Expected error when label not found")
	}
	if !strings.Contains(err.Error(), "failed to get label ID") {
		t.Errorf("Expected 'failed to get label ID' error, got: %v", err)
	}
}

func TestUpdateLabel_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("permission denied")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.UpdateLabel("owner", "repo", "bug", "new-name", "ff0000", "")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to update label") {
		t.Errorf("Expected 'failed to update label' error, got: %v", err)
	}
}

// ============================================================================
// getUserID Tests
// ============================================================================

func TestGetUserID_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetUserID" {
				v := reflect.ValueOf(query).Elem()
				user := v.FieldByName("User")
				user.FieldByName("ID").SetString("user-123")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	userID, err := client.getUserID("testuser")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if userID != "user-123" {
		t.Errorf("Expected user ID 'user-123', got '%s'", userID)
	}
}

func TestGetUserID_UserNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Don't populate user ID - user not found
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.getUserID("nonexistent")

	if err == nil {
		t.Fatal("Expected error when user not found")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("Expected 'not found' error, got: %v", err)
	}
}

func TestGetUserID_QueryError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("network error")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.getUserID("testuser")

	if err == nil {
		t.Fatal("Expected error when query fails")
	}
	if !strings.Contains(err.Error(), "failed to get user ID") {
		t.Errorf("Expected 'failed to get user ID' error, got: %v", err)
	}
}

// ============================================================================
// getMilestoneID Tests
// ============================================================================

func TestGetMilestoneID_ByTitle(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetMilestones" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				milestones := repo.FieldByName("Milestones")
				nodes := milestones.FieldByName("Nodes")

				// Create slice with one milestone
				nodeType := nodes.Type().Elem()
				newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
				newNode := reflect.New(nodeType).Elem()
				newNode.FieldByName("ID").SetString("milestone-123")
				newNode.FieldByName("Title").SetString("v1.0.0")
				newNode.FieldByName("Number").SetInt(1)
				newNodes.Index(0).Set(newNode)
				nodes.Set(newNodes)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	milestoneID, err := client.getMilestoneID("owner", "repo", "v1.0.0")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if milestoneID != "milestone-123" {
		t.Errorf("Expected milestone ID 'milestone-123', got '%s'", milestoneID)
	}
}

func TestGetMilestoneID_ByNumber(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetMilestones" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				milestones := repo.FieldByName("Milestones")
				nodes := milestones.FieldByName("Nodes")

				// Create slice with one milestone
				nodeType := nodes.Type().Elem()
				newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
				newNode := reflect.New(nodeType).Elem()
				newNode.FieldByName("ID").SetString("milestone-456")
				newNode.FieldByName("Title").SetString("Sprint 1")
				newNode.FieldByName("Number").SetInt(5)
				newNodes.Index(0).Set(newNode)
				nodes.Set(newNodes)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	milestoneID, err := client.getMilestoneID("owner", "repo", "5")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if milestoneID != "milestone-456" {
		t.Errorf("Expected milestone ID 'milestone-456', got '%s'", milestoneID)
	}
}

func TestGetMilestoneID_NotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			// Return empty milestones
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.getMilestoneID("owner", "repo", "nonexistent")

	if err == nil {
		t.Fatal("Expected error when milestone not found")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("Expected 'not found' error, got: %v", err)
	}
}

func TestGetMilestoneID_QueryError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("network error")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.getMilestoneID("owner", "repo", "v1.0.0")

	if err == nil {
		t.Fatal("Expected error when query fails")
	}
	if !strings.Contains(err.Error(), "failed to get milestones") {
		t.Errorf("Expected 'failed to get milestones' error, got: %v", err)
	}
}

// ============================================================================
// CreateIssueWithOptions Tests
// ============================================================================

func TestCreateIssueWithOptions_GetRepositoryIDError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return errors.New("repo not found")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "")

	if err == nil {
		t.Fatal("Expected error when getRepositoryID fails")
	}
}

func TestCreateIssueWithOptions_BasicSuccess(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "CreateIssue" {
				t.Errorf("Expected mutation name 'CreateIssue', got '%s'", name)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	issue, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if issue == nil {
		t.Fatal("Expected issue to be returned")
	}
}

func TestCreateIssueWithOptions_WithAssignees(t *testing.T) {
	queryCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			queryCount++
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			if name == "GetUserID" {
				v := reflect.ValueOf(query).Elem()
				user := v.FieldByName("User")
				user.FieldByName("ID").SetString("user-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, []string{"testuser"}, "")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestCreateIssueWithOptions_WithMilestone(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			if name == "GetMilestones" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				milestones := repo.FieldByName("Milestones")
				nodes := milestones.FieldByName("Nodes")

				nodeType := nodes.Type().Elem()
				newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
				newNode := reflect.New(nodeType).Elem()
				newNode.FieldByName("ID").SetString("milestone-123")
				newNode.FieldByName("Title").SetString("v1.0.0")
				newNode.FieldByName("Number").SetInt(1)
				newNodes.Index(0).Set(newNode)
				nodes.Set(newNodes)
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "v1.0.0")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestCreateIssueWithOptions_MilestoneNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			// Don't populate milestones - not found
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	// Should succeed but print a warning
	_, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "nonexistent")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestCreateIssueWithOptions_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				repo.FieldByName("ID").SetString("repo-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("create issue failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to create issue") {
		t.Errorf("Expected 'failed to create issue' error, got: %v", err)
	}
}

// captureMilestoneStdout runs fn with os.Stdout redirected to a pipe and returns
// what was written, so a test can assert create's stdout stays clean (#969).
func captureMilestoneStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// setMilestoneNodes fills the GetMilestones query result with the given
// milestones (each {id, title, number}) and its page info.
func setMilestoneNodes(query interface{}, nodes [][3]string, hasNext bool, endCursor string) {
	milestones := reflect.ValueOf(query).Elem().FieldByName("Repository").FieldByName("Milestones")
	field := milestones.FieldByName("Nodes")
	slice := reflect.MakeSlice(field.Type(), len(nodes), len(nodes))
	for i, n := range nodes {
		node := slice.Index(i)
		node.FieldByName("ID").SetString(n[0])
		node.FieldByName("Title").SetString(n[1])
		num := 0
		_, _ = fmt.Sscanf(n[2], "%d", &num)
		node.FieldByName("Number").SetInt(int64(num))
	}
	field.Set(slice)
	pi := milestones.FieldByName("PageInfo")
	if !pi.IsValid() {
		return
	}
	pi.FieldByName("HasNextPage").SetBool(hasNext)
	pi.FieldByName("EndCursor").SetString(endCursor)
}

func TestCreateIssueWithOptions_MilestoneLookupErrorIsReturned(t *testing.T) {
	// #969: a lookup failure that is not "not found" (auth, rate limit, network)
	// must be returned, not reported on stdout as "not found" with the issue
	// created anyway.
	var mutateCalled bool
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				reflect.ValueOf(query).Elem().FieldByName("Repository").FieldByName("ID").SetString("repo-123")
				return nil
			}
			if name == "GetMilestones" {
				return errors.New("API rate limit exceeded")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			mutateCalled = true
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	var warnings bytes.Buffer
	client.warnOut = &warnings

	var err error
	stdout := captureMilestoneStdout(t, func() {
		_, err = client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "v1.0.0")
	})

	if err == nil {
		t.Fatal("expected the milestone lookup error to be returned, got nil")
	}
	if !strings.Contains(err.Error(), "API rate limit exceeded") {
		t.Errorf("expected the underlying lookup error, got: %v", err)
	}
	if stdout != "" {
		t.Errorf("expected nothing on stdout, got %q", stdout)
	}
	if mutateCalled {
		t.Error("expected no issue to be created when the milestone lookup fails")
	}
}

func TestCreateIssueWithOptions_MilestoneNotFoundWarnsToWarnWriter(t *testing.T) {
	// #969: a missing milestone still warns and creates the issue, but the
	// warning goes to the client's warning writer, never stdout.
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetRepositoryID" {
				reflect.ValueOf(query).Elem().FieldByName("Repository").FieldByName("ID").SetString("repo-123")
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	var warnings bytes.Buffer
	client.warnOut = &warnings

	var err error
	stdout := captureMilestoneStdout(t, func() {
		_, err = client.CreateIssueWithOptions("owner", "repo", "title", "body", nil, nil, "nonexistent")
	})

	if err != nil {
		t.Fatalf("expected creation to proceed for a missing milestone, got: %v", err)
	}
	if stdout != "" {
		t.Errorf("expected nothing on stdout, got %q", stdout)
	}
	if !strings.Contains(warnings.String(), `milestone "nonexistent" not found`) {
		t.Errorf("expected the not-found warning on the warning writer, got %q", warnings.String())
	}
}

func TestGetMilestoneID_FindsMilestoneOnSecondPage(t *testing.T) {
	// #969: an open milestone beyond the first 100 must be found by paging.
	var calls int
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name != "GetMilestones" {
				return nil
			}
			calls++
			cursor, _ := variables["cursor"].(graphql.String)
			if cursor == "" {
				setMilestoneNodes(query, [][3]string{{"M_1", "v1.0.0", "1"}}, true, "page1")
				return nil
			}
			if cursor != "page1" {
				t.Errorf("expected the second request to use cursor page1, got %q", cursor)
			}
			setMilestoneNodes(query, [][3]string{{"M_101", "v2.0.0", "101"}}, false, "")
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	id, err := client.getMilestoneID("owner", "repo", "v2.0.0")
	if err != nil {
		t.Fatalf("expected the second-page milestone to be found, got: %v", err)
	}
	if id != "M_101" {
		t.Errorf("expected milestone ID M_101, got %q", id)
	}
	if calls != 2 {
		t.Errorf("expected 2 paged requests, got %d", calls)
	}
}

// #975: a milestone page that reports hasNextPage with an empty or unchanged
// endCursor is a stalled connection, not a missing milestone. It returns
// errPaginationStalled (which CreateIssue treats as fatal, before its
// mutation) rather than looping or claiming "not found".
func TestGetMilestoneID_StalledCursorReturnsError(t *testing.T) {
	tests := []struct {
		name      string
		endCursor string
		wantCalls int
	}{
		{"empty endCursor", "", 1},
		{"unchanged endCursor", "page1", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			mock := &mockGraphQLClient{
				queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
					if name != "GetMilestones" {
						return nil
					}
					calls++
					if calls > 10 {
						return errors.New("pagination loop did not stop")
					}
					setMilestoneNodes(query, [][3]string{{"M_1", "v1.0.0", "1"}}, true, tt.endCursor)
					return nil
				},
			}
			client := NewClientWithGraphQL(mock)

			_, err := client.getMilestoneID("owner", "repo", "v2.0.0")
			if !errors.Is(err, errPaginationStalled) {
				t.Fatalf("expected errPaginationStalled, got %v", err)
			}
			// #1022: the stall error names the operation, like a fetch error.
			if want := "failed to get milestones"; !strings.Contains(err.Error(), want) {
				t.Errorf("stall error lacks context %q: %v", want, err)
			}
			var notFound *milestoneNotFoundError
			if errors.As(err, &notFound) {
				t.Error("a stalled connection must not be reported as a missing milestone")
			}
			if calls != tt.wantCalls {
				t.Errorf("expected %d requests, got %d", tt.wantCalls, calls)
			}
		})
	}
}

// ============================================================================
// DeleteProjectField Tests
// ============================================================================

func TestDeleteProjectField_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "DeleteProjectV2Field" {
				t.Errorf("Expected mutation name 'DeleteProjectV2Field', got '%s'", name)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.DeleteProjectField("FIELD_123")

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}
}

func TestDeleteProjectField_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("cannot delete built-in field")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.DeleteProjectField("FIELD_123")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to delete project field") {
		t.Errorf("Expected 'failed to delete project field' error, got: %v", err)
	}
}

func TestDeleteProjectField_InputVariables(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			input, ok := variables["input"].(DeleteProjectV2FieldInput)
			if !ok {
				t.Fatal("Expected input to be DeleteProjectV2FieldInput type")
			}
			if input.FieldID != "FIELD_ABC" {
				t.Errorf("Expected FieldID 'FIELD_ABC', got '%s'", input.FieldID)
			}
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	_ = client.DeleteProjectField("FIELD_ABC")
}

func TestDeleteProjectField_EmptyFieldID(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			t.Error("Mutation should not be called with empty field ID")
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	err := client.DeleteProjectField("")
	if err == nil {
		t.Error("Expected error for empty field ID")
	}
	if err != nil && !strings.Contains(err.Error(), "field ID is required") {
		t.Errorf("Expected 'field ID is required' error, got: %v", err)
	}
}

// ============================================================================
// resolveLabelIDs Tests
// ============================================================================

func TestResolveLabelIDs_FoundLabels(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				label.FieldByName("ID").SetString("label-123")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	client.rawGQL = &mockRawGraphQL{response: []byte(`{"data":{"repository":{}}}`)}
	ids, err := client.resolveLabelIDs("owner", "repo", []string{"bug"})

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("Expected 1 label ID, got %d", len(ids))
	}
}

func TestResolveLabelIDs_AutoCreatesStandardLabel(t *testing.T) {
	queryCallCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			queryCallCount++
			if name == "GetLabelID" {
				v := reflect.ValueOf(query).Elem()
				repo := v.FieldByName("Repository")
				label := repo.FieldByName("Label")
				if queryCallCount > 1 {
					// After creation, return the label ID
					label.FieldByName("ID").SetString("label-bug-123")
				}
				// First call returns empty ID (label not found)
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name == "CreateLabel" {
				input := variables["input"].(CreateLabelInput)
				if string(input.Name) != "bug" {
					t.Errorf("Expected label name 'bug', got '%s'", input.Name)
				}
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	client.rawGQL = &mockRawGraphQL{response: []byte(`{"data":{"repository":{}}}`)}
	ids, err := client.resolveLabelIDs("owner", "repo", []string{"bug"})

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("Expected 1 label ID, got %d", len(ids))
	}
}

func TestResolveLabelIDs_ErrorsForNonStandardLabel(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	client.rawGQL = &mockRawGraphQL{response: []byte(`{"data":{"repository":{}}}`)}
	_, err := client.resolveLabelIDs("owner", "repo", []string{"custom-nonexistent"})

	if err == nil {
		t.Fatal("Expected error for non-standard label")
	}
	if !strings.Contains(err.Error(), "is not a standard label") {
		t.Errorf("Expected 'is not a standard label' error, got: %v", err)
	}
}

// ============================================================================
// GetProjectItemID Pagination Tests
// ============================================================================

func TestGetProjectItemID_Pagination_FindsItemOnPage2(t *testing.T) {
	callCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetProjectItems" {
				callCount++
				v := reflect.ValueOf(query).Elem()
				node := v.FieldByName("Node")
				projectV2 := node.FieldByName("ProjectV2")
				items := projectV2.FieldByName("Items")
				nodes := items.FieldByName("Nodes")
				pageInfoField := items.FieldByName("PageInfo")

				nodeType := nodes.Type().Elem()

				if callCount == 1 {
					// Page 1: item with different issue ID, hasNextPage=true
					newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
					n1 := reflect.New(nodeType).Elem()
					n1.FieldByName("ID").SetString("item-1")
					content1 := n1.FieldByName("Content")
					issue1 := content1.FieldByName("Issue")
					issue1.FieldByName("ID").SetString("issue-AAA")
					newNodes.Index(0).Set(n1)
					nodes.Set(newNodes)

					pageInfoField.FieldByName("HasNextPage").SetBool(true)
					pageInfoField.FieldByName("EndCursor").SetString("cursor-1")
				} else if callCount == 2 {
					// Page 2: target item, hasNextPage=false
					newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
					n2 := reflect.New(nodeType).Elem()
					n2.FieldByName("ID").SetString("item-2")
					content2 := n2.FieldByName("Content")
					issue2 := content2.FieldByName("Issue")
					issue2.FieldByName("ID").SetString("issue-BBB")
					newNodes.Index(0).Set(n2)
					nodes.Set(newNodes)

					pageInfoField.FieldByName("HasNextPage").SetBool(false)
					pageInfoField.FieldByName("EndCursor").SetString("")
				}
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	itemID, err := client.GetProjectItemID("proj-123", "issue-BBB")

	if err != nil {
		t.Fatalf("Expected to find item on page 2, got error: %v", err)
	}
	if itemID != "item-2" {
		t.Errorf("Expected item ID 'item-2', got '%s'", itemID)
	}
	if callCount != 2 {
		t.Errorf("Expected 2 API calls (pagination), got %d", callCount)
	}
}

// #975: GetProjectItemID keeps its cursor as a *graphql.String; an unchanged
// endCursor with hasNextPage must stop with errPaginationStalled.
func TestGetProjectItemID_UnchangedCursorReturnsError(t *testing.T) {
	callCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name != "GetProjectItems" {
				return nil
			}
			callCount++
			if callCount > 10 {
				return errors.New("pagination loop did not stop")
			}
			items := reflect.ValueOf(query).Elem().FieldByName("Node").FieldByName("ProjectV2").FieldByName("Items")
			pageInfo := items.FieldByName("PageInfo")
			pageInfo.FieldByName("HasNextPage").SetBool(true)
			pageInfo.FieldByName("EndCursor").SetString("cursor-1")
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	_, err := client.GetProjectItemID("proj-123", "issue-BBB")
	if !errors.Is(err, errPaginationStalled) {
		t.Fatalf("Expected errPaginationStalled, got %v", err)
	}
	// #1022: the stall error names the operation, like a fetch error.
	if want := "failed to get project items"; !strings.Contains(err.Error(), want) {
		t.Errorf("stall error lacks context %q: %v", want, err)
	}
	if callCount != 2 {
		t.Errorf("Expected the loop to stop on the second page, got %d calls", callCount)
	}
}

func TestGetProjectItemID_FindsItemOnPage1(t *testing.T) {
	callCount := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetProjectItems" {
				callCount++
				v := reflect.ValueOf(query).Elem()
				node := v.FieldByName("Node")
				projectV2 := node.FieldByName("ProjectV2")
				items := projectV2.FieldByName("Items")
				nodes := items.FieldByName("Nodes")
				pageInfoField := items.FieldByName("PageInfo")

				nodeType := nodes.Type().Elem()

				newNodes := reflect.MakeSlice(nodes.Type(), 1, 1)
				n1 := reflect.New(nodeType).Elem()
				n1.FieldByName("ID").SetString("item-1")
				content1 := n1.FieldByName("Content")
				issue1 := content1.FieldByName("Issue")
				issue1.FieldByName("ID").SetString("issue-AAA")
				newNodes.Index(0).Set(n1)
				nodes.Set(newNodes)

				pageInfoField.FieldByName("HasNextPage").SetBool(false)
				pageInfoField.FieldByName("EndCursor").SetString("")
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	itemID, err := client.GetProjectItemID("proj-123", "issue-AAA")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if itemID != "item-1" {
		t.Errorf("Expected item ID 'item-1', got '%s'", itemID)
	}
	if callCount != 1 {
		t.Errorf("Expected 1 API call, got %d", callCount)
	}
}

// ============================================================================
// LinkProjectToRepository Tests
// ============================================================================

func TestLinkProjectToRepository_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "LinkProjectV2ToRepository" {
				t.Errorf("Expected mutation name 'LinkProjectV2ToRepository', got '%s'", name)
			}

			// Verify input type is LinkProjectV2ToRepositoryInput (not anonymous struct)
			input, ok := variables["input"].(LinkProjectV2ToRepositoryInput)
			if !ok {
				t.Fatal("Expected LinkProjectV2ToRepositoryInput type in variables, got anonymous struct")
			}
			if input.ProjectID.(string) != "project-123" {
				t.Errorf("Expected ProjectID 'project-123', got '%v'", input.ProjectID)
			}
			if input.RepositoryID.(string) != "repo-456" {
				t.Errorf("Expected RepositoryID 'repo-456', got '%v'", input.RepositoryID)
			}
			return nil
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.LinkProjectToRepository("project-123", "repo-456")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
}

func TestLinkProjectToRepository_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("mutation failed")
		},
	}

	client := NewClientWithGraphQL(mock)
	err := client.LinkProjectToRepository("project-123", "repo-456")

	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to link repository to project") {
		t.Errorf("Expected 'failed to link repository to project' in error, got: %v", err)
	}
}

// ============================================================================
// DeleteProject Tests
// ============================================================================

func TestDeleteProject_Success(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "DeleteProjectV2" {
				t.Errorf("Expected mutation name 'DeleteProjectV2', got '%s'", name)
			}
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	if err := client.DeleteProject("PVT_abc"); err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}
}

func TestDeleteProject_EmptyProjectID(t *testing.T) {
	client := NewClientWithGraphQL(&mockGraphQLClient{})
	err := client.DeleteProject("")
	if err == nil {
		t.Fatal("Expected error for empty project ID, got nil")
	}
}

func TestDeleteProject_MutationError(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("project not found")
		},
	}
	client := NewClientWithGraphQL(mock)
	err := client.DeleteProject("PVT_missing")
	if err == nil {
		t.Fatal("Expected error when mutation fails")
	}
	if !strings.Contains(err.Error(), "failed to delete project") {
		t.Errorf("Expected wrapper 'failed to delete project', got: %v", err)
	}
}

func TestDeleteProject_InputVariables(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			input, ok := variables["input"].(DeleteProjectV2Input)
			if !ok {
				t.Fatal("Expected input to be DeleteProjectV2Input type")
			}
			if input.ProjectID != "PVT_xyz" {
				t.Errorf("Expected ProjectID 'PVT_xyz', got '%s'", input.ProjectID)
			}
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	_ = client.DeleteProject("PVT_xyz")
}

// ============================================================================
// Zero-value field update serialization (#857)
// ============================================================================
//
// ProjectV2FieldValue previously used value types with `omitempty`, so a NUMBER
// set to 0 or a TEXT set to "" marshaled as `"value":{}` — the intended value
// was silently dropped. Pointer members fix this: an intentionally-set zero is a
// non-nil pointer and serializes; an unset member stays nil and is omitted.

func TestSetNumberField_ZeroValueSerializes(t *testing.T) {
	var captured map[string]interface{}
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			captured = variables
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	if err := client.setNumberField("proj", "item", "field", "0"); err != nil {
		t.Fatalf("setNumberField(0) error = %v", err)
	}

	data, err := json.Marshal(captured["input"])
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	got := string(data)
	if !strings.Contains(got, `"number":0`) {
		t.Errorf("expected the zero NUMBER value to serialize, got %s", got)
	}
	if strings.Contains(got, `"value":{}`) {
		t.Errorf("value object was dropped to empty (omitempty bug): %s", got)
	}
}

func TestSetTextField_EmptyValueSerializes(t *testing.T) {
	var captured map[string]interface{}
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			captured = variables
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	if err := client.setTextField("proj", "item", "field", ""); err != nil {
		t.Fatalf("setTextField(\"\") error = %v", err)
	}

	data, err := json.Marshal(captured["input"])
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	got := string(data)
	if !strings.Contains(got, `"text":""`) {
		t.Errorf("expected the empty TEXT value to serialize, got %s", got)
	}
	if strings.Contains(got, `"value":{}`) {
		t.Errorf("value object was dropped to empty (omitempty bug): %s", got)
	}
}

// marshalCapturedInput returns the JSON the wire would carry for the "input"
// variable of the one mutation fn sends, so `omitempty` is in effect.
func marshalCapturedInput(t *testing.T, labelID string, fn func(c *Client) error) string {
	t.Helper()
	var captured map[string]interface{}
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name == "GetLabelID" {
				reflect.ValueOf(query).Elem().FieldByName("Repository").
					FieldByName("Label").FieldByName("ID").SetString(labelID)
			}
			return nil
		},
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			captured = variables
			return nil
		},
	}
	if err := fn(NewClientWithGraphQL(mock)); err != nil {
		t.Fatalf("mutation error = %v", err)
	}
	data, err := json.Marshal(captured["input"])
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	return string(data)
}

// An explicitly empty label description must reach the wire as "" (#1030):
// `omitempty` on a value-typed Description dropped it from the input. This
// asserts the serialized input only, not what the server does with it.
func TestUpdateLabel_EmptyDescriptionSerializes(t *testing.T) {
	got := marshalCapturedInput(t, "label-123", func(c *Client) error {
		return c.UpdateLabel("owner", "repo", "bug", "bug", "ff0000", "")
	})
	if !strings.Contains(got, `"description":""`) {
		t.Errorf("expected the empty description to serialize, got %s", got)
	}
}

// An empty issue body must reach the wire as "" (#1030) rather than be dropped
// by `omitempty`. This asserts the serialized input only, not what the server
// does with it.
func TestUpdateIssueBody_EmptyBodySerializes(t *testing.T) {
	got := marshalCapturedInput(t, "", func(c *Client) error {
		return c.UpdateIssueBody("issue-789", "")
	})
	if !strings.Contains(got, `"body":""`) {
		t.Errorf("expected the empty body to serialize, got %s", got)
	}
}

// Pointer members must not start emitting the member the caller did not set:
// a body update carries no title, and a title update carries no body.
func TestUpdateIssue_UnsetMemberOmitted(t *testing.T) {
	body := marshalCapturedInput(t, "", func(c *Client) error {
		return c.UpdateIssueBody("issue-789", "new body")
	})
	if body != `{"id":"issue-789","body":"new body"}` {
		t.Errorf("body update should carry only id and body, got %s", body)
	}
	title := marshalCapturedInput(t, "", func(c *Client) error {
		return c.UpdateIssueTitle("issue-789", "new title")
	})
	if title != `{"id":"issue-789","title":"new title"}` {
		t.Errorf("title update should carry only id and title, got %s", title)
	}
}

// TestSetNumberField_UnsetMembersOmitted guards that the pointer change does not
// start emitting the other members: setting a NUMBER must not carry text/date/etc.
func TestSetNumberField_UnsetMembersOmitted(t *testing.T) {
	var captured map[string]interface{}
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			captured = variables
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	if err := client.setNumberField("proj", "item", "field", "5"); err != nil {
		t.Fatalf("setNumberField(5) error = %v", err)
	}
	data, _ := json.Marshal(captured["input"])
	got := string(data)
	for _, unwanted := range []string{`"text"`, `"date"`, `"singleSelectOptionId"`, `"iterationId"`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unset member %s leaked into the mutation: %s", unwanted, got)
		}
	}
}

// TestSingleAndBatchZeroValueEquivalent covers AC3: the single-item path and the
// batch path must serialize a zero NUMBER identically (`"value":{"number":0}`).
func TestSingleAndBatchZeroValueEquivalent(t *testing.T) {
	// Single path: capture the marshaled value object.
	var captured map[string]interface{}
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			captured = variables
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)
	if err := client.setNumberField("proj", "item", "field", "0"); err != nil {
		t.Fatalf("setNumberField(0) error = %v", err)
	}
	singleData, _ := json.Marshal(captured["input"])
	if !strings.Contains(string(singleData), `"value":{"number":0}`) {
		t.Errorf("single path did not serialize value:{number:0}, got %s", singleData)
	}

	// Batch path: build the request for the same zero NUMBER update.
	_, batchBody, err := buildBatchMutationRequest("proj", []FieldUpdate{
		{ItemID: "item", fieldID: "field", dataType: "NUMBER", Value: "0"},
	})
	if err != nil {
		t.Fatalf("buildBatchMutationRequest error = %v", err)
	}
	if !strings.Contains(batchBody, `"value":{"number":0}`) {
		t.Errorf("batch path did not serialize value:{number:0}, got %s", batchBody)
	}
}

// TestParseBatchMutationResponse_IntegerPathSegment covers #861 case 1 for the
// mutations batch parser: an integer path segment must not abort the parse, and
// the alias-keyed error must still attribute to the right update.
func TestParseBatchMutationResponse_IntegerPathSegment(t *testing.T) {
	updates := []FieldUpdate{
		{ItemID: "item-0", FieldName: "Status"},
		{ItemID: "item-1", FieldName: "Priority"},
	}
	output := []byte(`{
		"data": { "u1": { "projectV2Item": { "id": "item-1" } } },
		"errors": [
			{"message": "field update failed", "path": ["u0", "projectV2Item", 0, "field"]}
		]
	}`)

	results, err := parseBatchMutationResponse(output, updates)
	if err != nil {
		t.Fatalf("integer path segment must not abort the parse, got: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0].Success {
		t.Errorf("expected update u0 to be marked failed via its aliased error")
	}
	if results[0].Error != "field update failed" {
		t.Errorf("expected u0 error to be attributed, got %q", results[0].Error)
	}
	if !results[1].Success {
		t.Errorf("expected update u1 to succeed")
	}
}

// TestParseBatchMutationResponse_NullOrMissingAliasIsFailure covers #966: an
// update counts as successful only when its alias holds a non-null value and
// no error is scoped to it. A null alias, a missing alias with no errors, and
// top-level {} or null bodies must report every affected update as failed.
func TestParseBatchMutationResponse_NullOrMissingAliasIsFailure(t *testing.T) {
	updates := []FieldUpdate{
		{ItemID: "item-0", FieldName: "Status"},
		{ItemID: "item-1", FieldName: "Priority"},
	}

	tests := []struct {
		name        string
		body        string
		wantSuccess []bool
	}{
		{
			name:        "null alias value fails, non-null alias succeeds",
			body:        `{"data": {"u0": null, "u1": {"projectV2Item": {"id": "item-1"}}}}`,
			wantSuccess: []bool{false, true},
		},
		{
			name:        "missing alias with no errors fails",
			body:        `{"data": {"u1": {"projectV2Item": {"id": "item-1"}}}}`,
			wantSuccess: []bool{false, true},
		},
		{
			name:        "top-level empty object fails every update",
			body:        `{}`,
			wantSuccess: []bool{false, false},
		},
		{
			name:        "top-level null fails every update",
			body:        `null`,
			wantSuccess: []bool{false, false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results, err := parseBatchMutationResponse([]byte(tt.body), updates)
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if len(results) != len(updates) {
				t.Fatalf("expected %d results, got %d", len(updates), len(results))
			}
			for i, want := range tt.wantSuccess {
				if results[i].Success != want {
					t.Errorf("update u%d Success = %v, want %v", i, results[i].Success, want)
				}
				if !want && results[i].Error == "" {
					t.Errorf("update u%d failed without an error message", i)
				}
			}
		})
	}
}

// #949: an update alias with neither data nor its own error reports
// "no result returned for update", not a sibling alias's path-scoped error.
func TestParseBatchMutationResponse_SiblingPathErrorNotInherited(t *testing.T) {
	updates := []FieldUpdate{
		{ItemID: "item-0", FieldName: "Status"},
		{ItemID: "item-1", FieldName: "Priority"},
	}
	body := []byte(`{
		"data": {"u0": null},
		"errors": [{"message": "Field value is invalid", "path": ["u0"]}]
	}`)
	results, err := parseBatchMutationResponse(body, updates)
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if results[0].Success || results[0].Error != "Field value is invalid" {
		t.Errorf("u0 = %+v, want failure with its own path-scoped error", results[0])
	}
	if results[1].Success || results[1].Error != "no result returned for update" {
		t.Errorf("u1 = %+v, want failure %q, not u0's message", results[1], "no result returned for update")
	}
}

// ============================================================================
// #917: UpdateProjectFieldOptions
// ============================================================================

func TestUpdateProjectFieldOptions_PayloadRoundTripsEveryOption(t *testing.T) {
	var captured map[string]interface{}
	var opName string
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			opName = name
			captured = variables
			return json.Unmarshal([]byte(`{"updateProjectV2Field":{"projectV2Field":{"projectV2SingleSelectField":
				{"id":"F1","name":"Status","options":[
					{"id":"o1","name":"Backlog","color":"BLUE","description":""},
					{"id":"o9","name":"Up next","color":"ORANGE","description":"Queued"}]}}}}`), mutation)
		},
	}
	client := NewClientWithGraphQL(mock)

	options, err := client.UpdateProjectFieldOptions("F1", []FieldOptionUpdate{
		{ID: "o1", Name: "Backlog", Color: "BLUE", Description: ""},
		{Name: "Up next", Color: "ORANGE", Description: "Queued"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if opName != "UpdateProjectV2Field" {
		t.Errorf("operation = %q, want UpdateProjectV2Field", opName)
	}

	raw, err := json.Marshal(captured["input"])
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	var input struct {
		FieldID string                   `json:"fieldId"`
		Options []map[string]interface{} `json:"singleSelectOptions"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatalf("decode input: %v", err)
	}
	if input.FieldID != "F1" || len(input.Options) != 2 {
		t.Fatalf("input = %s", raw)
	}
	existing, added := input.Options[0], input.Options[1]
	if existing["id"] != "o1" {
		t.Errorf("existing option must carry its id, got %v", existing)
	}
	if desc, present := existing["description"]; !present || desc != "" {
		t.Errorf("empty description must be sent as \"\", not omitted: %s", raw)
	}
	if existing["color"] != "BLUE" || existing["name"] != "Backlog" {
		t.Errorf("existing option name/color not round-tripped: %v", existing)
	}
	if _, present := added["id"]; present {
		t.Errorf("a new option must not send an id: %v", added)
	}

	want := []FieldOption{{ID: "o1", Name: "Backlog", Color: "BLUE"}, {ID: "o9", Name: "Up next", Color: "ORANGE", Description: "Queued"}}
	if !reflect.DeepEqual(options, want) {
		t.Errorf("returned options = %+v, want %+v", options, want)
	}
}

func TestUpdateProjectFieldOptions_Errors(t *testing.T) {
	client := NewClientWithGraphQL(&mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("boom")
		},
	})
	if _, err := client.UpdateProjectFieldOptions("F1", []FieldOptionUpdate{{Name: "A", Color: "GRAY"}}); err == nil ||
		!strings.Contains(err.Error(), "failed to update field options") {
		t.Errorf("expected wrapped mutation error, got %v", err)
	}
	if _, err := client.UpdateProjectFieldOptions("", []FieldOptionUpdate{{Name: "A", Color: "GRAY"}}); err == nil {
		t.Error("expected error for empty field ID")
	}
	// An empty list would clear every option on the field.
	if _, err := client.UpdateProjectFieldOptions("F1", nil); err == nil {
		t.Error("expected error for an empty option list")
	}
}

// ============================================================================
// #918: BatchAddIssuesToProject
// ============================================================================

func TestBuildBatchAddRequest_Structure(t *testing.T) {
	mutation, body, err := buildBatchAddRequest("PVT_proj", []string{"I_a", "I_b"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, want := range []string{
		"mutation BatchAddItems(",
		"$input0: AddProjectV2ItemByIdInput!",
		"$input1: AddProjectV2ItemByIdInput!",
		"a0: addProjectV2ItemById(input: $input0) { item { id } }",
		"a1: addProjectV2ItemById(input: $input1) { item { id } }",
	} {
		if !strings.Contains(mutation, want) {
			t.Errorf("mutation missing %q:\n%s", want, mutation)
		}
	}

	var parsed struct {
		Query     string                       `json:"query"`
		Variables map[string]map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if parsed.Query != mutation {
		t.Error("body query should be the built mutation")
	}
	if got := parsed.Variables["input1"]; got["projectId"] != "PVT_proj" || got["contentId"] != "I_b" {
		t.Errorf("input1 = %v, want projectId PVT_proj, contentId I_b", got)
	}
}

func TestBuildBatchAddRequest_EmptyAndInvalid(t *testing.T) {
	mutation, body, err := buildBatchAddRequest("PVT_proj", nil)
	if err != nil || mutation != "" || body != "" {
		t.Errorf("empty input should build nothing, got %q %q %v", mutation, body, err)
	}
	if _, _, err := buildBatchAddRequest("PVT_proj", []string{"I_ok", "bad id"}); err == nil {
		t.Error("expected node ID validation error")
	}
}

func TestParseBatchAddResponse_PerAliasErrors(t *testing.T) {
	issueIDs := []string{"I_a", "I_b", "I_c"}
	output := []byte(`{
		"data": {
			"a0": {"item": {"id": "PVTI_a"}},
			"a1": null,
			"a2": {"item": {"id": "PVTI_c"}}
		},
		"errors": [{"message": "Could not resolve to a node", "path": ["a1"]}]
	}`)

	results, err := parseBatchAddResponse(output, issueIDs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	if !results[0].Success || results[0].ItemID != "PVTI_a" || results[0].IssueID != "I_a" {
		t.Errorf("a0 = %+v, want success with PVTI_a", results[0])
	}
	if results[1].Success || results[1].Error != "Could not resolve to a node" || results[1].ItemID != "" {
		t.Errorf("a1 = %+v, want failure attributed to its alias", results[1])
	}
	if !results[2].Success || results[2].ItemID != "PVTI_c" {
		t.Errorf("a2 = %+v, want success with PVTI_c", results[2])
	}
}

func TestParseBatchAddResponse_MissingItemWithoutAliasError(t *testing.T) {
	// An alias with no item and no alias-scoped error must not pass for success:
	// without an item ID the caller cannot set fields on it.
	output := []byte(`{"data": {"a0": null}, "errors": [{"message": "something went wrong"}]}`)
	results, err := parseBatchAddResponse(output, []string{"I_a"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results[0].Success || results[0].Error != "something went wrong" {
		t.Errorf("expected failure carrying the unscoped error, got %+v", results[0])
	}

	results, err = parseBatchAddResponse([]byte(`{"data": {}}`), []string{"I_a"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results[0].Success || results[0].Error == "" {
		t.Errorf("expected failure with an explanatory error when no item returned, got %+v", results[0])
	}

	if _, err := parseBatchAddResponse([]byte(`not json`), []string{"I_a"}); err == nil {
		t.Error("expected parse error for invalid JSON")
	}
}

// #949: an add alias with neither data nor its own error reports
// "no project item returned", not a sibling alias's path-scoped error.
func TestParseBatchAddResponse_SiblingPathErrorNotInherited(t *testing.T) {
	output := []byte(`{
		"data": {"a0": null},
		"errors": [{"message": "Could not resolve to a node", "path": ["a0"]}]
	}`)
	results, err := parseBatchAddResponse(output, []string{"I_a", "I_b"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results[0].Success || results[0].Error != "Could not resolve to a node" {
		t.Errorf("a0 = %+v, want failure with its own path-scoped error", results[0])
	}
	if results[1].Success || results[1].Error != "no project item returned" {
		t.Errorf("a1 = %+v, want failure %q, not a0's message", results[1], "no project item returned")
	}
}

// #945: batched addSubIssue.

func TestBuildBatchAddSubIssuesRequest_Structure(t *testing.T) {
	mutation, body, err := buildBatchAddSubIssuesRequest("I_parent", []string{"I_a", "I_b"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"mutation BatchAddSubIssues(",
		"$input0: AddSubIssueInput!",
		"$input1: AddSubIssueInput!",
		"a0: addSubIssue(input: $input0) { subIssue { id } }",
		"a1: addSubIssue(input: $input1) { subIssue { id } }",
	} {
		if !strings.Contains(mutation, want) {
			t.Errorf("mutation missing %q:\n%s", want, mutation)
		}
	}
	var parsed struct {
		Query     string                       `json:"query"`
		Variables map[string]map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if got := parsed.Variables["input1"]; got["issueId"] != "I_parent" || got["subIssueId"] != "I_b" {
		t.Errorf("input1 = %v, want issueId I_parent, subIssueId I_b", got)
	}
}

func TestBuildBatchAddSubIssuesRequest_EmptyAndInvalid(t *testing.T) {
	mutation, body, err := buildBatchAddSubIssuesRequest("I_parent", nil)
	if err != nil || mutation != "" || body != "" {
		t.Errorf("empty input should build nothing, got %q %q %v", mutation, body, err)
	}
	if _, _, err := buildBatchAddSubIssuesRequest("I_parent", []string{"I_ok", "bad id"}); err == nil {
		t.Error("expected child node ID validation error")
	}
	if _, _, err := buildBatchAddSubIssuesRequest("bad parent", []string{"I_ok"}); err == nil {
		t.Error("expected parent node ID validation error")
	}
}

func TestParseBatchAddSubIssuesResponse_PerAliasErrors(t *testing.T) {
	output := []byte(`{
		"data": {"a0": {"subIssue": {"id": "I_a"}}, "a1": null},
		"errors": [{"message": "Issue may not contain duplicate sub-issues", "path": ["a1"]}]
	}`)
	results, err := parseBatchAddSubIssuesResponse(output, []string{"I_a", "I_b"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !results[0].Success || results[0].ChildID != "I_a" {
		t.Errorf("a0 = %+v, want success", results[0])
	}
	if results[1].Success || !strings.Contains(results[1].Error, "duplicate") || results[1].ChildID != "I_b" {
		t.Errorf("a1 = %+v, want failure attributed to its alias", results[1])
	}

	results, err = parseBatchAddSubIssuesResponse([]byte(`{"data": {}}`), []string{"I_a"})
	if err != nil || results[0].Success || results[0].Error == "" {
		t.Errorf("no subIssue returned must be a failure with a reason, got %+v err=%v", results[0], err)
	}
	if _, err := parseBatchAddSubIssuesResponse([]byte(`not json`), []string{"I_a"}); err == nil {
		t.Error("expected parse error for invalid JSON")
	}
}

// #949: an alias with neither data nor its own error must not inherit a
// sibling alias's path-scoped error message.
func TestParseBatchAddSubIssuesResponse_SiblingPathErrorNotInherited(t *testing.T) {
	output := []byte(`{
		"data": {"a0": null},
		"errors": [{"message": "Issue may not contain duplicate sub-issues", "path": ["a0"]}]
	}`)
	results, err := parseBatchAddSubIssuesResponse(output, []string{"I_a", "I_b"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if results[0].Success || !strings.Contains(results[0].Error, "duplicate") {
		t.Errorf("a0 = %+v, want failure with its own path-scoped error", results[0])
	}
	if results[1].Success || results[1].Error != "no sub-issue returned" {
		t.Errorf("a1 = %+v, want failure %q, not a0's message", results[1], "no sub-issue returned")
	}
}

// #949: a request-level error (no path) still explains every alias that
// returned no data, while an alias with its own path-scoped error keeps it.
func TestParseBatchAddSubIssuesResponse_RequestLevelErrorStillApplies(t *testing.T) {
	output := []byte(`{
		"data": {"a0": null},
		"errors": [
			{"message": "Issue may not contain duplicate sub-issues", "path": ["a0"]},
			{"message": "Something went wrong while executing your query"}
		]
	}`)
	results, err := parseBatchAddSubIssuesResponse(output, []string{"I_a", "I_b"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(results[0].Error, "duplicate") {
		t.Errorf("a0 = %+v, want its own path-scoped error", results[0])
	}
	if results[1].Success || results[1].Error != "Something went wrong while executing your query" {
		t.Errorf("a1 = %+v, want the request-level error", results[1])
	}
}

func TestBatchAddSubIssues_OneRequestPer50AndWholeChunkFailure(t *testing.T) {
	childIDs := make([]string, 51)
	firstData := make([]string, 50)
	for i := range childIDs {
		childIDs[i] = fmt.Sprintf("I_%d", i)
	}
	for i := range firstData {
		firstData[i] = fmt.Sprintf(`"a%d": {"subIssue": {"id": "I_%d"}}`, i, i)
	}
	raw := &sequencedRawGraphQL{
		responses: [][]byte{[]byte(`{"data": {` + strings.Join(firstData, ",") + `}}`), nil},
		errs:      []error{nil, errors.New("HTTP 502")},
	}
	client := &Client{rawGQL: raw}

	results, err := client.BatchAddSubIssues("I_parent", childIDs)
	if err != nil {
		t.Fatalf("a failed chunk is reported per child, not as an error: %v", err)
	}
	if len(raw.bodies) != 2 {
		t.Fatalf("51 children should take 2 requests, got %d", len(raw.bodies))
	}
	for i := 0; i < 50; i++ {
		if !results[i].Success {
			t.Fatalf("result %d = %+v, want success", i, results[i])
		}
	}
	if last := results[50]; last.Success || last.ChildID != "I_50" || !strings.Contains(last.Error, "HTTP 502") {
		t.Errorf("child in the failed chunk = %+v, want failure carrying the request error", last)
	}
}

func TestBatchAddSubIssues_Empty(t *testing.T) {
	raw := &sequencedRawGraphQL{}
	client := &Client{rawGQL: raw}
	results, err := client.BatchAddSubIssues("I_parent", nil)
	if err != nil || len(results) != 0 || len(raw.bodies) != 0 {
		t.Errorf("empty input should send nothing, got results=%v err=%v requests=%d", results, err, len(raw.bodies))
	}
}

// ============================================================================
// #974: create-style raw batches are not retried on an ambiguous 5xx
// ============================================================================

// newRetryingClientOver502 wraps a raw doer that always answers 502 in the
// production retrying decorator, so a test sees how many sends a call makes.
func newRetryingClientOver502() (*Client, *sequencedRawGraphQL) {
	bg := &httpStatusError{code: 502, msg: "Bad Gateway"}
	raw := &sequencedRawGraphQL{errs: []error{bg, bg, bg, bg}}
	return &Client{rawGQL: newRetryingRawGraphQL(raw, 3, []time.Duration{time.Millisecond})}, raw
}

func TestBatchAddIssuesToProject_502IsSentOnce(t *testing.T) {
	client, raw := newRetryingClientOver502()

	results, err := client.BatchAddIssuesToProject("PVT_proj", []string{"I_a"})
	if err != nil {
		t.Fatalf("a failed chunk is reported per issue, not as an error: %v", err)
	}
	if len(raw.bodies) != 1 {
		t.Errorf("a create-style batch add must be sent once on a 502, got %d sends", len(raw.bodies))
	}
	if len(results) != 1 || results[0].Success || !strings.Contains(results[0].Error, "Bad Gateway") {
		t.Errorf("results = %+v, want the issue marked failed with the 502", results)
	}
}

func TestBatchAddSubIssues_502IsSentOnce(t *testing.T) {
	client, raw := newRetryingClientOver502()

	results, err := client.BatchAddSubIssues("I_parent", []string{"I_a"})
	if err != nil {
		t.Fatalf("a failed chunk is reported per child, not as an error: %v", err)
	}
	if len(raw.bodies) != 1 {
		t.Errorf("a create-style sub-issue batch must be sent once on a 502, got %d sends", len(raw.bodies))
	}
	if len(results) != 1 || results[0].Success || !strings.Contains(results[0].Error, "Bad Gateway") {
		t.Errorf("results = %+v, want the child marked failed with the 502", results)
	}
}

func TestDoRawGraphQLBodyNonIdempotent_NilClient(t *testing.T) {
	client := &Client{rawGQL: nil}
	if _, err := client.doRawGraphQLBodyNonIdempotent([]byte(`{}`), nil); err == nil {
		t.Fatal("expected error for nil rawGQL")
	}
}

// sequencedRawGraphQL answers DoRawBody calls from a queue and records bodies.
type sequencedRawGraphQL struct {
	responses [][]byte
	errs      []error
	bodies    []string
}

func (s *sequencedRawGraphQL) DoRaw(query string, headers map[string]string) ([]byte, error) {
	return s.DoRawBody([]byte(query), headers)
}

func (s *sequencedRawGraphQL) DoRawBody(body []byte, headers map[string]string) ([]byte, error) {
	i := len(s.bodies)
	s.bodies = append(s.bodies, string(body))
	var resp []byte
	var err error
	if i < len(s.responses) {
		resp = s.responses[i]
	}
	if i < len(s.errs) {
		err = s.errs[i]
	}
	return resp, err
}

func TestBatchAddIssuesToProject_ChunksAndMarksWholeBatchFailure(t *testing.T) {
	issueIDs := make([]string, 51)
	firstData := make([]string, 50)
	for i := range issueIDs {
		issueIDs[i] = fmt.Sprintf("I_%d", i)
	}
	for i := range firstData {
		firstData[i] = fmt.Sprintf(`"a%d": {"item": {"id": "PVTI_%d"}}`, i, i)
	}
	raw := &sequencedRawGraphQL{
		responses: [][]byte{[]byte(`{"data": {` + strings.Join(firstData, ",") + `}}`), nil},
		errs:      []error{nil, errors.New("HTTP 502")},
	}
	client := &Client{rawGQL: raw}

	results, err := client.BatchAddIssuesToProject("PVT_proj", issueIDs)
	if err != nil {
		t.Fatalf("a failed chunk is reported per issue, not as an error: %v", err)
	}
	if len(raw.bodies) != 2 {
		t.Fatalf("expected 51 issues to be sent in 2 chunks, got %d requests", len(raw.bodies))
	}
	if len(results) != 51 {
		t.Fatalf("expected a result per issue, got %d", len(results))
	}
	for i := 0; i < 50; i++ {
		if !results[i].Success || results[i].ItemID != fmt.Sprintf("PVTI_%d", i) {
			t.Fatalf("result %d = %+v, want success", i, results[i])
		}
	}
	last := results[50]
	if last.Success || last.IssueID != "I_50" || !strings.Contains(last.Error, "HTTP 502") {
		t.Errorf("issue in the failed chunk = %+v, want failure carrying the request error", last)
	}
}

func TestBatchAddIssuesToProject_Empty(t *testing.T) {
	raw := &sequencedRawGraphQL{}
	client := &Client{rawGQL: raw}
	results, err := client.BatchAddIssuesToProject("PVT_proj", nil)
	if err != nil || len(results) != 0 || len(raw.bodies) != 0 {
		t.Errorf("empty input should send nothing, got results=%v err=%v requests=%d", results, err, len(raw.bodies))
	}
}

// ============================================================================
// #976: every ID is validated before the first chunk is sent
// ============================================================================

// twoChunkIDsWithInvalidInSecond returns 51 IDs — two chunks of 50 — whose
// second chunk holds the only invalid ID.
func twoChunkIDsWithInvalidInSecond() []string {
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = fmt.Sprintf("I_%d", i)
	}
	ids[50] = "bad id!"
	return ids
}

func TestBatchAddSubIssues_InvalidIDInLaterChunkSendsNothing(t *testing.T) {
	raw := &sequencedRawGraphQL{}
	client := &Client{rawGQL: raw}

	results, err := client.BatchAddSubIssues("I_parent", twoChunkIDsWithInvalidInSecond())
	if err == nil || !strings.Contains(err.Error(), "childIDs[50]") {
		t.Fatalf("err = %v, want the validation error naming childIDs[50]", err)
	}
	if len(raw.bodies) != 0 {
		t.Errorf("an invalid ID in a later chunk must stop the call before any send, got %d requests", len(raw.bodies))
	}
	if results != nil {
		t.Errorf("results = %+v, want nil when nothing was sent", results)
	}
}

func TestBatchAddSubIssues_InvalidParentIDSendsNothing(t *testing.T) {
	raw := &sequencedRawGraphQL{}
	client := &Client{rawGQL: raw}

	_, err := client.BatchAddSubIssues("bad parent!", []string{"I_a"})
	if err == nil || !strings.Contains(err.Error(), "parentID") {
		t.Fatalf("err = %v, want the parentID validation error", err)
	}
	if len(raw.bodies) != 0 {
		t.Errorf("an invalid parent ID must stop the call before any send, got %d requests", len(raw.bodies))
	}
}

func TestBatchAddIssuesToProject_InvalidIDInLaterChunkSendsNothing(t *testing.T) {
	raw := &sequencedRawGraphQL{}
	client := &Client{rawGQL: raw}

	results, err := client.BatchAddIssuesToProject("PVT_proj", twoChunkIDsWithInvalidInSecond())
	if err == nil || !strings.Contains(err.Error(), "issueIDs[50]") {
		t.Fatalf("err = %v, want the validation error naming issueIDs[50]", err)
	}
	if len(raw.bodies) != 0 {
		t.Errorf("an invalid ID in a later chunk must stop the call before any send, got %d requests", len(raw.bodies))
	}
	if results != nil {
		t.Errorf("results = %+v, want nil when nothing was sent", results)
	}
}

// ============================================================================
// #860: GetProjectItemFieldValue found-bool + pagination (AC3)
// ============================================================================

// setFieldValueNode populates one fieldValues node as a text field with the
// given name/value, via reflection.
func setFieldValueNode(node reflect.Value, fieldName, text string) {
	node.FieldByName("TypeName").SetString("ProjectV2ItemFieldTextValue")
	tv := node.FieldByName("ProjectV2ItemFieldTextValue")
	tv.FieldByName("Text").SetString(text)
	// The field name lives behind the ProjectV2FieldCommon inline fragment —
	// `field` resolves to a union, so it cannot carry `name` directly (#888).
	tv.FieldByName("Field").FieldByName("Common").FieldByName("Name").SetString(fieldName)
}

func fieldValuesConn(query interface{}) reflect.Value {
	return reflect.ValueOf(query).Elem().
		FieldByName("Node").FieldByName("ProjectV2Item").FieldByName("FieldValues")
}

func TestGetProjectItemFieldValue_EmptyIsFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name != "GetProjectItemFieldValue" {
				return nil
			}
			conn := fieldValuesConn(query)
			nodes := conn.FieldByName("Nodes")
			nodes.Set(reflect.MakeSlice(nodes.Type(), 1, 1))
			setFieldValueNode(nodes.Index(0), "Status", "") // present, empty value
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	value, found, err := client.GetProjectItemFieldValue("PVT", "PVTI", "Status")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !found {
		t.Errorf("expected found=true for a present-but-empty field")
	}
	if value != "" {
		t.Errorf("expected empty value, got %q", value)
	}
}

func TestGetProjectItemFieldValue_MissingIsNotFound(t *testing.T) {
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name != "GetProjectItemFieldValue" {
				return nil
			}
			conn := fieldValuesConn(query)
			nodes := conn.FieldByName("Nodes")
			nodes.Set(reflect.MakeSlice(nodes.Type(), 1, 1))
			setFieldValueNode(nodes.Index(0), "SomethingElse", "x")
			// single page
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	value, found, err := client.GetProjectItemFieldValue("PVT", "PVTI", "Status")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if found {
		t.Errorf("expected found=false when the field is absent")
	}
	if value != "" {
		t.Errorf("expected empty value, got %q", value)
	}
}

func TestGetProjectItemFieldValue_Pagination(t *testing.T) {
	calls := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name != "GetProjectItemFieldValue" {
				return nil
			}
			calls++
			conn := fieldValuesConn(query)
			nodes := conn.FieldByName("Nodes")
			pi := conn.FieldByName("PageInfo")
			if calls == 1 {
				// First page: target field absent, more pages available.
				nodes.Set(reflect.MakeSlice(nodes.Type(), 1, 1))
				setFieldValueNode(nodes.Index(0), "Other", "v")
				pi.FieldByName("HasNextPage").SetBool(true)
				pi.FieldByName("EndCursor").SetString("c1")
			} else {
				// Second page: target field present.
				nodes.Set(reflect.MakeSlice(nodes.Type(), 1, 1))
				setFieldValueNode(nodes.Index(0), "Status", "Done")
				pi.FieldByName("HasNextPage").SetBool(false)
			}
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	value, found, err := client.GetProjectItemFieldValue("PVT", "PVTI", "Status")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Errorf("expected 2 paginated calls, got %d", calls)
	}
	if !found || value != "Done" {
		t.Errorf("expected found Status=Done on page 2, got found=%v value=%q", found, value)
	}
}

// A response that keeps reporting hasNextPage with the same endCursor must end
// in an error, not an endless loop (#975). The mock fails after 10 calls so a
// missing guard fails the test instead of hanging it.
func TestGetProjectItemFieldValue_UnchangedCursorReturnsError(t *testing.T) {
	calls := 0
	mock := &mockGraphQLClient{
		queryFunc: func(name string, query interface{}, variables map[string]interface{}) error {
			if name != "GetProjectItemFieldValue" {
				return nil
			}
			calls++
			if calls > 10 {
				return errors.New("pagination loop did not stop")
			}
			conn := fieldValuesConn(query)
			nodes := conn.FieldByName("Nodes")
			nodes.Set(reflect.MakeSlice(nodes.Type(), 1, 1))
			setFieldValueNode(nodes.Index(0), "Other", "v")
			pi := conn.FieldByName("PageInfo")
			pi.FieldByName("HasNextPage").SetBool(true)
			pi.FieldByName("EndCursor").SetString("c1")
			return nil
		},
	}
	client := NewClientWithGraphQL(mock)

	_, found, err := client.GetProjectItemFieldValue("PVT", "PVTI", "Status")
	if !errors.Is(err, errPaginationStalled) {
		t.Fatalf("expected errPaginationStalled, got %v", err)
	}
	if found {
		t.Error("expected found=false on error")
	}
	if calls != 2 {
		t.Errorf("expected the loop to stop on the second page, got %d calls", calls)
	}
}

// ============================================================================
// #1085: GetProjectItemFieldValue against the real response decoder
// ============================================================================

// fieldValueNodeJSON renders one fieldValues node as GitHub answers query:
// __typename is present only when the document selects it.
func fieldValueNodeJSON(query, typeName, members string) string {
	if !strings.Contains(query, "__typename") {
		return "{" + members + "}"
	}
	if members == "" {
		return fmt.Sprintf(`{"__typename":%q}`, typeName)
	}
	return fmt.Sprintf(`{"__typename":%q,%s}`, typeName, members)
}

// The decoder fills every inline fragment that shares a response key, so a
// single-select node's `field` also reaches the text fragment.
func TestGetProjectItemFieldValue_DecodesSingleSelectValue(t *testing.T) {
	client, _ := newScriptedClient(t, func(req scriptedRequest) string {
		node := fieldValueNodeJSON(req.Query, "ProjectV2ItemFieldSingleSelectValue",
			`"name":"Parking Lot","field":{"name":"Status"}`)
		return `{"data":{"node":{"fieldValues":{"nodes":[` + node + `],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`
	})

	value, found, err := client.GetProjectItemFieldValue("PVT", "PVTI", "Status")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !found || value != "Parking Lot" {
		t.Errorf("expected found Status=%q, got found=%v value=%q", "Parking Lot", found, value)
	}
}

// A text value is still read, past a single-select node and a number node the
// function does not read.
func TestGetProjectItemFieldValue_DecodesTextValueAmongOtherTypes(t *testing.T) {
	client, _ := newScriptedClient(t, func(req scriptedRequest) string {
		nodes := []string{
			fieldValueNodeJSON(req.Query, "ProjectV2ItemFieldNumberValue", ""),
			fieldValueNodeJSON(req.Query, "ProjectV2ItemFieldSingleSelectValue",
				`"name":"Parking Lot","field":{"name":"Status"}`),
			fieldValueNodeJSON(req.Query, "ProjectV2ItemFieldTextValue",
				`"text":"release/v1.2.0","field":{"name":"Branch"}`),
		}
		return `{"data":{"node":{"fieldValues":{"nodes":[` + strings.Join(nodes, ",") + `],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`
	})

	value, found, err := client.GetProjectItemFieldValue("PVT", "PVTI", "Branch")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !found || value != "release/v1.2.0" {
		t.Errorf("expected found Branch=%q, got found=%v value=%q", "release/v1.2.0", found, value)
	}
}

// ============================================================================
// Undecodable batch mutation responses (#956)
// ============================================================================

// stubBatchResponseTransport answers every request with one fixed status,
// body and X-Github-Request-Id header, standing in for the GraphQL endpoint.
type stubBatchResponseTransport struct {
	status    int
	body      string
	requestID string
	calls     int
}

func (s *stubBatchResponseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	header.Set("X-Github-Request-Id", s.requestID)
	return &http.Response{
		StatusCode: s.status,
		Status:     fmt.Sprintf("%d %s", s.status, http.StatusText(s.status)),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Request:    req,
	}, nil
}

// batchStatusFields is a project with one single-select Status field.
var batchStatusFields = []ProjectField{
	{ID: "field-status", Name: "Status", DataType: "SINGLE_SELECT", Options: []FieldOption{{ID: "opt-done", Name: "Done"}}},
}

func newStubbedBatchClient(t *testing.T, transport *stubBatchResponseTransport) *Client {
	t.Helper()
	c, err := NewClientWithOptions(ClientOptions{Host: "github.com", Transport: transport, AuthToken: "test-token"})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	return c
}

// assertBatchErrorNames runs a one-update batch against transport and asserts
// the single failed result's error names every wanted fragment.
func assertBatchErrorNames(t *testing.T, transport *stubBatchResponseTransport, wants ...string) {
	t.Helper()
	c := newStubbedBatchClient(t, transport)
	results, err := c.BatchUpdateProjectItemFields("PVT_1", []FieldUpdate{
		{ItemID: "PVTI_1", FieldName: "Status", Value: "Done"},
	}, batchStatusFields)
	if err != nil {
		t.Fatalf("BatchUpdateProjectItemFields: %v", err)
	}
	if len(results) != 1 || results[0].Success {
		t.Fatalf("results = %+v, want one failed result", results)
	}
	for _, want := range wants {
		if !strings.Contains(results[0].Error, want) {
			t.Errorf("batch error %q does not name %q", results[0].Error, want)
		}
	}
}

func TestBatchUpdateProjectItemFields_EmptyBody_ErrorNamesStatusRequestIDAndLength(t *testing.T) {
	transport := &stubBatchResponseTransport{status: http.StatusOK, body: "", requestID: "C0DE:1A2B:3C4D:5E6F:7A8B"}
	assertBatchErrorNames(t, transport, "status 200", "C0DE:1A2B:3C4D:5E6F:7A8B", "0 bytes")
}

func TestBatchUpdateProjectItemFields_NonJSONBody_ErrorNamesStatusRequestIDAndLength(t *testing.T) {
	body := "<html>upstream reset</html>"
	transport := &stubBatchResponseTransport{status: http.StatusOK, body: body, requestID: "REQ-42"}
	assertBatchErrorNames(t, transport, "status 200", "REQ-42", fmt.Sprintf("%d bytes", len(body)))
}

func TestBatchUpdateProjectItemFields_ErrorStatusEmptyBody_ErrorNamesRequestIDAndLength(t *testing.T) {
	// A 403 is not retried, so the stub answers once and its error reaches the result.
	transport := &stubBatchResponseTransport{status: http.StatusForbidden, body: "", requestID: "REQ-403"}
	assertBatchErrorNames(t, transport, "status 403", "REQ-403", "0 bytes")
}

func TestBatchUpdateProjectItemFields_WholeBatchFailure_MarksOnlyBatchedResults(t *testing.T) {
	transport := &stubBatchResponseTransport{status: http.StatusOK, body: "", requestID: "REQ-BATCH"}
	c := newStubbedBatchClient(t, transport)

	results, err := c.BatchUpdateProjectItemFields("PVT_1", []FieldUpdate{
		{ItemID: "PVTI_1", FieldName: "Status", Value: "Done"},
		{ItemID: "PVTI_2", FieldName: "Status", Value: "Done"},
		{ItemID: "PVTI_3", FieldName: "NoSuchField", Value: "x"},
	}, batchStatusFields)
	if err != nil {
		t.Fatalf("BatchUpdateProjectItemFields: %v", err)
	}

	batchFailed := map[string]bool{}
	for _, r := range results {
		batchFailed[r.ItemID] = r.BatchFailed
	}
	want := map[string]bool{"PVTI_1": true, "PVTI_2": true, "PVTI_3": false}
	if !reflect.DeepEqual(batchFailed, want) {
		t.Errorf("BatchFailed by item = %v, want %v (only updates lost with the whole batch)", batchFailed, want)
	}
}

// ============================================================================
// ClearProjectItemField (#995)
// ============================================================================

func TestClearProjectItemField_SingleSelectSendsClearMutation(t *testing.T) {
	var sent []ClearProjectV2ItemFieldValueInput
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			if name != "ClearProjectV2ItemFieldValue" {
				t.Fatalf("Expected ClearProjectV2ItemFieldValue, got %s", name)
			}
			input, ok := variables["input"].(ClearProjectV2ItemFieldValueInput)
			if !ok {
				t.Fatalf("Expected input to be ClearProjectV2ItemFieldValueInput, got %T", variables["input"])
			}
			sent = append(sent, input)
			return nil
		},
	}
	fields := []ProjectField{{ID: "PVTSSF_status", Name: "Status", DataType: "SINGLE_SELECT"}}

	client := NewClientWithGraphQL(mock)
	if err := client.ClearProjectItemField("PVT_1", "PVTI_1", "Status", fields); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	want := []ClearProjectV2ItemFieldValueInput{{ProjectID: "PVT_1", ItemID: "PVTI_1", FieldID: "PVTSSF_status"}}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("Clear mutation inputs = %+v, want %+v", sent, want)
	}
}

func TestClearProjectItemField_RefusesOrgIssueField(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			t.Fatalf("No mutation may be sent for an org issue field, got %s", name)
			return nil
		},
	}
	fields := []ProjectField{{ID: "PVTF_pri", Name: "Priority", DataType: "TEXT",
		IssueField: &IssueFieldInfo{ID: "IFSS_pri", DataType: "SINGLE_SELECT"}}}

	client := NewClientWithGraphQL(mock)
	err := client.ClearProjectItemField("PVT_1", "PVTI_1", "Priority", fields)
	if err == nil {
		t.Fatal("Expected an error clearing an org issue field")
	}
	if !strings.Contains(err.Error(), `"Priority"`) || !strings.Contains(err.Error(), "IFSS_pri") {
		t.Errorf("Error should name the field and its issue-field source, got: %v", err)
	}
}

func TestClearProjectItemField_RefusesCachedField(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			t.Fatalf("Cached metadata must never drive a mutation, got %s", name)
			return nil
		},
	}
	fields := []ProjectField{{ID: "PVTSSF_status", Name: "Status", DataType: "SINGLE_SELECT", FromCache: true}}

	client := NewClientWithGraphQL(mock)
	err := client.ClearProjectItemField("PVT_1", "PVTI_1", "Status", fields)
	if err == nil || !strings.Contains(err.Error(), "cached") {
		t.Errorf("Expected a cached-metadata refusal, got: %v", err)
	}
}

func TestClearProjectItemField_UnknownField(t *testing.T) {
	client := NewClientWithGraphQL(&mockGraphQLClient{})
	err := client.ClearProjectItemField("PVT_1", "PVTI_1", "Nope", nil)
	if err == nil || !strings.Contains(err.Error(), `field "Nope" not found`) {
		t.Errorf("Expected a not-found error, got: %v", err)
	}
}

func TestClearProjectItemField_MutationErrorIsWrapped(t *testing.T) {
	mock := &mockGraphQLClient{
		mutateFunc: func(name string, mutation interface{}, variables map[string]interface{}) error {
			return errors.New("boom")
		},
	}
	fields := []ProjectField{{ID: "PVTSSF_status", Name: "Status", DataType: "SINGLE_SELECT"}}

	client := NewClientWithGraphQL(mock)
	err := client.ClearProjectItemField("PVT_1", "PVTI_1", "Status", fields)
	if err == nil || !strings.Contains(err.Error(), `failed to clear field "Status"`) || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Expected a wrapped clear error, got: %v", err)
	}
}

// ============================================================================
// Empty DATE values in a batch update (#967)
// ============================================================================

// capturingBatchTransport records each request body and answers every alias
// u0..u<n-1> with a non-null projectV2Item, standing in for a GraphQL endpoint
// that accepts the whole batch.
type capturingBatchTransport struct {
	bodies []string
}

func (s *capturingBatchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	s.bodies = append(s.bodies, string(raw))
	var sent struct {
		Variables map[string]interface{} `json:"variables"`
	}
	_ = json.Unmarshal(raw, &sent)
	data := map[string]interface{}{}
	for name := range sent.Variables {
		data["u"+strings.TrimPrefix(name, "input")] = map[string]interface{}{"projectV2Item": map[string]string{"id": "x"}}
	}
	body, _ := json.Marshal(map[string]interface{}{"data": data})
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     header,
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

func TestBatchUpdateProjectItemFields_EmptyDateValue_SendsClearMutationNotEmptyDate(t *testing.T) {
	transport := &capturingBatchTransport{}
	c, err := NewClientWithOptions(ClientOptions{Host: "github.com", Transport: transport, AuthToken: "test-token"})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	fields := []ProjectField{{ID: "field-due", Name: "Due", DataType: "DATE"}}

	results, err := c.BatchUpdateProjectItemFields("PVT_1", []FieldUpdate{
		{ItemID: "PVTI_set", FieldName: "Due", Value: "2026-01-02"},
		{ItemID: "PVTI_clear", FieldName: "Due", Value: ""},
	}, fields)
	if err != nil {
		t.Fatalf("BatchUpdateProjectItemFields: %v", err)
	}
	if len(transport.bodies) != 1 {
		t.Fatalf("sent %d requests, want 1", len(transport.bodies))
	}

	var sent struct {
		Query     string                            `json:"query"`
		Variables map[string]map[string]interface{} `json:"variables"`
	}
	if err := json.Unmarshal([]byte(transport.bodies[0]), &sent); err != nil {
		t.Fatalf("unmarshal sent body: %v", err)
	}

	// No update input may carry an empty date.
	for name, input := range sent.Variables {
		if value, ok := input["value"].(map[string]interface{}); ok {
			if d, ok := value["date"]; ok && d == "" {
				t.Errorf("variable %s sends an empty date: %v", name, input)
			}
		}
	}

	// The cleared item rides a clearProjectV2ItemFieldValue alias, the set one an update alias.
	var clearVar, setVar string
	for name, input := range sent.Variables {
		switch input["itemId"] {
		case "PVTI_clear":
			clearVar = name
		case "PVTI_set":
			setVar = name
		}
	}
	if clearVar == "" || setVar == "" {
		t.Fatalf("variables = %v, want one input per item", sent.Variables)
	}
	if _, hasValue := sent.Variables[clearVar]["value"]; hasValue {
		t.Errorf("clear input %s carries a value: %v", clearVar, sent.Variables[clearVar])
	}
	if !strings.Contains(sent.Query, "clearProjectV2ItemFieldValue(input: $"+clearVar+")") {
		t.Errorf("query does not clear via $%s: %s", clearVar, sent.Query)
	}
	if !strings.Contains(sent.Query, "$"+clearVar+": ClearProjectV2ItemFieldValueInput!") {
		t.Errorf("query does not declare $%s as ClearProjectV2ItemFieldValueInput!: %s", clearVar, sent.Query)
	}
	if !strings.Contains(sent.Query, "updateProjectV2ItemFieldValue(input: $"+setVar+")") {
		t.Errorf("query does not update via $%s: %s", setVar, sent.Query)
	}

	for _, r := range results {
		if !r.Success {
			t.Errorf("result %+v, want success", r)
		}
	}
}
