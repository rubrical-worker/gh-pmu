---
version: "v0.132.0"
description: Prepare a release by opening a PR, merging to main, and tagging, using the IDPF framework.
argument-hint: "[version] [--skip-coverage] [--skip-review] [--dry-run] [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /prepare-release
Validate, create PR to main, merge, and tag for deployment.
**Extension Points:** See `.claude/metadata/extension-points.json` or run `/extensions --list --command prepare-release`
## Arguments
| Argument | Description |
|----------|-------------|
| `[version]` | Version to release (e.g., v1.2.0) |
| `--skip-coverage` | Skip coverage gate |
| `--skip-review` | Skip the branch diff review gate (Step 2.1); skip recorded in the Summary Checklist |
| `--dry-run` | Preview without changes; the Step 2.1 review gate reports what it would review and runs no review |
| `--help` | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js prepare-release`, report its output, and STOP.

## Execution Instructions
**REQUIRED:** Before executing:
1. **Create Task List:** Parse phases and extension points, use `TaskCreate`
2. **Include Extensions:** Add task for each non-empty `USER-EXTENSION` block
3. **Track Progress:** Mark tasks `in_progress` → `completed`
4. **Post-Compaction:** Re-read spec and call `TaskList` to resume from first incomplete task
**Task Rules:** One task per numbered phase/step; one per active extension; skip commented-out extensions.
**Prompt shape (#3233).** Every **ASK USER** below follows `{frameworkPath}/Reference/AskUserQuestion-Shape.md`: context printed first as markdown (a results table where there are results), never an options table: Claude Code lists each option's number, label and `description` itself (#4359); a one-sentence question; unprefixed option labels (a prefixed label renders doubled, `1. 1.Proceed`); a one-line `description` per option stating what that choice does. What the user must see while choosing goes in the `question` text as plain lines, never a markdown table, above the question sentence; no option carries `preview` (2.1.339 refuses it, #4353). Each prompt names its context, question, options and descriptions; `.claude/hooks/ask-question-shape-hook.js` acts on the tool's hard limits (blocks more than 4 options, trims a header over 12 characters) and refuses an option `preview` or a multi-line option `description` (#4498); the rest of the shape is convention.

## Pre-Checks
### Check for Uncommitted Changes

```bash
git status --porcelain
```

**If empty (clean):** Proceed silently. **If non-empty (dirty):** print the changes as a table (`Status`, `Path`), then present via `AskUserQuestion` with the unprefixed options below:

```javascript
AskUserQuestion({
  questions: [{
    question: "Uncommitted changes found: how should the release proceed?",
    header: "Dirty tree",
    options: [
      { label: "Stage and commit all", description: "Runs git add -A, asks for a commit message, commits, then continues on a clean tree" },
      { label: "Let me review first", description: "Stops here, nothing staged or committed; handle the changes, then re-run /prepare-release" },
      { label: "Continue anyway", description: "Proceeds with the changes uncommitted; they can be lost when the branch is closed" }
    ],
    multiSelect: false
  }]
});
```

- **"Stage and commit all":** Ask for commit message, then `git add -A && git commit -m "<message>"`. Report commit. Continue.
- **"Let me review first":** Report `"Stopping. Review uncommitted changes, then re-run /prepare-release."` → **STOP**
- **"Continue anyway":** Report `"⚠️ Warning: Proceeding with uncommitted changes."` Continue.

### Verify Current Branch

```bash
git branch --show-current
```

Record as `$BRANCH`.

### Auto-Create Release Branch (if on main)
**If `$BRANCH` is `main`:**
1. Analyze commits: `git log $(git describe --tags --abbrev=0)..HEAD --oneline`
2. Recommend version based on commit analysis
3. **ASK USER:** Confirm version (e.g., `v0.26.0`) — print the commit analysis (commits by type, recommended bump) as a table; options *Use <version>*, *Another version*, *Stop*; question `Create release/<version> from main?`; descriptions: *Use <version>* creates and checks out `release/<version>` locally and continues; *Another version* asks for the version, then creates that branch; *Stop* creates nothing.
4. **If `--dry-run`:** Report "Would create branch: release/v0.26.0" and stop.
5. Create release branch:
   ```bash
   gh pmu branch start --name "release/$VERSION"
   git checkout "release/$VERSION"
   ```
   **Not pushed here (#3364)** — Step 3.2 publishes it with the prep commit; a push now runs CI on a head superseded moments later.
6. Update `$BRANCH` to `release/$VERSION`
7. Report: "Created release branch: release/$VERSION. Continuing..."
**If NOT `main`:** Continue with existing working branch.

### Check for Incomplete Issues
Preview what Step 4.3's close will move, by the close's own rule (#2878):

```bash
gh pmu branch close "$BRANCH" --dry-run
```

Name `$BRANCH` explicitly (required when more than one branch is active). **Show the output verbatim; do not parse it or add `--json`.** It prints `Would move N incomplete issue(s) to backlog:` then one `#N - title` line per issue, and changes nothing. The close moves every open tracker sub-issue except Parking Lot, keyed on open/closed and tracker membership — not board Status — so a `gh pmu list --status` filter answers a different question.

