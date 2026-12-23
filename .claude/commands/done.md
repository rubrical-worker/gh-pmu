---
version: "v0.132.0"
description: Complete issues with criteria verification and status transitions, using the IDPF framework.
argument-hint: "[#issue... | --all] [--yes] (optional) [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /done
Move issues from `in_review` → `done` with a STOP boundary. Final transition only — `/work` owns `in_progress` → `in_review`.
**Extension Points:** `/extensions --list --command done`

## Prerequisites
- `gh pmu` installed, `.gh-pmu.json` configured
- Issue in `in_review` (use `/work` first)

## Arguments
| Argument | Description |
|---|---|
| `#issue` | Single issue (`#42` or `42`) |
| `#issue #issue...` | Multiple |
| `--all` | All `in_review` on current branch (with confirmation) |
| `--yes` | Auto-approve interactive prompts. With `--all`: unattended batch. Does NOT bypass safety gates (AC verification, force-move prohibition). |
| *(none)* | Query `in_review` issues for selection |
| `--help` | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js done`, report its output, and STOP.

**Retired forms:** `-y` is no longer accepted — reject it with a message naming `--yes`, and do nothing else; `done-preamble.js` refuses it the same way.

## Execution Instructions
**REQUIRED:** Routed command — two-phase task creation. Phase 1: one preamble task. Phase 2 (after preamble confirms no redirect/early exit): bulk-create remaining tasks, **emitted in one message as parallel tool calls** — not one call per message (`07-task-creation-timing.md` § Emission). Redirect/early exit → mark preamble complete, stop. For each non-empty `USER-EXTENSION`, add a Phase 2 task. Track `in_progress` → `completed`. Post-compaction: re-read spec, resume from first incomplete task — no re-routing.
---
## Workflow
### Step 0-pre: GitHub Status Pre-flight (#4206)
Before Step 0 (before any Done move or push); advisory, never blocking:
```bash
node .claude/scripts/shared/lib/github-status.js --profile base
```
Print `report` verbatim (non-operational `base` components; active incidents with latest update). `prompt: true` → **ASK USER** via `AskUserQuestion`, options *Proceed*, *Stop*, header `GitHub status`; question `GitHub is not fully operational: proceed anyway?`; descriptions: *Proceed* continues; *Stop* → **STOP**, nothing moved or pushed. `prompt: false` → continue with no prompt, `reachable: false` included (its report says no information is not the same as all clear).
### Step 0: Ride-Along Check and Set Gate (#3640, #4295)
**Before the first `done-preamble.js` call that moves an issue** — nothing in this step moves an issue, files an issue or writes a body, so *Stop* leaves every issue as it was. Step 2.4 is a bare `git push`: closing one issue publishes every unpushed commit on the branch, other In review issues and a peer's commits included. **The push is all or nothing, so the gate is too (#4295):** every issue the push publishes passes every gate before any issue moves; any gate failing for any of them → no issue moves, nothing is pushed.
**Named issues:** the arguments; `--all`/no arguments → Step 1's discovery call first (moves nothing), then the selected set; an epic → the epic plus its `in_review` sub-issues (`gh pmu sub list`). Run **once**, before the first issue, against the whole set — never per issue:
```bash
node .claude/scripts/shared/lib/push-ride-alongs.js --issues <N,N,...>
```
Returns `named`, `others` (`issue`, `count`, `shas`, `title`, `status`), `unreferenced` (`short`, `subject`), `set`, `hasRideAlongs`. **`set` is the issue set:** the named issues plus every issue with a `Refs #N` commit in the unpushed range. No upstream (`upstream: false`) → the unpushed range is the merge-base with the default branch — the range the pre-push test below reads — and `reason: merge-base` says so; `set` is read from it. `reason: no-upstream` (no merge-base either) or `ok: false` → report; `set` is the named issues alone (no range to read): run the set gate over them, then run the pre-push test below. Relay `warnings`.
**Last sweep verdict (#3775).** Also returns `sweep` — the last `/work` end-of-run sweep verdict on the branch tracker. `sweep.warn` true → print `sweep.message` (names every failing test) before any push: in the ride-along report, and in the `AskUserQuestion` prompt text when Step 0 prompts. Not blocked; the user still decides. Last sweep passed, or none recorded → say nothing, no warning. `checked: false` → relay `sweep.reason` in one line, never as a pass.
**The set gate (#4295).** Every gate for every member of `set`, in one read-only call:
```bash
node .claude/scripts/shared/done-preamble.js --check --issues <set>
```
Run with `run_in_background: true`, read the envelope on completion: it reads each member's issue, diff verification and sub-issues, so a large set can outlast the Bash tool's limit, like the batched move and the pre-push test. A run that ends with no envelope is a **STOP** — no issue has moved (the gate moves nothing); report it, re-run `/done`. Moves nothing, files nothing, writes no body. Per member: board status (In review), unchecked boxes no post-release gate accounts for (an unmarked box, a plain `→ QA: #N`, a `→ GATE: review`), open sub-issues in neither In review nor Done, and open `qa-required` issues filed under it, whether or not a `→ QA: #N` box points at one (a post-release pointer box excepted). A failed read fails the gate.
- **`setGate.pass: false`** (`ok: false`, `SET_GATE_FAILED`) → print `setGate.failures` grouped by issue: number and title, then every failing gate's `code` and `message`. **STOP**: no issue moves, nothing is pushed, `--yes` does not override it. Fix each failure, then re-run `/done`.
- `setGate.settled` (closed or Done already: a fix commit can follow a close) and `setGate.excluded` are listed, never gated: the branch tracker (never completed by `/done`) and each `proposal`/`prd` issue (`reason` = the label) — its commits ride in the push; it closes through its own command, never `/done`, and keeps its status. A named `prd` issue is excluded too: report it with `/complete-prd #N`. Empty `setGate.moveSet` → no issue closes: say so; the decision still governs the push. `setGate.moveSet` is the set Step 1 moves.
- `setGate.confirmations` are not failures: each member's diff-verification concerns (`diffVerification`) and post-release hand-off criteria (`releaseHandoff`), asked once, for the whole set, below.
**The decision (#4295).** Print the set as a table — each member's number, title, board status, commit count, `setGate.settled`/`setGate.excluded` marked — then each unreferenced commit by short SHA and subject (it belongs to no member, so no gate covers it: shown here, pushed only on *Proceed*), then `setGate.confirmations` by issue. Then **ASK USER** once via `AskUserQuestion`, options *Proceed*, *Stop*, header `Push set`:
- **Proceed** → complete and push the whole set: every confirmation answered yes (each diff concern accepted, each post-release gate handed off). Run the pre-push test and the sync below, then Step 1 moves `setGate.moveSet` in one call, then Step 2 pushes.
- **Stop** → close nothing, push nothing; every status unchanged. **STOP.**
No subset is offered: an issue left In review would still have its commits pushed. To keep one out of the push, *Stop*. To record a post-release gate as already verified instead of handing it off, *Stop*, check its box via the `.tmp-$ISSUE.md` body flow, re-run `/done`.
**`hasRideAlongs: false`** and no `setGate.confirmations` → no prompt; run the pre-push test below and its sync, then continue to Step 1, push as today.
**`--yes`** → no prompt: report the set table and each unreferenced commit, run the pre-push test below and push everything, as today. A failed sweep (`sweep.warn`) is still printed before the push. Confirmations are answered yes; a failed set gate or pre-push test still STOPs.

**Pre-push test (#3973).** Last in this step: after the decision, before Step 1's first Done move, whenever a push will follow — every path but *Stop*. Run **once** for the whole set, never per issue in a batch: a batch has one push range.
```bash
node .claude/scripts/shared/lib/pre-push-tests.js --issues <set> --sweep-verdict <file>
```
Reuses a passing sweep over the same tree (#4316): `<set>` is Step 0's `set`; `<file>` is the `push-ride-alongs.js` `sweep` object, written as JSON with the Write tool to `.tmp-sweep-<suffix>.json` in the root (shelled-out random suffix) and removed once the envelope is read. The helper reads no tracker. When that verdict `passed`, covers every issue in the set and was taken over `range.head`'s tree, a suite the sweep ran unnarrowed with the identical command is not run again; every other suite runs, and `sweepReuse.reason` says why a verdict was not used. `sweep.checked: false` → pass neither flag: every suite runs.
Run with `run_in_background: true` — a suite can outlast the Bash tool's limit — and read the envelope on completion; a run ending with no envelope is a `stop`. **The push publishes only the head tested:** Step 2.4 compares `git rev-parse HEAD` with `range.head` immediately before its `git push` — after Step 2.3, whose rebase rewrites every unpushed commit and so moves HEAD. **The sync runs before the moves (#4295):** on every path that pushes, run Step 2.2–2.3 here once the decision is made (fetch, pin, rebase if diverged), then compare `git rev-parse HEAD` with `range.head`. If HEAD moved (Step 2.3's rebase, a peer session's commit, a fix), re-run this check over the new range before pushing — and before Step 1's first move, so every issue is still In review: on the re-run, a `fail` or `stop` is a **STOP** with no push and no move — name each failing test and its suite (or the `reason`), say every issue in the set is still In review and the commits remain local; `--yes` does not override it. Fix the failure, then re-run `/done`. Repeat until a passing run's `range.head` is HEAD; only then does Step 1 move the set. `untested`, `partial` and `nothing-to-test` on the re-run are reported as below and the run proceeds. Only a commit made after that last run can move HEAD at Step 2.4 — one landing during Step 1's moves, or a push Step 2.3's second fetch finds; there, a re-run `fail` or `stop` is a **STOP** with no push: say every issue is already Done from Step 1 and stays Done, and that the commits remain local. **Recovery** — `/done` cannot re-run for a closed issue, so after fixing the failure repeat by hand, in order: Step 2.2–2.3 (fetch, rebase if diverged), then `pre-push-tests.js` until it passes, then Step 2.4's head check — `git rev-parse HEAD` against the new run's `range.head`, a moved HEAD going back to the run — and only then the push.
It runs the project's declared suites over every file changed in the unpushed range (`@{u}..HEAD`, or the merge-base with the default branch when the branch has no upstream), selected as `/work` Step 4f selects; report each run's line with its `selection`. Act on `verdict`:
- **`fail` (exit 1) on the Step 0 run → STOP** before any status move or push. Name each failing test and its suite from the run's `outputTail`, say the commits remain local and every issue is unchanged. `--yes` does not override it. Fix the failure, then re-run `/done`.
- **`stop` (exit 1) → STOP** with its `reason`: the unpushed range could not be resolved, or `framework-config.json` is unreadable.
- **`untested`** (no declared suite, or declared suites none of which was swept for these files — its `reason` then names the unswept suites; report that `reason`, never "no declared suite") and **`partial`** (a suite's selector chose no test — listed in `notAPass`) are reported with the untested files and **never counted as a pass**. Continue: with no CI run on a branch push, the release PR is their first test.
- **`nothing-to-test`**: say so in one line and continue.
- **`reused`** — no suite ran: every swept suite was covered by the last `/work` end-of-run sweep, which passed over this tree. Report it as skipping the suites — name each `reused` suite and `sweepReuse.tree` — and as trusted, not verified (`sweepReuse.verified: false`: the verdict is an unsigned tracker comment); never report it as tests passed. Continue. On any other verdict — `pass` included — a non-empty `reused` lists the suites the run skipped this way, beside `runs`: name each one as skipped, trusted, not verified, and never count it as passed.
### Step 1: Context Gathering (Preamble Script)
Consolidates validation, diff verification, status transition, tracker linking, CI pre-check.
**The move call follows Step 0 (#4295).** Step 0's set gate passed and its decision answered every confirmation once, for the whole set, so the call moves `setGate.moveSet` and carries those answers: `--force-move --release-handoff` after *Proceed* or when Step 0 asked nothing, `--yes` under `--yes`; the diff-confirmation and hand-off prompts below then do not arise (they describe a call without those answers). The preamble re-checks every gate of every member before it moves and moves all or none: `ok: false` with `SET_GATE_FAILED` (a member changed since Step 0, or a held write failed) → report `errors[0].failures` grouped by issue, say no issue was moved, **STOP** with no push. A held write can fail after an earlier member's writes applied: report each `results[]` member's `gates.releaseHandoff.handedOff` as `#$ISSUE: <criterion> → QA: #N` (filed, box rewritten) and its `gates.postReleaseQa.checked` boxes, so every side effect is named; a re-run does not file them again.
```bash
node .claude/scripts/shared/done-preamble.js --issue $ISSUE          # single
node .claude/scripts/shared/done-preamble.js --issues "$ISSUE1,$ISSUE2"  # multiple
node .claude/scripts/shared/done-preamble.js                         # discovery
```
Run the `--issues` call, and the `--all` re-run that uses it, with `run_in_background: true`; read its envelope on completion (#4238). Its batched Done move's budget starts only when the move does, so a large batch can outlast the Bash tool's limit. No envelope → **STOP**: report the moves' outcome unknown and check the board before re-running.
Parse JSON, check `ok`:
- **`ok: false`:** report `errors[]` (`code`, `message`, optional `suggestion`) → **STOP**
- **Discovery** (`discovery` field): `mode: 'query'` (no-args) — present `discovery.issues` for user selection, re-run with `--issue N`. `mode: 'all'` (`--all`) — present list, ask "Complete all N in_review issues?"; yes → re-run with `--issues` for all numbers (deferred push: single push after last); empty list → "No in_review issues on current branch", STOP. **`yes: true` in envelope** (`--yes`): SKIP the prompt, re-run with `--issues` for all, passing `--yes` through — that one `--issues … --yes` call verifies, hands off and moves every issue; no `--force-move` or `--release-handoff` pass follows. `query` mode still requires user selection.
- **`ok: true` + `diffVerification`:** `requiresConfirmation: true` → report `warnings`, ask "Continue? (yes/no)"; yes → re-run with `--force-move`; no → **STOP**. **`yes: true` in envelope:** no prompt, **no re-run** — the preamble applied `--force-move` itself in the same call (#3658): verification still ran, the issue is already moved (`gates.movedToDone: true`), `diffVerification` keeps its warnings; report them for audit. `requiresConfirmation: false` → already moved to done, proceed.
- **`ok: true` + `gates.releaseHandoff.offered: true` (#3453):** every unchecked criterion is `→ GATE: release`, a check after the release deploys; no release step can tick it, and `/prepare-release`'s tracker close would move the issue to Backlog. Nothing moved. After any diff confirmation, print `gates.releaseHandoff.criteria` and **ASK USER** (`AskUserQuestion`, header `Hand-off`): **Hand off (Recommended)** → re-run with `--release-handoff` (keep `--force-move` if the diff was confirmed); the preamble files one standalone QA issue per criterion through `.claude/scripts/shared/lib/qa-issue.js` (`qa-required`, `qa_required`, no branch tracker), rewrites each box `- [x] <criterion> → GATE: release → QA: #N` and moves the issue — report each `gates.releaseHandoff.handedOff` entry as `#$ISSUE: <criterion> → QA: #N`; each QA issue is closed with `/qa` once the post-release check holds. **Already verified** → check the box via the `.tmp-$ISSUE.md` body flow, re-run without `--release-handoff`; a Definition of Done, Documentation or Edge Cases box ticked this way takes its evidence as ` — evidence: <text>`, never a bare ` — <text>`. **Leave In review** → nothing filed or moved; report the gate stays open. **`gates.releaseHandoff.refused: 'move-unconfirmed'` (#3470):** `--release-handoff` arrived with the diff confirmation still open — nothing filed, written or moved, and the offer is returned again; answer the diff confirmation, then re-run with `--release-handoff` and `--force-move`. **`yes: true`:** the offer never appears — the preamble took *Hand off* itself in the same call (#3658); report each `gates.releaseHandoff.handedOff` entry as above, no prompt, no re-run with `--release-handoff`. `QA_FILING_FAILED` names filed QA issues in `handedOff` (boxes rewritten, issue not moved); a re-run hands off the rest. `BODY_WRITE_FAILED` (#3465) is the opposite case: the QA issues in `handedOff` were filed but the boxes were not rewritten and the issue was not moved — do NOT re-run with `--release-handoff` (it would file each again); check each handed-off box via the `.tmp-$ISSUE.md` body flow, appending its `→ QA: #N` pointer, then re-run without `--release-handoff`.

**Safety gates under `--yes`:** suppresses interactive prompts only. Does NOT bypass AC verification, the epic guard (`gates.skippedReason: "epic-guard"`), an unchecked criterion with no gate marker (the gate refuses it before any move), force-move prohibition (`/work` Step 4b), `gh pmu` errors, or any failure halt — all halt as usual regardless of `--yes`.

- **`ok: true` + `gates.movedToDone: true`:** report `Issue #$ISSUE: $TITLE → Done` **only when `gates.closed: true`** — the Done move does not close the issue; the project's auto-close does, asynchronously and not always (#4070), and the preamble reads the state after the move; an issue still OPEN after the first reads has its Status cleared and set to Done again, once, inside the same check budget, re-triggering the auto-close (#4239). `gates.closed: false` arrives with a `NOT_CLOSED` warning: report `Issue #$ISSUE: $TITLE → Done on the board, but still <state> — NOT closed` with its message, never the bare `→ Done` line; the message says whether the retry was made — when it says the board Status may be empty, relay the `gh pmu move` it names too; do not close it yourself. **Batch (`--issues`):** `notClosed` lists each moved issue that did not close (plus a batch-level `NOT_CLOSED` warning, each with whether its Done retry was made — the retry runs for every moved member, one confirmed Done after a cut-off batched move included, #4239) — report `Not closed: #N, #M` in the closing summary even when the run otherwise succeeded; empty → every moved issue closed. `context.trackerLinked: true` → `Linked #$ISSUE to branch tracker #$TRACKER`. `context.nextSteps` present → report `context.nextSteps.guidance` (approval-gate steps, e.g., `/review-prd` before `/create-backlog`). `gates.lifecycleBox` present (a `test-plan` approval issue reached Done — #3636): the preamble already checked `Test plan approved` on the PRD tracker, by label, only when the box names this issue. Report `PRD tracker #<tracker>: Test plan approved — <reason>` (`checked`, `already-checked`, `absent`, `reference-mismatch`); `tracker: null` → `no PRD tracker found (Extract Mode PRD)`. A failed lookup or write arrives as a `LIFECYCLE_BOX_FAILED` warning — the close stands. **Do not write the box by hand.**

Report any `warnings[]` (non-blocking).
**Multiple issues:** one `--issues` call gates, moves and finishes the whole set, all or nothing (#4029, #4295); then Steps 2–3 once, after it (batch push). Count total at start (explicit list, discovery selection or branch tracker batch), track position.

### Step 1a: Epic Detection (epic completion flow)
After preamble succeeds for a single issue, check `context.issue.labels` for `epic`. Not an epic → skip to Step 2.
**Epic detected:** `gh pmu sub list $ISSUE`, then classify. Step 0's set gate already fails an epic with an open sub-issue in neither In review nor Done (`SUB_ISSUE_OPEN`, `QA_OPEN`) and STOPs before any move (#4295), so here each open sub-issue is In review; the **Warn** rows are the remedies those Step 0 failures name:
| Sub-Issue Status | Action |
|---|---|
| `done` | Skip — already complete |
| `in_review` | Queue for done processing |
| `in_progress` | **Warn:** "Sub-issue #N is still in_progress — complete via /work first" |
| `qa_required` | **Warn:** "Sub-issue #N is qa_required — QA gate open, run /qa #N" |
| `backlog`/`ready`/other | **Warn:** "Sub-issue #N is in {status} — was never started" |
**`qa_required` is its own row, not `other` (#2821).** Its gate is open and a human must run the check, so "was never started" is false and unactionable — it names no command and the epic stalls. The row names the one command that closes the gate.
All `done` → skip processing, proceed to epic. `in_review` exist → process each through standard `/done` (Steps 1–3); per-sub-issue `Sub-issue #N: $TITLE → Done (M/T processed)` — a sub-issue with `gates.closed: false` is reported as Step 1 directs for `NOT_CLOSED`, never with the bare `→ Done` line; push deferred until after epic.
**Complete the epic with an explicit close, NEVER the preamble:** `done-preamble.js` refuses to move an `epic`-labeled issue (guard #2367) and reports it as `gates.skippedReason: "epic-guard"` plus a matching `warnings[]` entry (#2670), so running it for the epic cannot move it whatever flags are passed.
```bash
gh pmu move $ISSUE --status done --force
```
This move bypasses the preamble's post-move state check, so read the epic's state after it, allowing a few seconds for auto-close (#4070):
```bash
gh issue view $ISSUE --json state --jq .state
```
Final report — emit the `Epic: Done` line **only if the close succeeded and the state is `CLOSED`**; on a failed move report the epic's actual status and the error instead, since a reported close that did not happen is the defect #2670 was filed against; moved but not `CLOSED` → `Epic: Done on the board, but still <state> — NOT closed (#$ISSUE)` in place of `Epic: Done`:
```
Epic #$ISSUE: $TITLE — Done
  Sub-issues completed: N
  Sub-issues already done: M
  Sub-issues warned (not ready): K
  Epic: Done
```
**Push for epics:** all sub-issue + epic transitions are a single batch — push deferred until after epic completes (Step 2).

<!-- USER-EXTENSION-START: pre-done -->
<!-- USER-EXTENSION-END: pre-done -->

### Step 1b: Post Work Summary Comment
After each issue moves to done, post a summary comment IF commits referencing the issue exist. Read the attribution **once per `/done` run**, for the whole issue set (Step 0's `setGate.moveSet`), before the first issue's Step 1b — never per issue (#4028): `node .claude/scripts/shared/lib/issue-ref-match.js attribution --issues <N,N,...>`. One `git log --all --no-merges --name-only` pass buckets every commit by `Refs #$ISSUE`, `Fixes #$ISSUE` or `Closes #$ISSUE` through the boundary-anchored rule `issueRefGrepPattern()` encodes, so `#245` does not match `#2453` (#2467) — never hand-roll the alternation (#2753). Hold the JSON for the run: each `issues` entry is `{ shas, files }`; `ok: false` → report its `error` once, skip every summary comment, `/done` continues. Empty `shas` → skip (no-op close). Use the issue's `files` — changed files accumulated **per selected commit** (what a `git show --name-only` per commit lists), deduplicated, never a positional range. **A range attributes other issues' files to this one:** `$FIRST..$LATEST` spans every commit in the window, so interleaved work (normal for a `/work` run of two or more issues) sweeps foreign commits in. Per-commit accumulation is a **union of touched files**. **This selection is attribution, not the confirmation gate’s** — `done-verify.js` runs a deliberately wider keyword-less selection to decide whether to ask; never collapse the two (#2753). Then construct repo URL from `.gh-pmu.json` `repositories[0]`, post comment via `-F` containing `**Work completed:**` heading, a `Files changed:` bulleted list of backticked paths, and a `Commit: https://github.com/{owner}/{repo}/commit/{sha}` URL line (multiple commits → link latest, `shas[0]`). **Non-blocking:** comment failure → log warning, continue.

### Step 2: Push (Batch-Aware)
Not last in batch → skip push → `"Push deferred (N remaining)"`. Single issue OR last in batch — four sub-steps, in order. The sync guard (#2635) sits between the no-commit check and the push: when another developer pushed this branch first, a bare push is rejected non-fast-forward and the only spec-less recovery is `--force`, which destroys their commits. **2.2–2.3 run twice (#4295):** first at Step 0, before any move, so a rebase is re-tested while every issue is still In review; again here, so a push that landed since is caught before 2.4.
**2.1 No-commit detection:** `git log @{u}..HEAD --oneline` empty → `"Nothing to push"`, skip to Step 3.
**2.2 Fetch and pin the remote tip:**
```bash
node .claude/scripts/shared/branch-sync-check.js
```
Read `data.status` and `data.upstreamSha` — the post-fetch `@{upstream}`, the last commit the remote already has. Persist it for Step 3 so it survives compaction: `echo "$UPSTREAM_SHA" > .tmp-push-base-$ISSUE.txt`. `fetched: false` → status and SHA came from the cached ref: say so, continue — the push in 2.4 is the authoritative check. `success: false` → warn, write an empty file, continue.
**2.3 Act on `status`:**
| `status` | Action |
|---|---|
| `ahead` | Continue to 2.4. |
| `diverged` | Another developer pushed while this branch was being worked. **Rebase, not merge**, through the shared guard: `node .claude/scripts/shared/lib/rebase-guard.js --rebase` (#3014 — the one sequence `/sync-branch` and `/work` Step 1c also call; referenced, not restated). `ok: true` → 2.4. `ok: false`, `action: aborted` → the helper captured the conflicting paths and aborted; report `data.conflictingPaths`, **STOP** — run from Step 0, no issue has moved; run here, every issue is already Done on the board from Step 1. Say which, and that the commits remain local and the tree is as it was. Recovery: resolve by hand, or `/sync-branch` (same analysis and guard, with the change in front of the user). |
| `up-to-date`, `behind` | Nothing local to push (2.1 catches this; reaching here means the ref moved between the calls). Report, skip to Step 3 as "Nothing to push". |
| `no-upstream` | Continue to 2.4; git's own push error is the report if none is configured. |
**Why rebase, not merge:** the per-AC `Refs #N` commits are what `scope-drift-check.js`, `log-changed-files.js`, and `nonstop-audit.js` key off — they match on message, not SHA. A merge commit adds an unattributed commit; a rebase keeps the set intact. Step 4f ran on the pre-rebase tree; the rebase moves HEAD, so Step 2.4's head check re-runs the pre-push test over the rebased range before it is pushed.
**2.4 Head check, then push (#3984, #3982):** first, at the push site itself: compare `git rev-parse HEAD` with the Step 0 pre-push run's `range.head`. HEAD moved (Step 2.3's rebase, a peer session's commit, a fix) → re-run `node .claude/scripts/shared/lib/pre-push-tests.js` over the new range before pushing; act on its verdict per Step 0's re-run rule: `fail` or `stop` → **STOP** with no push; every issue is already Done from Step 1 and the commits remain local. The re-run passed but HEAD moved again during it (a peer commit while the background suite ran) → back to the re-run over the newer range, then this head check again — never push a head no run tested. HEAD unchanged, or the re-run passed with HEAD still at its `range.head` → push:
```bash
git push
```
Report `Pushed.` Rejected (non-fast-forward — a push landed between 2.2 and now) → report git's error verbatim and **STOP**; `/done` cannot re-run for a closed issue, so repeat 2.2–2.4 by hand. **NEVER `git push --force` or `--force-with-lease` at this step** — both overwrite the other developer's commits; a rejection means the guard must be repeated, not overridden.

**Only execute after push (Step 2 actually pushed).** If push was deferred (not last in batch) or skipped (nothing to push), skip this extension — same contract as Step 3. Unguarded, a batch fires it once per issue with nothing pushed.

<!-- USER-EXTENSION-START: post-push -->
<!-- USER-EXTENSION-END: post-push -->

### Step 3: Background CI Monitoring (Batch-Aware)
**Only after push (Step 2 actually pushed).** Deferred/skipped → skip CI monitoring for this issue.
`sha=$(git rev-parse HEAD)`. Check `context.ci.hasPushWorkflows`: `false` → skip, report `"CI skipped (no push-triggered workflows)"`. **Pre-check paths-ignore:** `shouldSkipMonitoring(changedFiles, pathsIgnore)` is synchronous, returns `boolean`. `pathsIgnore` from workflow YAML; `changedFiles` from the **whole pushed range** — what GitHub evaluates `paths-ignore` against: `git diff --name-only "$(cat .tmp-push-base-$ISSUE.txt)..@{u}"`. The base is the remote tip Step 2.2 pinned after its fetch and before its push, so the range is exactly this run's push, rebased or not. Read it from the file, never a variable — the file survives compaction. **Do NOT remove the file here (#2772):** event 6 fires later, when the background watch completes, and needs the base to re-derive its set, so the file must outlive Step 3 — whichever terminal event fires removes it. A watch that never resolves leaves it behind, bounded by the #2771 startup sweep; a stale base is inert. All match → skip, `"CI skipped (paths-ignore)"`.
**Fail open whenever that range cannot be resolved** — skip the pre-check, arm the monitor, report the degradation. Guard the general condition; known causes: a branch's first push (`upstreamSha` null → empty file), no configured upstream, missing file (Step 2 never reached 2.2). **No `HEAD~1` fallback**: `/work` commits per AC, so a push carries several commits and `HEAD~1` sees only the last — a docs-only tip would skip a real failure. Unnecessary monitor is harmless; a missed failure is not.
**Why a pinned file, not the reflog (#2635):** a push by **any other process sharing the same `.git`** (second agent session, terminal, editor integration) moves the ref, so the reflog's previous value is not this run's push; a variable does not survive compaction. A file is compaction-proof and immune to concurrent ref movement.
Otherwise spawn background (`run_in_background: true`):
```bash
node ./.claude/scripts/shared/ci-watch.js --sha $SHA --timeout auto
```
**`--timeout auto` (#3321):** `auto` = longest job on each recent completed run's latest attempt (workflows this commit triggered) × 1.5, clamped 600–1800s; 600 when history cannot be read. A run still unfinished at the deadline gets **one** extension by that timeout, never past 1800s. Envelope `watchTimeout` names the value, `source` (`history`/`default`) and any `extension`; an exit 2 has already had its extension, so the terminal-event logic below is unchanged.
Report `"CI monitoring started in background."`

**Exit codes:**
| Code | Report |
|---|---|
| 0 | `"CI passed for #$ISSUE (duration)"` |
| 1 | `"CI FAILED. Failed step: \"step-name\". Run: gh run view <id> --log-failed"` |
| 2 | `"CI still running after <N>s (timeout from <watchTimeout.source>). Check: gh run list --commit $SHA"` — `<N>` = `watchTimeout.extension.totalSeconds` when extended, else `watchTimeout.seconds` |
| 3 | `"No CI run triggered (paths-ignore likely)"` |
| 4 | `"CI cancelled (superseded by newer push)"` |

Multiple workflows → report per-workflow from `workflows[]`.

<!-- USER-EXTENSION-START: post-done -->
<!-- USER-EXTENSION-END: post-done -->

### Step 4: Cleanup and Task Audit
**MUST DO:** Clear task list. In order, like `/work` Step 6:
**(1) Audit.** `TaskList`. Report each task this invocation owns still `pending` or `in_progress` as `Not executed: <subject>`. None created → report `No tasks were created for this /done run — rule 07 two-phase creation was skipped`.
**(2) Prune the task list** — only after (1): `TaskUpdate status=deleted` for every task this invocation owns. Do **not** delete tasks created outside it.
---
## Peer Announcements (#2663)
Tells other sessions in this working directory that a push is happening, then how it resolved. **Composed by `announce.js`** (#2972), as `/work` and the review commands compose theirs; delivery by `SendMessage`.
```bash
node .claude/scripts/shared/announce.js --event push-started --issues <N,N,...>
node .claude/scripts/shared/announce.js --event ci-terminal --issues <N,N,...> --outcome armed|armed-degraded|skipped-no-workflows|skipped-paths-ignore [--run-url <url>]
node .claude/scripts/shared/announce.js --event ci-resolved --issues <N,N,...> --ci-result-file .tmp-ci-result-$ISSUE.json
node .claude/scripts/shared/announce.js --event push-rejected --issues <N,N,...>
```
`announcement.shouldSend` true → `SendMessage` per `announcement.recipients` entry with `announcement.text`, then close out with the envelope's `dispatchReport` (`--dispatch-result sent|failed --ledger-id <id>`); false → report `announcement.notice` once, continue. Relay `warnings` verbatim.
**Routed, not broadcast.** The script discovers peers and applies the same targeted-routing decision as every other event (#2915): `broadcast: false` + live `/overwatch` → monitor alone; missing, stale, unaddressable or ambiguously named monitor → broadcast fallback, `routing.fallbackReason` naming why. Not forced like branch operations (#2960) — a push changes only the remote copy of a branch every session here already shares. **Recorded:** each event is a record-only ledger entry, its first line ending `(ledger: <id>)`, so an `/overwatch` receipt reply is recorded with `announce.js --receipt-received`.
**Never call `buildAnnouncement` or `peers-check.js` from here** — composing directly left the push group unrouted and unrecorded (#2915–#2972) and invites the #2678 unwrapping mistake. The script reads peers itself.
**`issues` comes from the PUSHED RANGE, not the batch (#2772).** Resolve **once**, before event 3, and reuse unchanged for events 4 and 6:
```javascript
const { deriveAnnouncementIssues } = require('.claude/scripts/shared/lib/announcement-issues.js');
// base = the tip Step 2.2 pinned in .tmp-push-base-$ISSUE.txt; head = @{u} after the push.
const issues = deriveAnnouncementIssues({ base, head, batch });
```
**Why the batch is wrong.** One push routinely carries several issues' commits; any unpushed commit whose `Refs #N` is absent from the batch ships **unannounced**, undetectable from either side. **It is a union:** a batch member with no commits in the range is still named. **Do not restate the derivation** — it lives in the helper so it is *exercised*, not only asserted as text, and inherits the boundary anchoring stopping `#245` matching `#2453`.
**No push, no events (#3640, #4295):** a run that stops before Step 2.4 — *Stop* at Step 0, a failed set gate or pre-push test — pushes nothing, so events 3, 4 and 6 are not emitted — an opener with no push behind it leaves peers waiting for a closer.
**Resolve once, not per event** — the three are gated as one unit so a peer is never left holding an opener with no closer; deriving twice reintroduces that risk by another route. Pass the set to every `announce.js` call as `--issues`, comma-separated.
**Gated by project config (#2702).** Resolve **once per `/done` invocation**, before event 3: `node .claude/scripts/shared/lib/cross-session-config.js`. `groups.push` false → events 3, 4 and 5 **all emit nothing**, no `SendMessage` and no skip notice; push, CI arming and the STOP sequence otherwise unchanged. `notices` false → dispatch unchanged, the dispatch-caveat and skip-reason lines not printed. Absent object, or any omitted key → enabled.
**The three events are gated as ONE unit — the whole reason the setting is a group.** Every event 3 is followed by exactly one terminal event (4 or 5); a per-event toggle would leave a peer waiting forever, and grouping makes that **unrepresentable**. Never gate 3, 4 and 5 on separate reads, and never resolve twice within one invocation.
**Read the resolver; never re-derive the default inline.** **No per-invocation skip notice, deliberately;** discoverability lives in the startup `Peers:` row and `/x-session-config`.
| Event | When |
|---|---|
| 3 — push started | Step 2, **immediately before** `git push`, **once per push** — not once per issue in a deferred batch |
| 4 — armed | Step 3, at **arming time**, by `/done` — **not terminal** since #2716 |
| 6 — CI resolved | Step 3, when the watch completes, by the **arming session** — conditional, not promised |
**Event 3 fires only when a push occurs** — Step 2.1 finding nothing to push emits nothing and arms no watch.
**Every event 3 is followed by exactly one terminal event, on every path.** Both CI skips (`no push-triggered workflows`, `paths-ignore`) are terminal and emitted by `/done`, the only emitter — `ci-watch.js` is never launched on those paths.
**The armed-monitor event is NOT terminal (#2716).** It carries the run URL and states a result announcement *may* follow — never that one will. **#2660 stands:** `ci-watch.js` cannot call `SendMessage`, so the emitter is the **arming session**, back in a command context when its background task completes, emitting event 6 (`ci-resolved`) with the `overall`/`workflows[]` payload `ci-watch.js` already returns, `failedSteps[]` per workflow.
**The terminal event owns the cleanup (#2772).** Whichever fires — event 4 on a CI skip, event 6 when the watch resolves — removes the pinned base after reading it: `rm -f .tmp-push-base-$ISSUE.txt`.
**Re-derive before emitting event 6 if the set has left context.** The watch resolves long after Step 3 and compaction may land between; the base is on disk for exactly this reason, so `deriveAnnouncementIssues({base, head, batch})` reconstructs the set rather than the event falling back to the batch and reintroducing the defect at the last hop. Base file gone → name the batch and say the set could not be re-derived: a narrower answer stated as narrow, never a silent one.
**Pass it as a file — `ci-watch.js` stdout written to `.tmp-ci-result-$ISSUE.json`, then `--ci-result-file` (#2764, #2972);** `announce.js` hands it to the composer as one `ciResult` object. Remove the file after composing. **Pass `ci-watch.js` stdout unaltered — no translation (#2892).** It prints `overall` + `workflows[]` on **every** path: 2+ runs `{overall, workflows}`; one run its own fields (`found`, `conclusion`, `runId`, `name`, `url`, `duration`, `failedSteps`) plus `overall` and a one-entry `workflows`; no run `{found: false, conclusion: "no-run-found", overall: "no-run-found", workflows: []}`. `failedSteps` sits on each workflow, never top-level in the multi-run shape. `ci-resolved` renders `success`, `failure`, `cancelled`, `timeout`, `no-run-found` as what they are and refuses anything else (`shouldSend: false`, notice naming the value). Hand-mapping the output produced #2764 and #2892: `formatCiResolved` destructures `{issues, ciResult}`, so flat fields **sent** *"the outcome could not be read"* for a green run. Since #2764 `buildAnnouncement` **refuses** that payload (`shouldSend: false`, notice naming this key), matching the guard `CI_TERMINAL` has always had.
**Conditional, not promised.** The closer is emitted only if the arming session is re-invoked — measured for interactive, **not established** for headless `-p` — so the armed event says the follow-up is not guaranteed and that **the absence of one is not a verdict** (#2674). Silence never licenses "green".
**The two claims are mutually exclusive, and enforced.** Never keep "no further announcement will follow" while adding a follow-up; `tests/commands/done-ci-announcement.test.js` fails if this spec names `ci-resolved` and claims finality for the armed event together.
**The two CI skips stay terminal**: they arm no watch, so their finality is honest. Step 3 failing open over an unresolved range marks the payload **degraded**.
**A rejected push emits a correction** to the same peers, stating the commits remain local. `/done` is never made to wait for CI; `wait-for-ci.js` is never invoked from the announcement path.
**No receiving session runs git** — no pull offer, no `branch-sync-check.js` delegation, no working-tree mutation on receipt. **No announcement asserts a peer is "behind"**: a shared `HEAD` and index make that unreachable, and `branch-sync-check.js` reports `ahead` before the push and `up-to-date` after.
**Advisory, never a gate.** A helper that throws inside Step 2 does not abort the push.
---
## Error Handling
| Situation | Response |
|---|---|
| Issue not found | "Issue #N not found." → STOP |
| Issue already closed | "Issue #N is already closed." → skip |
| Issue still in_progress | "Complete work first via /work." → STOP |
| Issue in other status | "Move to in_progress first via /work." → STOP |
| No issues in review | "No issues in review." → STOP |
| `gh pmu` fails | "Failed to update issue: {error}" → STOP |
---
**End of /done Command**
