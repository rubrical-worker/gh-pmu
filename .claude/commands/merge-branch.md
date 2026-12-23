---
version: "v0.132.0"
description: Merge a branch to main through the IDPF framework's gated checks.
argument-hint: "[--skip-gates] [--dry-run] [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /merge-branch
Merge current branch to main with gated validation. For merges without version tags (features, refactoring). For versioned releases, use `/prepare-release`.
**Extension Points:** `.claude/metadata/extension-points.json` or `/extensions --list --command merge-branch`
---
## Arguments
| Argument | Description |
|----------|-------------|
| `--skip-gates` | Emergency bypass (caution) |
| `--dry-run` | Preview only |
| `--help` | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js merge-branch`, report its output, and STOP.

---
## Execution
**REQUIRED:**
1. Parse phases+extensions → `TaskCreate`
2. Task per active `USER-EXTENSION` block
3. Mark `in_progress` → `completed`
4. **Post-Compaction:** re-read spec, call `TaskList`, resume from first incomplete task

**Rules:** One task per numbered phase/step; one per active extension; skip commented-out; phase/step name as content.
---
## Pre-Checks
### Verify Feature Branch
```bash
BRANCH=$(git branch --show-current)
```
Must NOT be `main`. Typical: `feature/*`, `fix/*`, `idpf/*`, `patch/*`, `release/*`.
### Check Tracker
```bash
gh pmu branch current --json tracker
```
If present, closed at end.
---

<!-- USER-EXTENSION-START: pre-gate -->
<!-- USER-EXTENSION-END: pre-gate -->

## Phase 1: Gates
**If `--skip-gates`, skip to Phase 2.**
### Default Gates (Framework-Provided)
Always run (cannot disable):
#### Gate 1.1: No Uncommitted Changes
```bash
git status --porcelain
```
**FAIL if output non-empty.**
#### Gate 1.2: Tests Pass (#4461)
Runs the declared verification set, never a named runner: `resolveSuites()` (`.claude/scripts/shared/lib/test-runner.js`) once, then `sweepInvocations()` with `sweepScope: 'all'`, no `selections` — each run is its suite's `full` command, after any declared `prepare`. As `/work` Step 4f and `/qa --full-test`:
```bash
node -e "const t=require('./.claude/scripts/shared/lib/test-runner.js');const r=t.resolveSuites(process.cwd());console.log(JSON.stringify({source:r.source,...t.sweepInvocations({suites:r.suites,sweepScope:'all',source:r.source,error:r.error})}))"
```
Run every phase of every run in order from its `cwd`, continuing past a failure so no pass masks one. Report each command on its own line with its `classifyRunResult()` verdict verbatim, never re-derived. `manualOnly` (`execution: "manual-only"`) and `skipped` (`sweep: false`) suites are named **not run** — declared, not evidence, never a pass.
**FAIL if any command's verdict is not a pass**; a non-zero exit is a failure, never a skip. `source: "none"` (nothing is declared) and `source: "unreadable"` (config error) are each a gap, never green, named in the gate summary.

<!-- USER-EXTENSION-START: gates -->
#### Gate 1.3: E2E Tests Pass

**If `--skip-e2e` was passed, skip this gate.**

```bash
node .claude/scripts/e2e/run-e2e-gate.js
```

**Run it in the background** (Bash `run_in_background: true`), or in a terminal with no 10-minute limit: the suite runs longer than an agent Bash call's 10-minute foreground limit, which kills the gate before it prints any JSON. Wait for the exit notification, then read the JSON once it exits.

The script outputs JSON: `{"success": true/false, "testsRun": N, "testsPassed": N, "duration": N}`

**FAIL if `success` is false.**

E2E tests validate complete workflows against the test project.
<!-- USER-EXTENSION-END: gates -->

### Summary
- ✅ Passed
- ❌ Failed (with details)

**Any failure → STOP.**

<!-- USER-EXTENSION-START: post-gate -->
<!-- USER-EXTENSION-END: post-gate -->

---
## Phase 2: Create and Merge PR
### Step 2.0: GitHub Status Pre-flight (#4206)
At the start of Phase 2, before Step 2.1 (push), so no PR opens and no cleanup starts during an outage; advisory, never blocking:
```bash
node .claude/scripts/shared/lib/github-status.js --profile base-actions
```
Print `report` verbatim (non-operational `base-actions` components; active incidents with latest update). `prompt: true` → **ASK USER** via `AskUserQuestion`, options *Proceed*, *Stop*, header `GitHub status`; question `GitHub is not fully operational: proceed anyway?`; descriptions: *Proceed* continues; *Stop* → **STOP**, nothing pushed, no PR opened. `prompt: false` → continue with no prompt, `reachable: false` included (its report says no information is not the same as all clear).
### Step 2.1: Push
```bash
git push origin $(git branch --show-current)
```
### Step 2.2: Create PR
```bash
gh pr create --base main --head $(git branch --show-current) \
  --title "Merge: $(git branch --show-current)"
```

<!-- USER-EXTENSION-START: post-pr-create -->

### Wait for CI
```bash
node .claude/scripts/framework/wait-for-ci.js
```
<!-- USER-EXTENSION-END: post-pr-create -->

### Step 2.2a: Mergeability Gate
Ask GitHub whether the PR *can* merge before asking a human to review it. A conflicting branch otherwise surfaces at 2.5, after a reviewer approved a PR that could never merge.
```bash
gh pr view --json mergeable,mergeStateStatus
```
**Exempt from `--skip-gates`.** It waives **policy** gates (approval, tests); mergeability is a correctness precondition. Run on every path — solo repos merge only via `--skip-gates`.
| `mergeable` | Action |
|---|---|
| `MERGEABLE` | Report `✅ PR is mergeable — no conflicts with main`, continue to 2.3 |
| `CONFLICTING` | Report affected files, **STOP** — no approval ask, no merge attempt |
| `UNKNOWN` | Poll (below) |
**On `CONFLICTING`:** run `gh pr diff --name-only`. GitHub exposes no per-file conflict list, so this is the PR's changed-file set, not a conflict set — report it as where to look. User resolves: rebase onto `main` or merge `main` in, push, re-run.
**On `UNKNOWN`:** re-query at most **5** times, **2** seconds apart (~10s worst case). GitHub computes mergeability asynchronously. Still `UNKNOWN` after the final attempt → emit `⚠️ Mergeability unknown after 5 attempts — proceeding` and **continue**. Never block.
Read-only: no local merge, no `git fetch`, no working-tree change. `mergeable` reflects the merge GitHub would perform. Local dry-run merge was rejected (#2141); #2524 measured it at 197/351 pairings (56% false positives).

### Step 2.3: Wait for Approval
**ASK USER:** Review and approve the PR.
```bash
gh pr view --json reviewDecision
```
#### Gate 2.4: PR Approved
**FAIL if not approved** (unless `--skip-gates`).
### Step 2.4a: Announce the Merge to Every Peer (#2960)
Gates passed; the merge, tracker close and branch deletion that follow cannot be undone. Tell every other session here **before** any runs — a peer on `$BRANCH` is stranded once it is deleted.
```bash
node .claude/scripts/shared/announce.js --event branch-merge-starting --branch "$BRANCH"
```
Append `--issue <N>` when Pre-Checks found a tracker. The script composes the text (never hand-compose), names the merge **and** Step 3.3's remote-branch deletion, and routes it as a **forced broadcast**: every addressable peer, live `/overwatch` included, whatever `broadcast` says. Honors only the master switch (`enabled: false`, `IDPF_X_SESSION=off`, `discovery: false`); announcement groups do not apply.
`announcement.shouldSend` true → `SendMessage` to every `announcement.recipients` entry with `announcement.text`, then close out with the envelope's `dispatchReport` (`--dispatch-result sent|failed --ledger-id <id>`). A failed `SendMessage` is reported and recorded `failed`; the merge proceeds. `shouldSend` false (incl. `suppressed: true`) → report `announcement.notice` once, continue. **Advisory, never a gate:** nothing awaits delivery, a throwing helper does not stop the merge, no follow-up is sent.
### Step 2.5: Merge
```bash
node .claude/scripts/shared/merge-pr.js --pr "$(gh pr view --json number --jq .number)" --method merge
```
**The merge is scripted (#3491).** `merge-pr.js` re-reads the PR after any failed attempt, retries transient GitHub failures (`lib/gh.js` `isTransientError`) with backoff, and falls back to the REST merge endpoint with the same method once GraphQL attempts are exhausted; a non-transient failure (not mergeable, conflict, required check, head modified) fails at once. Report its envelope: `path` (`graphql`, `rest-fallback`, `already-merged` — merged by an attempt whose response was lost, a success), `mergeCommit`, and every `attempts[]` entry with its `requestId`. `ok: false` → report `reason` and `error` verbatim and STOP — never retry by hand, never `--admin`. **One exception — `reason: state-unknown` (#3520):** the merge call exited 0 but the PR's state could not be read, so the merge may have landed. Re-run the same `merge-pr.js` command once: a PR that did merge is then reported `ok: true`. A second `state-unknown` is reported verbatim and STOPs.

```bash
git checkout main
git pull origin main
```

<!-- USER-EXTENSION-START: post-merge -->
<!-- USER-EXTENSION-END: post-merge -->

### Step 2.6: Workstream Detection (Post-Merge)
After merge, check workstream plan:
1. **Read from disk:** no `.workstreams.json` → skip (standard merge, no workstream context; check first: the loader sets `error` for an absent file too). Else `loadWorkstreamsMetadata('.workstreams.json')`:
   - If `error` is set (unsafe branch name, unparseable file): report `error` verbatim and STOP this step — skip the rest of Step 2.6; the merge already completed.
   - If `found: false` with no `error`: skip.
2. **Check:** `postMergeWorkstreamCheck(metadata, mergedBranch)`. `isWorkstream: false` → skip. Returns report data only (`activeSiblings`, `allMerged`, `sharedModules`) — nothing in `plan-workstreams.js` writes `.workstreams.json`.
3. **Persist:** `updateStatus(mergedBranch, 'merged', '.')` from `.claude/scripts/shared/lib/workstream-utils.js`. Do **NOT** write `.workstreams.json` with the Write tool — `updateStatus()` writes atomically and enforces valid transitions; a direct write can tear the file. It re-reads from disk, so step 1's contract holds.
4. **Commit:** `git add .workstreams.json && git commit -m "Update workstream metadata: $BRANCH merged"`
5. **Sibling warning:** `activeSiblings` non-empty → `formatSiblingWarning(activeSiblings, sharedModules)`, display
6. **All merged:** `allMerged: true` → "All workstreams merged. Consider removing `.workstreams.json`."
---
## Phase 3: Cleanup
### Step 3.1: Close Tracker (if exists)
```bash
node .claude/scripts/shared/lib/active-label.js remove [TRACKER_NUMBER]
gh issue close [TRACKER_NUMBER] --comment "Branch merged to main"
```
### Step 3.2: Close Branch in Project
```bash
gh pmu branch close 2>/dev/null || echo "No branch to close"
```
### Step 3.3: Delete Branch
```bash
git push origin --delete $BRANCH
git branch -d $BRANCH
```

<!-- USER-EXTENSION-START: post-close -->
<!-- USER-EXTENSION-END: post-close -->

---
## Completion
- ✅ All gates passed
- ✅ PR created and merged
- ✅ Tracker closed (if applicable)
- ✅ Branch deleted
---
---
## Error Handling
| Condition | Cause | Resolution |
|---|---|---|
| `CONFLICTING` at 2.2a | Branch conflicts with `main`. **STOP** — no approval requested, no merge attempted. | Rebase onto `main` or merge `main` in, resolve, push, re-run `/merge-branch`. PR stays open; re-running re-queries it. |
| `UNKNOWN` after 5 attempts at 2.2a | GitHub had not computed mergeability within ~10s. **Not a failure** — warn and continue. | None. A real conflict still fails loudly at 2.5; the gate is an early warning, not the only guard. |
| `gh pr view` fails at 2.2a | Network failure, missing auth, or no PR for the current branch. | Report the `gh` error verbatim. Check `gh auth status` or confirm 2.2 created the PR, then re-run. |
| Not approved at Gate 2.4 | No approving review on the PR. | Obtain a review, or re-run with `--skip-gates` if project policy allows self-merge. `--skip-gates` does **not** bypass 2.2a. |
| `merge-pr.js` returns `ok: false` at 2.5 | Branch protection, a required check, or a conflict introduced after 2.2a. | Report the envelope's `reason` and `error` verbatim and STOP. Do not retry by hand, and do not use `--admin` or force-merge. |

## Comparison: /merge-branch vs /prepare-release
| Feature | /merge-branch | /prepare-release |
|---------|---------------|------------------|
| Version bump | No | Yes |
| CHANGELOG update | No | Yes |
| Git tag | No | Yes |
| GitHub Release | No | Yes |
| Gates | Yes | Yes (via validation) |
| PR to main | Yes | Yes |
| Close tracker | Yes | Yes |
| Delete branch | Yes | Yes |

**Use `/merge-branch`:** Feature, fix, non-versioned work.
**Use `/prepare-release`:** Versioned releases with CHANGELOG + tags.
### Step 4: Closing Cleanup
The prune is **part of** this step, and this step is **numbered** — `One task per numbered step` covers it, so an unpruned list surfaces as an unfinished task.

**Prune the task list** (unconditional — every path, including early-exit paths where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/merge-branch` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (user TODOs).

---
**End of Merge Branch**