- **No issues listed:** say so explicitly — "No incomplete issues: Step 4.3's close will move nothing." — and proceed. Never infer an empty result from silence.
- **Issues listed:** **ASK USER** via `AskUserQuestion`, naming them: print them as a table (`#`, `Title`, `Status`); options *Transfer*, *Continue anyway*, *Stop*; question `<N> incomplete issues move to Backlog at Step 4.3: how to proceed?`; each option's one-line `description` states its effect:
  - **Transfer** — `/transfer-issue` to another branch, re-run the dry-run, ask again.
  - **Continue anyway** — first state: "Step 4.3 will move #N, #N… to Backlog and clear their Branch field." Then proceed.
  - **Stop** — halt now, before Phase 1; nothing has changed.

<!-- USER-EXTENSION-START: pre-phase-1 -->
<!-- USER-EXTENSION-END: pre-phase-1 -->

## Phase 1: Analysis

### Step 1.1: Analyze Changes

```bash
git log $(git describe --tags --abbrev=0)..HEAD --oneline
```

### Analyze Commits

```bash
node .claude/scripts/shared/analyze-commits.js
```

Outputs JSON: `lastTag`, `commits`, `summary` (counts by type). This is the **commit inventory** the changelog consumes — it **does not decide the version**.

### Recommend Version

```bash
node .claude/scripts/shared/recommend-version.js
```

