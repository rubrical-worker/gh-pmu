# Architecture: gh-pmu

**Last Updated:** 2026-12-24

---

## Overview

gh-pmu is a GitHub CLI extension built as a single Go binary. It extends `gh` with project management commands that combine issue operations with GitHub Projects v2 field mutations.

## Architecture Style

**Style:** CLI Extension

**Rationale:** Leverages the existing `gh` CLI ecosystem, provides native terminal experience, and distributes as a static binary without runtime dependencies.

---

## System Context

```
┌─────────────────────────────────────────────────┐
│                    gh CLI                        │
│  ┌───────────────────────────────────────────┐  │
│  │              gh-pmu Extension              │  │
│  │  ┌─────────┐  ┌─────────┐  ┌──────────┐  │  │
│  │  │   cmd   │  │ internal │  │ defaults │  │  │
│  │  │(Cobra)  │  │  /api    │  │(embedded)│  │  │
│  │  └────┬────┘  └────┬────┘  └──────────┘  │  │
│  │       │            │                      │  │
│  │       └────────────┼──────────────────────│  │
│  │                    │                      │  │
│  └────────────────────┼──────────────────────┘  │
└───────────────────────┼─────────────────────────┘
                        │
                        ▼
              ┌─────────────────┐
              │  GitHub GraphQL │
              │       API       │
              └─────────────────┘
```

---

## Component Overview

| Component | Responsibility | Technology |
|-----------|----------------|------------|
| cmd/ | Command parsing, validation, output | Cobra CLI |
| internal/api/ | GraphQL queries and mutations | go-gh, shurcooL-graphql |
| internal/config/ | Config loading, alias resolution | encoding/json |
| internal/defaults/ | Default labels, fields, and config values | Go |
| internal/framework/ | IDPF framework detection and validation | Go |
| internal/integrity/ | Config checksum and drift detection | Go |
| internal/testutil/ | Shared test helpers and fixtures | Go |
| internal/ui/ | Terminal styling, board rendering | Lipgloss |
| internal/version/ | Version constant and display | Go |

---

## Data Flow

### Primary Data Path

1. User invokes `gh pmu <command> <args>`
2. Cobra parses flags and arguments
3. Config loaded from `.gh-pmu.json`
4. API client executes GraphQL query/mutation
5. Response formatted and output to terminal

### Typical Command Flow

```
User Input → Cobra Parsing → Config Load → API Call → Format Output
    │              │              │            │            │
    ▼              ▼              ▼            ▼            ▼
 "gh pmu     Parse flags    Load         GraphQL      Table/JSON
  move 42    & args        .gh-pmu.json  mutation     to stdout
  --status
  done"
```

---

## Remote Text Output

Text from the GitHub API, git or `.gh-pmu.json` can hold terminal control sequences, so it is stripped before it reaches a terminal.

| Output | How it is stripped |
|--------|--------------------|
| Styled output (the tool's own color) | `stripControlChars` on each value, before padding or truncation |
| Plain reports and warnings | `controlStripper` around the writer (`cmd/view.go`) |
| Errors printed by the root command | `stripErrorText` (`cmd/root.go`) wraps each command's functions; the error still unwraps to its cause |
| `--json`, `--jq` and `view --body-stdout` | Not stripped: the bytes are data for another program |
| Values printed with `%q` | Left to Go's quoting, which escapes every control character |

The root command's writers are not wrapped: that would remove the tool's own color codes and the spinner's carriage return, hide the terminal from `isTerminal`, and miss `fmt.Print`, `os.Stdout` and `os.Stderr` sites. Warnings `internal/api` writes itself are not covered.

**Enforcement.** `cmd/control_sweep_test.go` runs every command through the function that takes its dependencies, with hostile text and color off, and fails when a control character other than newline or tab reaches non-JSON output. It also fails for a command with neither a sweep case nor an exemption stating that the command prints no API, git or `.gh-pmu.json` value, and for a `--json` command with no case checking that its values are unchanged.

---

## External Integrations

| System | Type | Purpose |
|--------|------|---------|
| GitHub GraphQL API | API | Project field mutations, issue queries |
| GitHub REST API | API | Issue operations (delegated to gh) |
| gh CLI | Extension Host | Authentication, base commands |

---

## Key Architectural Decisions

| Decision | Choice | Alternatives Considered | Rationale |
|----------|--------|------------------------|-----------|
| API protocol | GraphQL | REST | Projects v2 requires GraphQL for mutations |
| Config format | JSON | YAML, TOML | `.gh-pmu.json` — YAML support removed in v1.4.x |
| CLI framework | Cobra | urfave/cli | Standard for Go CLI, better completion |
| Distribution | gh extension | Standalone binary | Leverage existing auth, ecosystem |
| Control-character stripping | At the print site, enforced by a sweep test | Wrap the root command's writers | Keeps the tool's own styling and terminal detection (`Construction/Design-Decisions/2026-12-24-strip-control-characters-by-default.md`) |

---

## Non-Functional Considerations

| Aspect | Approach |
|--------|----------|
| Scalability | Single-user CLI, no scaling concerns |
| Security | Delegated to `gh` auth, no credential storage |
| Performance | < 500ms startup, batched API calls |
| Observability | Error messages to stderr; fail-loud partial-failure exit codes |

---

*See also: ../CHARTER.md (Tech Stack), Constraints.md*

## Inventory Notes

Explanatory notes copied from the `CHARTER.md` tables by the in-place repair, keyed by entity or layer name.

### Tech Stack

- **API** — GitHub GraphQL (go-gh, shurcooL-graphql)
