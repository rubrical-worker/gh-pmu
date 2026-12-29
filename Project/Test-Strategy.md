# Test Strategy: gh-pmu

**Last Updated:** 2026-12-23

---

## Testing Philosophy

Multi-layer testing with emphasis on table-driven unit tests against mocked API clients. Live-API coverage lives in a local-only e2e suite; CI never calls the GitHub API (burst traffic from CI tripped abuse detection and locked the account — #876).

---

## Framework

<!-- GENERATED from framework-config.json testing.suites[] by /charter. framework-config.json is the authority; edits here are reported at /charter refresh, not kept. -->

| Role | Harness | Command (`full`) | Execution |
|------|---------|------------------|-----------|
| unit | go test (`go-test`) | `go test ./...` | gate |
| e2e | go test (subprocess invocation) (`go-subprocess-e2e`) | `go test -tags e2e ./test/e2e/ -v` | manual-only — live GitHub API, requires `gh` auth; run locally before release |
| integration | go test -tags=integration (`go-test-integration`) | `go test -tags=integration ./...` | manual-only — live GitHub API calls; never run from CI or `/work` (#876) |
| compile-check | go vet (`go-vet`) | `go vet -tags "integration e2e" ./...` | gate |
| compile-check | golangci-lint (`golangci-lint`) | `golangci-lint run --timeout=5m ./...` | gate |
| unit | go test -race (`go-test-race`) | `go test -race ./...` | gate — needs cgo |
| compile-check | go build (`go-build`) | `go build ./...` | gate |
| compile-check | verify-config.js (`verify-config`) | `node .claude/scripts/open-release/verify-config.js` | gate |
| unit | node --test (`node-test-open-release-scripts`) | `node --test .claude/scripts/open-release/verify-config.test.js` | gate |
| unit | node --test (`node-test-e2e-scripts`) | `node --test ".claude/scripts/e2e/**/*.test.js"` | gate — needs Node 21+ |
| unit | node --test (`node-test-prepare-release-scripts`) | `node --test .claude/scripts/prepare-release/coverage.test.js` | gate |
| compile-check | gofmt (`gofmt`) | `test -z "$(gofmt -s -l .)"` | gate |

---

## Lint

CI and the local gate run golangci-lint v2.16.0, and `.golangci.yml` is the config shared by CI and the local gate. It lists the enabled linters and every exclusion. CI installs that version through the `version:` input in `.github/workflows/ci.yml`; a local gate uses whatever binary is installed, so install the same version.

### Bumping the pinned version

A bump is one commit that changes the `version:` input of the golangci-lint step in `.github/workflows/ci.yml`, reviewed like any other change.

The action itself is pinned to a commit hash, with its release in a trailing comment (`# v9.3.0`). To bump the action, change the hash and the comment together.

1. Change `version:`, and in the same commit the version stated in this section and in `docs/development.md`; `golangci_lint_test.go` fails while they differ.
2. Install the new version and run `golangci-lint config verify` and `golangci-lint run --timeout=5m ./...`.
3. If the new version changes its default linters or checks, decide whether `.golangci.yml` changes too.

---

## Test Pyramid

| Level | Approach | Runs in |
|-------|----------|---------|
| Unit | Table-driven tests with mock clients, standard `testing` package | CI (`go test -short -race`), `/work` sweep |
| Integration (manual) | `cmd/*_integration_test.go` behind `-tags integration` | Manual only; compile-checked in CI |
| E2E | `test/e2e/` behind `-tags e2e`, against a real project | Local, pre-release; compile-checked in CI |

---

## Test Types

### Unit Tests

- **Framework:** Go standard `testing` package
- **Location:** `*_test.go` alongside source files
- **Naming:** `TestFunctionName_Scenario`
- **API isolation:** mock clients per command (`intakeClient`, `statusUpdateClient`, …) and capture transports in `internal/api`
- **Schema validation:** every GraphQL document is validated offline against the vendored schema in `testdata/graphql/` (`internal/api/schema_operations_test.go`)

### Integration Tests (manual layer)

- **Framework:** Go `testing` with `//go:build integration`
- **Location:** `cmd/*_integration_test.go`
- **Scope:** Commands not covered by e2e (create, edit, intake, split, triage, sub-commands)
- **CI:** compile check only (`go vet -tags "integration e2e" ./...`) — no API traffic

### End-to-End Tests

- **Framework:** Go `testing` with `//go:build e2e`
- **Location:** `test/e2e/`
- **Scope:** Live workflows against a real GitHub project; requires `gh` auth
- **When:** Locally before release (`go test -tags e2e ./test/e2e/ -v`)
- **Failure injection:** The suite runs the built binary as a subprocess, so it makes a command fail with a natural cause, not a product hook or proxy. `TestInitRollbackOnPostCreateFailure` makes a pre-existing `.gh-pmu.json` read-only: init creates the project, then its `write-config` step cannot open the file, so init rolls back. The test checks the stderr trailer (`failedStep=write-config`, `configRewritten=true`), that the project named by `destinationProjectNumber` no longer exists under the fixture owner, and that the config is unchanged. Read-only blocks the write on Windows and on Linux/macOS; where the process can still open the file (root), the test skips. A project left behind by a failing run is deleted in cleanup.

---

## Quality Gates

| Gate | Criteria | Enforcement |
|------|----------|-------------|
| Pre-commit | `go test ./...`, `go vet`, `golangci-lint run` | Developer discipline, `/work` sweep |
| PR / push | Tests (`-short -race`), vet incl. tag-gated code, build, coverage report, gosec, CodeQL (Go per GOOS; GitHub Actions workflows) | GitHub Actions |
| Release | E2E suite passes locally | Manual verification |

---

## Test Data Strategy

| Type | Approach |
|------|----------|
| Unit test data | Inline fixtures, table-driven, canned GraphQL JSON |
| Schema data | Vendored GitHub schema in `testdata/graphql/` with recorded provenance |
| E2E test data | Real issues in a test project, with cleanup gating |

---

## Special Testing Considerations

### Performance Testing

Benchmarks for hot paths (e.g. `BenchmarkIntake_ClassifyCandidates`). `TestRunIntegrityCheck_Performance` enforces a 200ms budget on the daily config check.

### Security Testing

gosec and CodeQL in CI. CodeQL analyzes the Go code once per target GOOS (linux, darwin, windows), each under its own `/language:go/goos:<goos>` category, and the GitHub Actions workflows under `/language:actions`. Authentication is delegated to `gh`; no credential storage to test.

### Accessibility Testing

Not applicable (terminal CLI).

---

## Definition of "Tested"

A feature is considered tested when:
- [x] Unit tests cover core logic and edge cases
- [x] Error paths are tested
- [x] New GraphQL operations pass vendored-schema validation
- [x] All tests pass in CI

---

*See also: ../CHARTER.md, Constraints.md*