**`recommend-version.js` is authoritative for the version bump (#2602).** When the two disagree its verdict governs, and `analyze-commits.js`'s `summary` counts are not evidence against it: `analyze-commits.js` reads conventional-commit prefixes only; `recommend-version.js` falls back to `Refs #N` → issue-label lookup, then keyword heuristics. Under a `Refs #N` convention every commit types as `other`, so `summary` reads `feat: 0, fix: 0` on **every** release — "this classifier cannot see them", not "no features".

<!-- USER-EXTENSION-START: post-analysis -->

### Documentation Review

Check if docs need updates based on changes:

- [ ] `docs/commands.md` - if commands/flags changed
- [ ] `docs/configuration.md` - if config options changed
- [ ] `README.md` - if user-facing features changed

**Only update if changes affect documentation.**

### E2E Impact Analysis

```bash
node .claude/scripts/e2e/analyze-e2e-impact.js
```

The script analyzes which E2E tests may be impacted by changes:
- `impactedTests`: Test files that cover changed commands
- `newCommandsWithoutTests`: Commands modified without E2E coverage
- `recommendation`: Suggested test review actions

**If `newCommandsWithoutTests` is non-empty, warn user about missing coverage.**

<!-- USER-EXTENSION-END: post-analysis -->

**ASK USER:** Confirm version before proceeding. Print the Phase 1 analysis (commits by type, recommended version) as a table; options *Proceed*, *Stop*; question `Proceed with <version>?`; descriptions: *Proceed* continues to Phase 2 validation; *Stop* ends here, nothing changed.

## Phase 2: Validation

<!-- USER-EXTENSION-START: pre-validation -->
### Handle Incomplete Issues

If incomplete issues exist, prompt user:
- Transfer to next release
- Return to backlog
- Block release (cannot proceed with open issues)

### Lint Gate

```bash
node .claude/scripts/prepare-release/lint.js
```

The script outputs JSON: `{"success": true/false, "message": "..."}`

**If `success` is false, STOP and report the error.**

Runs `golangci-lint run --timeout=5m` to catch lint errors before tagging.

<!-- USER-EXTENSION-END: pre-validation -->

<!-- USER-EXTENSION-START: post-validation -->

### Step 2.1: Run Tests

```bash
go test ./...
```

### Coverage Gate

**If `--skip-coverage` was passed, skip this section.**

```bash
node .claude/scripts/prepare-release/coverage.js
```

The script outputs JSON: `{"success": true/false, "message": "...", "data": {"coverage": 87.5}}`

**If `success` is false, STOP and report the error.**

Coverage metrics include total percentage and threshold comparison.

**Threshold:** `COVERAGE_THRESHOLD` in `coverage.js` is the gate's only threshold; the script reports it as `data.threshold`. No `.gh-pmu.json` setting overrides it (#904; #902 removed the `release` section from the schema).

### E2E Gate

**If `--skip-e2e` was passed, skip this section.**

```bash
node .claude/scripts/e2e/run-e2e-gate.js
```

**Run it in the background** (Bash `run_in_background: true`), or in a terminal with no 10-minute limit: the suite runs longer than an agent Bash call's 10-minute foreground limit, which kills the gate before it prints any JSON. Wait for the exit notification, then read the JSON once it exits.

The script outputs JSON: `{"success": true/false, "testsRun": N, "testsPassed": N, "duration": N}`

**If `success` is false, STOP and report the error.**

E2E tests validate complete workflows against the test project.
<!-- USER-EXTENSION-END: post-validation -->

### Step 2.1: Branch Diff Review Gate
Refuses a release with an unreviewed change or an introduced high-severity finding; runs before Phase 3 touches version files.
- `--skip-review` → report `Review gate skipped (--skip-review).` and continue, even with `--dry-run`; the reference below is not read.
- Otherwise read `{frameworkPath}/Reference/code-review-execution.md` and execute its § Release Review Gate with `<command>` = `prepare-release` — the whole gate (base, empty diff, `lastDiffReview` freshness, inline `/code-review --diff` on a missing/stale record, `--dry-run`, severity policy), shared with `/prepare-beta`.
- The file cannot be read → **STOP** with `Review gate could not read {frameworkPath}/Reference/code-review-execution.md; /prepare-release stopped.` The gate never passes unread.
**ASK USER:** Confirm validation passed. Print the Phase 2 results as a table (check, result: Step 2.0 helpers, the validation phases, coverage, the review gate); options *Continue*, *Stop*; question `Validation for <version> passed: continue to Phase 3?`; descriptions: *Continue* lets Phase 3 edit the version files and CHANGELOG; *Stop* ends before any file is edited.

## Phase 3: Prepare

### Step 3.1: Update Version Files

| File | Action |
|------|--------|
| `CHANGELOG.md` | Add new section following Keep a Changelog format. **Lead contract — see below.** |
| `README.md` | Update version badge or header |
| `README-DIST.md` | **If present** — verify skill/specialist counts match actuals, license populated. Absent in most consuming projects |
| `framework-config.json` | (Self-hosted only) Update `frameworkVersion` and `installedDate` |

**CHANGELOG heading format (#3877).** The new section's heading is exactly `## [X.Y.Z] - YYYY-MM-DD` — the version with no leading `v`, in brackets, then the release date (`## [1.8.0] - 2026-11-22`). `update-release-notes.js` finds the section by this heading at Step 4.8, after the tag is pushed; a `## [vX.Y.Z]` heading is not found there. Step 3.2 checks it before the commit.
**CHANGELOG lead contract (#2777).** The *lead* is the prose between the version heading and `**Upgrade notes:**`. `update-release-notes.js` copies it verbatim into the GitHub release body, so it is the first thing a user installing this release reads. Write it as a user would read it on the releases page:
- **One short paragraph, about three to five sentences**, saying what is new and what changed for the user.
- **No bug narrative, no root-cause explanation, no post-mortem of the release run itself.** Those have homes — `Construction/Design-Decisions/` and the release test plan — and repeating them at the top of the release page adds length and reads as an incident report.
- **Validation findings from Phase 2 go in the release test plan**, with at most a one-line pointer from the changelog.
- **Do not repeat the counts.** `update-release-notes.js` prepends its own `Feature release with N new features, M changes, and K fixes.` summary, so a lead opening with the same counts publishes them twice.
Structured parts unchanged: `**Upgrade notes:**` bullets and the `### Added` / `### Changed` / `### Fixed` lists already carry the detail and are what a reader scans.
<!-- USER-EXTENSION-START: pre-commit -->
### Update Version Constant

Update `internal/version/version.go` — set `Version` constant to new version (e.g., `const Version = "1.2.0"`).
<!-- USER-EXTENSION-END: pre-commit -->

### Step 3.1b: GitHub Status Pre-flight (#4206)
Before Step 3.2 (first push) and every CI wait; advisory, never blocking:
```bash
node .claude/scripts/shared/lib/github-status.js --profile base-actions
```
Print `report` verbatim (non-operational components, active incidents). `prompt: true` → **ASK USER** via `AskUserQuestion`, options *Proceed*, *Stop*, header `GitHub status`; question `GitHub is not fully operational: proceed anyway?`; descriptions: *Proceed* continues; *Stop* → **STOP**, nothing pushed or tagged; edits and any commit made by earlier steps stay local. `prompt: false` → continue with no prompt, `reachable: false` included (its report says no information is not the same as all clear).
### Step 3.2: Commit Preparation
**CHANGELOG heading check (#3877).** Before the commit, confirm Step 4.8 will find the section Step 3.1 wrote — the same `extractChangelogSection` lookup, run now instead of after the tag push:
```bash
node .claude/scripts/shared/update-release-notes.js --check "$VERSION"
```
**Exit 1 STOPs the release here**, before anything is committed, pushed or tagged: report its `message` and `expectedHeading` (`## [X.Y.Z] - YYYY-MM-DD`), fix the CHANGELOG heading, and re-run the check. **Exit 0** passes: report its `message`, which carries the section's `counts` per `###` category (#3968) — a category missing or short there means the section ended early, so fix the CHANGELOG before the commit. It reads only and publishes nothing.

```bash
for path in CHANGELOG.md README.md README-DIST.md Docs/; do
  if [ -e "$path" ]; then git add "$path"; fi
done
git commit -m "chore: prepare release $VERSION"
```
**Pre-push test run (#3677).** Before the push, run the tests covering every file this branch's unpushed commits changed — the release test plan's commit and the prep commit together, not the prep commit alone. The shared helper (#3973, the same run `/done` Step 0 makes) resolves the range — `@{u}..HEAD`, or the merge-base with the default branch for a release branch with no upstream yet — and runs the declared suites over it, each narrowed by its own selector (`sweepSelect`) as `/work` Step 4f does:
```bash
node .claude/scripts/shared/lib/pre-push-tests.js
```
Run it with `run_in_background: true` — a suite can outlast the Bash tool's limit — and read the envelope when it completes; a run that ends with no envelope is a `stop`.
Report each run's line with its `selection`. The commands come from the declared suites; this step names no runner. Act on `verdict`:
- **A failing selected test STOPs before the push** (`fail`, exit 1). Name each failing test and its suite from the run's `outputTail`, fix it in the prep commit (`git commit --amend`), and re-run this step. Nothing is pushed yet, so no CI run is spent on the defect.
- **`untested`** (no declared suite, or declared suites none of which was swept for these files — its `reason` names the unswept suites; report it, never "no declared suite") **and `partial`** (a selector chose no test — in `notAPass`) **are reported, never treated as a pass.** Name the untested files and continue to the push: the PR run is their first test. `stop` (exit 1) — the range could not be resolved, or `framework-config.json` is unreadable — STOPs, as at Step 4f.
```bash
if git rev-parse --abbrev-ref --symbolic-full-name @{u} >/dev/null 2>&1; then
  git push
else
  git push -u origin "$BRANCH"
fi
```
**One push publishes the branch (#3364).** A branch tracking an upstream gets the bare `git push`; a release branch just auto-created has none, so this push publishes it with the prep commit and sets the upstream.
**The PR opens after the prep push (#3971).** This step opens no PR; Step 4.1 opens it on the pushed prep commit, so the release gets one `pull_request` run, on the head it merges (opening first ran the full suite twice). A PR already open still gets the prep commit as a new head.
**Stage only what exists (#2602).** `git add` on a missing pathspec is **fatal** (exit 128) — nothing staged, no commit; `README-DIST.md` exists in almost no consuming project. Adjust the path list to this project's release files. **Casing is load-bearing:** the pathspec must match how git tracks the directory (`Docs/` here) — a wrong case is fatal on a case-sensitive filesystem and silent on Windows and macOS.

<!-- USER-EXTENSION-START: post-prepare -->
### Wait for CI

```bash
node .claude/scripts/shared/wait-for-ci.js
```

The script polls CI status every 60 seconds (5-minute timeout).

**If CI fails, STOP and report the error.**
<!-- USER-EXTENSION-END: post-prepare -->

**CI is gated on the PR (#3776).** Do not wait for CI here: continue to Step 4.1. The PR's checks run on this head and gate the release — Step 4.2 shows them before the merge is approved.

## Phase 4: Git Operations

### Step 4.1: Create PR to Main
Open the PR on the prep commit Step 3.2 pushed; skip the create when a PR to main is already open:
```bash
OPEN_PRS=$(gh pr list --head "$BRANCH" --base main --state open --json number --jq length) \
  || { echo "STOP: gh pr list failed (exit $?); cannot tell whether a PR to main is open" >&2; exit 1; }
case "$OPEN_PRS" in
  ''|*[!0-9]*) echo "STOP: gh pr list returned \"$OPEN_PRS\", not a PR count" >&2; exit 1 ;;
esac
if [ "$OPEN_PRS" = "0" ]; then
  gh pr create --base main --head "$BRANCH" --title "Release $VERSION"
fi
```
**A failed lookup STOPs.** `gh pr list` failing (auth, network, rate limit) or printing anything but a count → report its error and STOP; an unanswered lookup never reads as "a PR is already open". Create only on a confirmed `0`.

<!-- USER-EXTENSION-START: post-pr-create -->

### Wait for CI
```bash
node .claude/scripts/shared/wait-for-ci.js
```
**If CI fails, STOP and report.**

<!-- USER-EXTENSION-END: post-pr-create -->

### Step 4.2: Merge PR
**ASK USER:** Approve and merge. Print the PR (number, URL, checks) as a table; options *Approve and merge*, *Stop*; question `Merge PR #<N> into main?`; descriptions: *Approve and merge* announces the release, merges, then closes the tracker and tags; *Stop* leaves the PR open, nothing merged.
**Once approved, announce the release to every peer before merging (#2960).** The merge to `main`, tracker close, tag push that starts the distribution deploy and branch deletion all follow, and none can be undone:
```bash
node .claude/scripts/shared/announce.js --event release-starting --branch "$BRANCH" --tag "$VERSION"
```
Script composes the text (never hand-compose); **forced broadcast** — every addressable peer, live `/overwatch` included, whatever `broadcast` says — honoring only the master switch (`enabled: false`, `IDPF_X_SESSION=off`, `discovery: false`); announcement groups do not apply. `announcement.shouldSend` true → `SendMessage` to every `announcement.recipients` entry with `announcement.text`, then close out with the envelope's `dispatchReport` (`--dispatch-result sent|failed --ledger-id <id>`). A failed `SendMessage` is reported and recorded `failed`; the release proceeds. `shouldSend` false → report `announcement.notice` once, continue. **Advisory, never a gate:** nothing awaits delivery, no follow-up is sent.

```bash
node .claude/scripts/shared/merge-pr.js --pr "$(gh pr view --json number --jq .number)" --method merge
```
**The merge is scripted (#3491):** `merge-pr.js` retries transient GitHub failures with backoff, falls back to the REST merge endpoint, and fails a non-transient failure at once. Report its envelope: `path` (`graphql`, `rest-fallback`, `already-merged` — merged by an attempt whose response was lost, a success), `mergeCommit`, and every `attempts[]` entry with its `requestId`. `ok: false` → report `reason` and `error` verbatim and STOP — never retry by hand, never `--admin`. **One exception — `reason: state-unknown` (#3520):** the merge may have landed; re-run the same `merge-pr.js` command once (a merged PR then reports `ok: true`). A second `state-unknown` is reported verbatim and STOPs.

### Step 4.3: Close Branch Tracker
Preview again — work may have landed or been transferred since Check for Incomplete Issues — and show the output verbatim:

```bash
gh pmu branch close "$BRANCH" --dry-run
```

Then close. `--yes` stays (stdin is not interactive) but runs only after the list above was shown; the close never moves an issue the user has not seen.

```bash
gh pmu branch close "$BRANCH" --yes
```

### Step 4.4: Switch to Main

```bash
under_link() {  # true when a parent directory of path $1 is a junction or symlink
  d="$1"
  while :; do
    case "$d" in */*) d="${d%/*}" ;; *) return 1 ;; esac
    [ -L "$d" ] && return 0
  done
}
EARLIER=$(git stash list --format='%gd %gs' | while IFS= read -r l; do
  case "$l" in *": prepare-release $VERSION") echo "${l%% *}"; break ;; esac
done)
[ -z "$EARLIER" ] \
  || { echo "STOP: an earlier Step 4.4 run left $EARLIER (prepare-release $VERSION); restore it first (see Re-running after a STOP), then re-run this step" >&2; exit 1; }
LINKED_CHANGED=0; STASH=()  # changed tracked paths not under a link; a linked one is never named
git diff --quiet --no-renames HEAD; [ $? -le 1 ] \
  || { echo "STOP: git diff HEAD failed; nothing stashed, main not moved" >&2; exit 1; }
while IFS= read -r -d '' p; do
  if under_link "$p"; then LINKED_CHANGED=1; else STASH+=(":(literal)$p"); fi
done < <(git diff --name-only -z --no-renames HEAD)

before=$(git stash list | wc -l)
if [ "$LINKED_CHANGED" -eq 0 ]; then
  git stash push -m "prepare-release $VERSION" \
    || { echo "STOP: git stash push failed (exit $?); nothing moved" >&2; exit 1; }
elif [ ${#STASH[@]} -gt 0 ]; then
  git stash push -m "prepare-release $VERSION" -- "${STASH[@]}" \
    || { echo "STOP: git stash push failed (exit $?); nothing moved" >&2; exit 1; }
fi
after=$(git stash list | wc -l)

git fetch origin main \
  || { echo "STOP: git fetch origin main failed (exit $?); main not moved, stash left unpopped" >&2; exit 1; }
MERGE_SHA=$(git rev-parse --verify -q 'FETCH_HEAD^{commit}') \
  || { echo "STOP: cannot resolve the fetched origin/main; main not moved, stash left unpopped" >&2; exit 1; }
git merge-base --is-ancestor main "$MERGE_SHA" \
  || { echo "STOP: local main ($(git rev-parse --short main)) cannot fast-forward to origin/main ($MERGE_SHA); main not moved, stash left unpopped" >&2; exit 1; }
git diff --quiet --no-renames HEAD "$MERGE_SHA"; [ $? -le 1 ] \
  || { echo "STOP: git diff HEAD $MERGE_SHA failed; main not moved, stash left unpopped" >&2; exit 1; }
LINKED=(); PLAIN=(); WRITES=()
while IFS= read -r -d '' p; do
  if under_link "$p"; then LINKED+=("$p"); else PLAIN+=("$p"); fi
done < <(git diff --name-only -z --no-renames HEAD "$MERGE_SHA")
for p in "${LINKED[@]}"; do git cat-file -e "$MERGE_SHA:$p" 2>/dev/null && WRITES+=("$p"); done
if [ ${#WRITES[@]} -gt 0 ]; then
  echo "STOP: moving to $MERGE_SHA would write through a junction or symlink: ${WRITES[*]}; main not moved, stash left unpopped" >&2; exit 1
elif [ ${#LINKED[@]} -eq 0 ]; then
  git checkout -q -B main "$MERGE_SHA" \
    || { echo "STOP: git checkout to $MERGE_SHA failed; stash left unpopped" >&2; exit 1; }
else
  # The merge only deletes paths under a link: move main and the index, and
  # update the working tree for every other changed path, never through the link.
  # Like checkout -B, refuse to overwrite a local change or an untracked file first.
  DIRTY=()
  for p in "${PLAIN[@]}"; do
    if git cat-file -e "HEAD:$p" 2>/dev/null; then
      git --literal-pathspecs diff --quiet HEAD -- "$p" || DIRTY+=("$p")
    elif [ -e "$p" ] || [ -L "$p" ]; then DIRTY+=("$p"); fi
  done
  if [ ${#DIRTY[@]} -gt 0 ]; then
    echo "STOP: local changes or untracked files at paths the merge writes: ${DIRTY[*]}; move or commit them, main not moved, stash left unpopped" >&2; exit 1
  fi
  OLD_MAIN=$(git rev-parse main); OLD_REF=$(git symbolic-ref -q HEAD || git rev-parse HEAD)
  if ! { git update-ref refs/heads/main "$MERGE_SHA" "$OLD_MAIN" && git symbolic-ref HEAD refs/heads/main && git reset -q "$MERGE_SHA"; }; then
    # Undo whichever links of the chain ran; the working tree was never touched.
    case "$OLD_REF" in refs/*) restore_head=(git symbolic-ref HEAD "$OLD_REF") ;; *) restore_head=(git update-ref --no-deref HEAD "$OLD_REF") ;; esac
    if git update-ref refs/heads/main "$OLD_MAIN" && "${restore_head[@]}" && git reset -q; then
      echo "STOP: moving main to $MERGE_SHA failed; rolled back main to $OLD_MAIN and HEAD to $OLD_REF, working tree untouched; stash left unpopped" >&2
    else
      echo "STOP: moving main to $MERGE_SHA failed and the rollback did not complete; run: git update-ref refs/heads/main $OLD_MAIN && ${restore_head[*]} && git reset -q — stash left unpopped" >&2
    fi
    exit 1
  fi
  for p in "${PLAIN[@]}"; do
    if git cat-file -e "$MERGE_SHA:$p" 2>/dev/null; then git --literal-pathspecs checkout -q "$MERGE_SHA" -- "$p"; else rm -f -- "$p"; fi \
      || { echo "STOP: main is at $MERGE_SHA but $p was not updated; see Re-running after a STOP; stash left unpopped" >&2; exit 1; }
  done
  echo "Left in place under a junction or symlink, now untracked: ${LINKED[*]}"
fi

[ "$(git rev-parse HEAD)" = "$MERGE_SHA" ] \
  || { echo "STOP: HEAD is not the merge commit $MERGE_SHA after the move; stash left unpopped" >&2; exit 1; }
if [ "$after" -gt "$before" ] && [ "$(git rev-parse HEAD)" = "$MERGE_SHA" ]; then git stash pop; fi
```

**Note:** the stash holds uncommitted `settings.local.json` permission entries.
**Pop only when something was stashed (#2602).** On a clean tree `git stash` saves nothing, then `git stash pop` exits **1** (`No stash entries found.`) before an irreversible tag. The guard compares `git stash list` counts, not tree dirtiness (`git status --porcelain` can show changes the stash declines to save).
**`main` moves straight to the merge commit, or the step STOPs (#4302).** The fetched `origin/main` is `MERGE_SHA`; `main` moves only on a fast-forward to it, via `checkout -B` from the release branch (no `git pull`: an aborted pull left `main` stale and the pop ran onto it). Any failure prints `STOP` after git's error and exits, stash saved: follow **Re-running after a STOP**. The pop also requires HEAD = `MERGE_SHA`.
**Re-running after a STOP (#4302).** A re-run would stash nothing and never pop the saved `prepare-release $VERSION` entry, so the step STOPs at start while it exists, naming it. Before re-running:
1. `main is at $MERGE_SHA but <path> was not updated` → `git status`; `git restore` each modified or deleted path, delete each listed untracked file `MERGE_SHA` removed; never touch a path under a junction or symlink. `rolled back` → nothing to restore. `rollback did not complete` → first run the printed commands.
2. `git stash pop <entry>` (the entry the STOP named).
3. Fix the reported cause, re-run this step.
**Nothing under a junction is deleted or rewritten (#4302).** In a hub project `.claude/scripts/shared` and siblings are junctions into the shared hub; git writing a tracked path under one writes the hub. `under_link` flags a path with any junction/symlink parent (`[ -L ]` sees both in Git Bash):
- **Stash** never names a linked path, not even as an exclusion (git refuses a pathspec beyond a symlink, failing the stash on Linux/macOS): no linked path changed → stash everything; else stash only the changed non-linked paths (`:(literal)`), or nothing if none.
- **No changed linked path** → `checkout -B`.
- **Merge only deletes linked paths** → `main` and the index move via `update-ref`/`symbolic-ref`/`reset`; other changed paths are written, after a STOP on any local change or untracked file there (as `checkout -B` refuses). Linked paths stay, untracked, named.
- **Merge would write a linked path** → STOP naming it before `main` moves; move it by hand (e.g. junction → plain directory), re-run.

### Step 4.4a: Merge-Commit CI Gate
After Step 4.4, `main` is at the commit Step 4.6 tags. First decide whether the PR runs already tested that commit's tree:
```bash
MERGE_SHA=$(git rev-parse HEAD)
PR_MERGE_SHA=$(gh pr view "$BRANCH" --json mergeCommit --jq '.mergeCommit.oid')
node .claude/scripts/shared/wait-for-ci.js --pr-tested --pr "$BRANCH" --sha "$MERGE_SHA"
```
It prints `{ path, reason, runId, runs, workflows }` and waits nothing:
- **`path` is `skip`** → report "Merge commit $MERGE_SHA carries the PR-tested tree — verdict from PR run(s):" with each `runs[]` workflow, `runId` and `url`; continue to the pre-tag extension point without waiting.
- **`path` is `wait`** → report its `reason`, then make sure every workflow that gated the merge runs on **that** commit before tagging (#3676). The decision also prints `dispatch` and `undispatchable`: file names of workflows that run on `pull_request` into the default branch but not on a push to it, so no push run tests the merge commit.
  - **`planKnown` is `false` → STOP before tagging.** The decision could not tell which workflows gated the merge (a lookup failed, or a workflow could not be read), so an empty `dispatch` proves nothing. Report its `reason`, fix the cause, and re-run from this step.
  - **`undispatchable` is non-empty → STOP before tagging.** Name each: the merge commit's tree was never tested by it and it has no `workflow_dispatch` trigger to start it on `main`. Add the trigger or run it on `main` another way, then re-run from this step.
  - **For each `dispatch` entry** (`WF`), start it on `main` and wait on that workflow's run for the merge commit:
```bash
gh workflow run "$WF" --ref main
node .claude/scripts/shared/wait-for-ci.js --sha "$MERGE_SHA" --workflow "$WF" --timeout 900
```
  **Exit 3 on a dispatched wait STOPs before tagging** — the run was started and never appeared on `MERGE_SHA` (`main` moved again, or the dispatch failed), so the commit to be tagged is untested. `--workflow` keeps a push run that finishes first from standing in for it. Exit 1, 2, 5 or 6 is handled as below.
  - Then wait on the push-triggered runs for the commit:
```bash
node .claude/scripts/shared/wait-for-ci.js --sha "$MERGE_SHA" --timeout 900
```
**If `MERGE_SHA` differs from `PR_MERGE_SHA`, report both SHAs before waiting** — `main` moved after the merge, and the decision returns `wait`. Wait on `MERGE_SHA` regardless: it is what Step 4.6 tags.
**Why the wait can be skipped (#3444).** The decision skips only on evidence: `MERGE_SHA` is the PR's merge commit, its tree equals the PR head's, and every workflow the merged tree runs on push to the default branch also runs on `pull_request` and passed on the PR head with no skipped job — as did every workflow that runs only on a pull_request into the default branch (#3676). Workflows pair with runs by workflow id, never by name. Missing evidence — a push-only workflow, a skipped PR job, a missing or unsuccessful PR run, a failed `gh`/`git` lookup — returns `wait` with that reason; it never skips on missing evidence. Step 4.7's tag-scoped wait is unaffected.
**On exit 1, 2 or 5 (failed, timed out, or still running at the cap), STOP before tagging.** Report the payload's `runId` and `conclusion` (or `status`) and the run's URL (`gh run view <runId> --json url --jq .url`). Do not continue to Step 4.6: the tag push is irreversible and starts any distribution deploy.
**On exit 6 (`job_stuck`), STOP and report the named job:** `data.job.name`, `data.condition` (`not_started` or `stalled`), `data.waitedMs`. The job stuck again after the script's one cancel and re-run, or the retry itself failed — then `data.retry.error` names the failed step and the run may be left cancelled, not re-run. Check the runner before re-running this step (#4289).
**On exit 3 (`no_runs` / `no_executing_runs`) from the push-run wait: report "No CI run on merge commit $MERGE_SHA — continuing without a post-merge gate." and continue.** Since #3676 exit 3 here never hides a workflow that gated the PR: with the plan known, each was dispatched above, or the step stopped, so exit 3 means no workflow covers `main` at all.
**Why exit 3 continues here when Step 4.7 STOPs (#3255, #2952).** Step 4.7 first establishes that a tag-triggered workflow exists; this step does not, and for a project running CI on pull requests only no run on the merge commit is the honest outcome. `wait-for-ci.js` waits out a 90-second registration window before `no_runs`.
**Scoped to the SHA, never the branch.** `--branch main` would let any other `main` run supply the verdict; `--sha` gates exactly the tagged commit.

<!-- USER-EXTENSION-START: pre-tag -->
### Important Rules

1. **NEVER skip CI verification** - Always wait for green CI
2. **NEVER auto-create tags** - Always get user confirmation
3. **NEVER guess version numbers** - Base on actual commit analysis
4. **ALWAYS show changes before committing** - User must approve
5. **NEVER declare release complete after pushing tag** - Monitor until assets uploaded
6. **ALWAYS verify release assets exist** - Run `gh release view` to confirm
<!-- USER-EXTENSION-END: pre-tag -->

### Step 4.5: Remove Active Label

```bash
node .claude/scripts/shared/lib/active-label.js remove [TRACKER_NUMBER]
```

### Step 4.6: Tag and Push
**ASK USER:** Confirm ready to tag. Print the tag, commit and merge-commit CI result as a table; options *Tag and push*, *Stop*; question `Tag and push <version>?`; descriptions: *Tag and push* creates the annotated tag and pushes it, starting the distribution deploy; *Stop* creates no tag.

```bash
git tag -a $VERSION -m "Release $VERSION"
echo "$VERSION | gates passed | $(git rev-parse HEAD)" > .release-authorized
git push origin $VERSION; rc=$?
rm -f .release-authorized
exit $rc
```

**Note:** `.release-authorized` is the marker `.claude/hooks/pre-push` requires before allowing a `v*` tag push; its contents become the release audit record. Cleanup is unconditional — the exit code is captured **before** `rm -f` and propagated after, so a failed push never leaves a marker that authorizes the next tag push with no gate having run.

### Step 4.7: Wait for CI on the Pushed Tag
**Conditional:** the wait is only meaningful if some workflow triggers on a tag.

```bash
grep -lE '^[[:space:]]*tags:' .github/workflows/*.yml .github/workflows/*.yaml 2>/dev/null
```

**If nothing matches:** skip with a message naming the reason: `No tag-triggered workflows detected — skipping post-tag CI wait.`
**If a tag-triggered workflow exists:**
```bash
node .claude/scripts/shared/wait-for-ci.js --branch $VERSION --timeout 900
```
**If the run fails or times out, STOP and report** its URL and conclusion. Do not continue to Step 4.8 — the tag is already pushed, so this is the last point at which a broken publish can be caught before the release is announced.
**On exit 6 (`job_stuck`), STOP and report the named job:** `data.job.name`, `data.condition` (`not_started` or `stalled`), `data.waitedMs`. The job stuck again after the script's one cancel and re-run, or the retry itself failed — then `data.retry.error` names the failed step and the run may be left cancelled, not re-run. Check the runner before re-running this step (#4289).
**On exit 3 (`no_runs` / `no_executing_runs`): report "expected run not found" and STOP.** Do not continue. Past the trigger check a tag-triggered workflow is known to exist, so exit 3 means the gate examined nothing, not that there was nothing to gate on. Report the payload's `status`, `waitedMs` and the tag; check `gh run list --branch $VERSION` by hand before re-running this step (#2952).
**Why STOP here when other callers continue (#2952):** `/work` Step 1a and `/prepare-beta` never establish that a run must exist, so exit 3 there is an honest "nothing to wait for". `wait-for-ci.js` waits out a registration window before `no_runs` (re-polls every 15s for up to 90s), so a surviving `no_runs` is a real absence, not a race.
**Scope the wait to the TAG, not the checked-out branch (#2653).** After Step 4.4 the checked-out branch is `main`, and a tag-triggered run carries the **tag name** as its `headBranch`; filtering on the checked-out branch let the newest `main` run supply the verdict — **vacuous in exactly the projects that have tag-triggered workflows**. `$VERSION` is the tag, so the existing filter matches with no change to `selectRun()`. (The defective form is described, not quoted: a guard test rejects that literal anywhere in this step.)
**`--branch` or `--sha` is still not optional (#2464).** Accepted scopes: `--branch <name>` and `--sha <commit>`. Every `wait-for-ci.js` call here passes one. `--sha` is a deliberate scope, not a regression: the post-merge gate waits on a merge commit on `main`, which has no release branch name to filter by, and a commit filter is narrower than any branch filter — it closes the same repo-wide hole (#3255, #3312). Bare, the gate passes a null filter and `selectRun()` returns the newest run **repo-wide** — an unrelated run can supply the verdict. **`--timeout 900`** states the 15-minute budget explicitly rather than relying on adaptive extension of the 300s default (#2257) — it is `wait-for-ci.js`'s `MAX_CAP`, so the whole request is enforced; a larger one is clamped and reported (#3022).
**Why the trigger check, not a file-existence check (#2653).** Almost every project has a workflow file, so a file-existence check passed nearly always — a vacuous pass dressed as a gate. The `grep` is a deliberate heuristic that errs toward waiting: over-waiting costs a timeout that reports honestly; under-waiting is the defect.
### Step 4.8: Update Release Notes

```bash
node .claude/scripts/shared/update-release-notes.js
```

<!-- USER-EXTENSION-START: post-tag -->
### Monitor Release Workflow

```bash
node .claude/scripts/close-release/monitor-release.js
```

The script monitors the tag-triggered workflow and verifies all platform binaries are uploaded:
- darwin-amd64, darwin-arm64
- linux-amd64, linux-arm64
- windows-amd64.exe, windows-arm64.exe
- checksums.txt

**If assets are missing after timeout, report warning but continue.**

### Clean Up Old Release Assets

```bash
node .claude/scripts/shared/cleanup-release-assets.js --keep 3 --dry-run
```

Options:
- `--keep <n>` - Releases to keep assets for (default: 3)
- `--dry-run` - Preview without deleting

**Preview first with `--dry-run`.**

### Post-Release Reminder

**Releasing code does NOT close related issues.**

Issues included in this release still require explicit user approval ("Done") to close.
Do NOT auto-close issues just because they shipped.
<!-- USER-EXTENSION-END: post-tag -->

## Summary Checklist
**Core (Before tagging):**
- [ ] Commits analyzed
- [ ] Version confirmed
- [ ] CHANGELOG updated
- [ ] Branch diff review passed (or `--skip-review`)
- [ ] PR merged

<!-- USER-EXTENSION-START: checklist-before-tag -->
- [ ] Coverage gate passed (or `--skip-coverage`)
- [ ] CI passing
<!-- USER-EXTENSION-END: checklist-before-tag -->

**Core (After tagging):**
- [ ] Tag pushed
- [ ] CI workflow completed — **check this only on Step 4.7's verdict**: a passing tag-scoped `wait-for-ci.js` run, or its explicit "no tag-triggered workflows" skip. Ticking it by convention is what this wording exists to prevent
- [ ] Release notes updated
<!-- USER-EXTENSION-START: checklist-after-tag -->
- [ ] All CI jobs completed
- [ ] Release assets uploaded
- [ ] Release notes updated
<!-- USER-EXTENSION-END: checklist-after-tag -->

<!-- USER-EXTENSION-START: pre-close -->
<!-- USER-EXTENSION-END: pre-close -->

## Phase 5: Close & Cleanup
**ASK USER:** Confirm deployment verified and ready to close release. Print the deploy and CI results as a table; options *Close release*, *Stop*; question `<version> deployment verified: close the release?`; descriptions: *Close release* comments on the tracker, deletes the working branch and verifies the GitHub release; *Stop* leaves the branch and tracker as they are.

### Step 5.1: Add Deployment Comment

```bash
gh issue comment [TRACKER_NUMBER] --body "Release $VERSION deployed successfully"
```

### Step 5.2: Delete Working Branch

```bash
git push origin --delete $BRANCH
git branch -d $BRANCH
```

### Step 5.3: Verify GitHub Release
Check if the GitHub release already exists (Step 4.8 may have created it):

```bash
gh release view $VERSION
```

- **If release exists:** Report `"GitHub release $VERSION already exists (created by Step 4.8). Skipping creation."`
- **If release does not exist:** Create it:

```bash
gh release create $VERSION \
  --title "Release $VERSION" \
  --notes-file CHANGELOG.md
```

<!-- USER-EXTENSION-START: post-close -->

<!-- USER-EXTENSION-END: post-close -->

## Summary Checklist (Close)

<!-- USER-EXTENSION-START: checklist-close -->
- [ ] Tracker issue closed
- [ ] Release closed in project
- [ ] Working branch deleted
- [ ] GitHub Release created
<!-- USER-EXTENSION-END: checklist-close -->

## Completion
Release $VERSION is complete:
- Code merged to main
- Tag created and pushed
- Deployment verified
- Tracker issue closed
- Working branch deleted
- GitHub Release created
### Step 6: Closing Cleanup
The prune is **part of** this step, and this step is **numbered** — what makes the claim hold. `One task per numbered step` now covers it, so an unpruned list surfaces as an unfinished task like any other step. The same claim as prose alone was overridden by the rules beside it (#2641).
**Prune the task list** (unconditional — every path, including early-exit paths where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/prepare-release` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (user TODOs).
**End of Prepare Release**
