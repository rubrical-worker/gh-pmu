package api

import (
	"errors"
	"fmt"
	"regexp"
)

// Input validators for values interpolated into raw GraphQL queries.
// These reject any input that could break out of a quoted GraphQL string or
// that would be escaped differently by Go's %q verb vs the GraphQL spec.
//
// See https://docs.github.com/en/graphql for server-side constraints:
//   - owner: a user or organization name, so any user login (see login below).
//   - repo:  up to 100 chars, [a-zA-Z0-9._-].
//   - label: up to 50 chars; GitHub permits most printable characters but we
//     additionally reject quotes, backslashes and control characters so the
//     result is safe to embed in a Go-literal-quoted GraphQL string.
//   - nodeID: opaque GraphQL node identifiers ([A-Za-z0-9_=-]).
//   - login: a user login is [a-zA-Z0-9] or hyphens (no leading/trailing
//     hyphen), optionally followed by the Enterprise Managed Users suffix: one
//     underscore and the enterprise's shortcode, "an alphanumeric string
//     between three and eight characters"
//     (IDP-USERNAME_SHORT-CODE, e.g. "mona-cat_octo"). The setup user is
//     SHORT-CODE_admin (e.g. "octo_admin"), which has the same shape.
//     "Usernames, including underscore and short code, must not exceed 39
//     characters" — checked by maxLoginLength, since the pattern cannot bound
//     the two parts together. Source:
//     https://docs.github.com/en/enterprise-cloud@latest/admin/managing-iam/iam-configuration-reference/username-considerations-for-external-authentication
var (
	validLogin   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:_[A-Za-z0-9]{3,8})?$`)
	validRepo    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	validNodeID  = regexp.MustCompile(`^[A-Za-z0-9_=-]+$`)
	labelBadRune = regexp.MustCompile(`["\\]`)
)

// ErrInvalidInput is matched (errors.Is) by every error a validator in this
// file returns, through any %w wrapping a caller adds. It marks input rejected
// before a request was made: the same call fails the same way every time, so
// a caller must not treat it as an outage to retry or route around (#1029).
var ErrInvalidInput = errors.New("invalid input")

// invalidInputError carries a validator's message unchanged and matches
// ErrInvalidInput, whose own text therefore never appears in the message.
type invalidInputError struct {
	message string
}

func (e *invalidInputError) Error() string { return e.message }

func (e *invalidInputError) Is(target error) bool { return target == ErrInvalidInput }

// invalidInputf builds a validator's error: fmt.Errorf's message, matching
// ErrInvalidInput.
func invalidInputf(format string, args ...interface{}) error {
	return &invalidInputError{message: fmt.Sprintf(format, args...)}
}

// isOwnerLogin reports whether owner is a name a user or organization can have:
// every user login, the Enterprise Managed Users suffix included (see
// validLogin), up to maxLoginLength.
func isOwnerLogin(owner string) bool {
	return validLogin.MatchString(owner) && len(owner) <= maxLoginLength
}

// validateOwner validates a GitHub owner (user or organization) name.
func validateOwner(owner string) error {
	if owner == "" {
		return invalidInputf("owner cannot be empty")
	}
	if !isOwnerLogin(owner) {
		return invalidInputf("owner contains invalid characters: %q", owner)
	}
	return nil
}

// maxLoginLength is GitHub's limit on a user login, the Enterprise Managed
// Users underscore and shortcode included.
const maxLoginLength = 39

// validateLogin validates a GitHub user login: an owner-style name with an
// optional Enterprise Managed Users suffix (see validLogin). A value with
// whitespace, quotes or a leading/trailing hyphen is rejected before it
// reaches an unquoted search qualifier.
func validateLogin(login string) error {
	if login == "" {
		return invalidInputf("assignee cannot be empty")
	}
	if !validLogin.MatchString(login) {
		return invalidInputf("assignee contains invalid characters: %q", login)
	}
	if len(login) > maxLoginLength {
		return invalidInputf("assignee exceeds %d characters: %q", maxLoginLength, login)
	}
	return nil
}

// validateRepo validates a GitHub repository name. "." and ".." pass the
// character set but are path segments, which would change a REST path.
func validateRepo(repo string) error {
	if repo == "" {
		return invalidInputf("repo cannot be empty")
	}
	if repo == "." || repo == ".." {
		return invalidInputf("repo cannot be %q", repo)
	}
	if !validRepo.MatchString(repo) {
		return invalidInputf("repo contains invalid characters: %q", repo)
	}
	return nil
}

// validateLabelName validates a GitHub label name for safe interpolation into
// a quoted GraphQL string literal.
func validateLabelName(name string) error {
	if name == "" {
		return invalidInputf("label name cannot be empty")
	}
	if len(name) > 50 {
		return invalidInputf("label name exceeds 50 characters: %q", name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return invalidInputf("label name contains control character: %q", name)
		}
	}
	if labelBadRune.MatchString(name) {
		return invalidInputf("label name contains unsafe character (\" or \\): %q", name)
	}
	return nil
}

// validateNodeID validates an opaque GraphQL node ID.
func validateNodeID(id string) error {
	if id == "" {
		return invalidInputf("node ID cannot be empty")
	}
	if !validNodeID.MatchString(id) {
		return invalidInputf("node ID contains invalid characters: %q", id)
	}
	return nil
}

// ValidateOwnerRepo validates an owner/repo pair for a caller that builds a
// request path itself. It accepts the same pairs as validateOwnerRepo; only the
// message for a rejected owner differs.
func ValidateOwnerRepo(owner, repo string) error {
	if !isOwnerLogin(owner) {
		return invalidInputf("owner is not a GitHub user or organization name: %q", owner)
	}
	return validateRepo(repo)
}

// validateOwnerRepo validates both halves of an owner/repo pair.
func validateOwnerRepo(owner, repo string) error {
	if err := validateOwner(owner); err != nil {
		return err
	}
	return validateRepo(repo)
}

// validateLabelNames validates a slice of label names, returning the first
// error encountered with the offending label reported via its index in the
// message so callers can locate it.
func validateLabelNames(names []string) error {
	for i, n := range names {
		if err := validateLabelName(n); err != nil {
			return fmt.Errorf("labels[%d]: %w", i, err)
		}
	}
	return nil
}
