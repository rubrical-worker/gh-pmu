# Design Decision: Stripping Control Characters Stays at the Print Site, Enforced by a Sweep Test
**Date:** 2026-12-24
**Status:** Accepted
**Amended:** 2026-12-25, Issue #1139 -- `view --jq` output on a terminal is stripped; `view --json` escapes DEL and the C1 controls
**Amended:** 2026-12-25, Issue #1141 -- `list --json` escapes DEL and the C1 controls
**Amended:** 2026-12-25, Issue #1140 -- `list --jq` output on a terminal is stripped
**Amended:** 2026-12-28, Issue #1146 -- every `--json` command escapes DEL and the C1 controls through `writeJSON`
**Context:** Issue #1118 -- Enforce control-character stripping of remote text in every command with a hostile-fixture sweep test

## Decision
**Where text is stripped.** A value from the API, git or `.gh-pmu.json` is stripped where it is printed, with one of two helpers in `cmd/view.go`:

- `stripControlChars(value)`, for output that carries the tool's own styling, such as `history`'s colored screen output. A column that is padded or truncated strips before it measures.
- `controlStripper{writer}`, for a writer that receives no control sequence of the tool's own, such as a warning stream or a plain report. Each write must hold whole characters; a subprocess's output is therefore buffered before it goes through (`applyJQFilter` holds jq's stderr, and on a terminal its stdout, until jq exits; `applyListJQFilter` returns jq's output whole).

Both remove the C0 and C1 controls and DEL, keep newline and tab, and turn a byte that is not valid UTF-8 into U+FFFD.

A value printed with `%q` needs neither: Go's quoting escapes every control character, so none reaches the output.

**Output the root command prints.** `stripErrorText` (`cmd/root.go`) wraps every command's `PersistentPreRunE`, `PreRunE` and `RunE`, and sets the flag error function, so the text of an error that cobra prints holds no control characters. The wrapper unwraps to the original error, so `errors.Is`, `errors.As` and the exit code are unchanged. The pre-run hooks that print values from `.gh-pmu.json`, the missing-option hint and the drift warning, write through `controlStripper`.

**What keeps its values.** `--json` output, `--jq` output that does not go to a terminal, and the body `view --body-stdout` writes are data for another program and are not stripped. Piped `--json` and `--jq` output keeps its values: a program reading it gets the text GitHub holds.

- Every `--json` command escapes DEL and the C1 controls as `\u00XX` through one shared function, `writeJSON` (`cmd/view.go`), because `encoding/json` escapes only the C0 controls. The escaped output parses to the same values. `view` and `list` give the same escaped bytes to jq.
- `--jq` output that does not go to a terminal is the bytes jq wrote.

**jq output on a terminal is stripped** for `view --jq` and `list --jq`. This is needed because jq writes a C1 control in a string as it is. When stdout is a terminal, `applyJQFilter` holds jq's stdout until jq exits and writes it through `controlStripper`. `list --jq` runs jq through its own `applyListJQFilter`; `outputListJSON` (`cmd/list.go`) writes what it returns through `controlStripper`.

**Enforcement.** `cmd/control_sweep_test.go` runs each command through the function that takes its dependencies, with hostile text (ESC, OSC, C1, DEL) in the values it reads and with color off. It captures the command's writers and the process's `os.Stdout` and `os.Stderr`. With color off and no terminal the tool adds no control sequences of its own, so any control character but newline and tab came from a value, and the test fails. The sweep has no terminal, so the tests of jq output on a terminal are in `cmd/view_test.go` and `cmd/list_test.go`, where `stdoutIsTerminal` is forced.

- `TestControlCharacterSweep_ListsEveryCommand` walks the command tree and fails for a runnable command with neither a sweep case nor an entry in `sweepExemptions`. A command is exempt only when it prints no API, git or `.gh-pmu.json` value, and the entry states that.
- `TestControlCharacterSweep_JSONKeepsValues` fails for a command with `--json` that has no JSON case, and for a case whose output, other than jq's, holds a control character.
- `TestControlCharacterSweep_OneJSONWriter` reads the sources in `cmd/` and fails for a function other than `writeJSON` that uses `json.Marshal`, `json.MarshalIndent` or `json.NewEncoder`, unless `jsonEncoderExemptions` names it with the reason its JSON does not reach stdout. This covers a writer on a path no case reaches.
- `TestControlCharacterSweep_ColumnsLineUp` runs each table or box that pads or truncates a remote value twice, with hostile text and with that text already stripped, and fails when the outputs differ. A new one needs a case there; nothing lists them for it.
- A new print path in an existing command needs its own case: the sweep checks the paths its cases reach.

The warnings `internal/api` writes itself are outside this decision.

## Rationale
**Why the root command's writers are not wrapped.** One wrapper on the root command's output would look like a smaller change, and would be wrong:

- It would remove the tool's own color codes, and the carriage return the spinner in `internal/ui/ui.go` redraws with.
- It would hide the file descriptor `isTerminal` reads, so color and the spinner would be off on a terminal too.
- It would miss every site that prints with `fmt.Print`, `os.Stdout` or `os.Stderr`.

**Why a sweep test.** The rule that each print of remote text strips it was kept by review, and print sites were missed one at a time (#1089, #1106, #1111, #1113, #1115, #1116, #1117). A test that runs every command turns a missed site into a failure, and the command listing turns a new command without a case into one.

**Why `accept` is not exempt.** It prints the `git config user.name` value, which a repository's git config can set.

## Alternatives Considered
| Alternative | Why not |
|-------------|---------|
| Wrap the root command's writers | Removes the tool's own control sequences, hides the terminal, misses `fmt.Print` sites |
| Strip when values are read from the API, git or the config | Changes the data: `--json` output, field values written back to GitHub and name matching would differ from what the source holds |
| A lint rule on `Fprintf` calls | Cannot tell which arguments are remote text |

## Consequences
- A new command needs a sweep case before the tests pass.
- A command with `--json` output writes it with `writeJSON`.
- A command's print logic must be reachable through a function that takes its dependencies; `sub add`, `sub create`, `sub list`, `sub remove`, `history`, `init` and `config verify` gained one.
- jq does not color its `view --jq` output on a terminal, because its stdout is a buffer there.
- On a terminal, `view --jq` output appears when jq exits rather than as jq produces it.

## Issues Encountered
- A parse error from `time.Parse` quotes its input and keeps DEL, so printing an error needs stripping even when it looks escaped.
- `jq` error messages quote the values they could not work with, and leave C1 characters raw.
