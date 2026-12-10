---
version: "v0.130.0"
description: Safely delete a branch after confirmation, using the IDPF framework.
argument-hint: "[branch-name] [--force] [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /destroy-branch
Safely abandon and delete a branch. Destructive — requires explicit confirmation.
**Extension Points:** `.claude/metadata/extension-points.json` or `/extensions --list --command destroy-branch`
---
## Arguments
| Argument | Description |
|----------|-------------|
| `[branch-name]` | Branch to destroy (defaults to current) |
| `--force` | Skip confirmation (dangerous) |
| `--help` | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js destroy-branch`, report its output, and STOP.

---
## Pre-Checks
### Identify Target
```bash
BRANCH=${1:-$(git branch --show-current)}
```
### Cannot Destroy Main
```bash
if [ "$BRANCH" = "main" ] || [ "$BRANCH" = "master" ]; then
  echo "ERROR: Cannot destroy main/master branch"
  exit 1
fi
```
### Check Exists
```bash
git rev-parse --verify "$BRANCH" 2>/dev/null
```
**FAIL if branch does not exist.**
### Workstream Detection (Pre-Destroy)
Before confirming, check workstream plan:
1. **Read from disk:** no `.workstreams.json` → skip (check first: the loader sets `error` for an absent file too). Else `loadWorkstreamsMetadata('.workstreams.json')`:
   - If `error` is set (unsafe branch name, unparseable file): report `error` verbatim and STOP this step — proceed to Phase 1 without workstream context.
   - If `found: false` with no `error`: skip.
2. **Check:** `preDestroyWorkstreamCheck(metadata, branchName)`. `isWorkstream: false` → skip.
3. **Show expanded confirmation:**
   - `orphanWarning`: epics losing workstream assignment
   - `assignedEpics`: list with titles
   - `activeSiblings`: other active streams
4. **Proceed to Phase 1 confirmation** — informational, non-blocking
---

<!-- USER-EXTENSION-START: pre-destroy -->
<!-- USER-EXTENSION-END: pre-destroy -->

## Phase 1: Confirmation
**⚠️ DESTRUCTIVE OPERATION**

Will permanently delete:
- Local: `$BRANCH`
- Remote: `origin/$BRANCH`
- Artifacts: `Releases/[prefix]/[identifier]/`
- Tracker issue (closed "not planned")
### Step 1.1: Show What Will Be Destroyed
```bash
git log main..$BRANCH --oneline 2>/dev/null || echo "No unmerged commits"
ls -la Releases/*/$BRANCH/ 2>/dev/null || echo "No release artifacts found"
```
### Step 1.2: Require Explicit Confirmation
**If `--force` NOT passed:**
**ASK USER:** Type the branch name to confirm. Must be exactly `$BRANCH`.
**If mismatch, ABORT.**

<!-- USER-EXTENSION-START: post-confirm -->
<!-- USER-EXTENSION-END: post-confirm -->

### Step 1.3: Announce the Destruction to Every Peer (#2960)
After confirmation (or on the `--force` path), before Phase 2 — nothing after can be undone, and a peer on `$BRANCH` must hear first:
```bash
node .claude/scripts/shared/announce.js --event branch-destroy-starting --branch "$BRANCH"
```
Append `--issue <N>` when a tracker exists. Script composes the text (never hand-compose); **forced broadcast** to every addressable peer incl. live `/overwatch`, regardless of `broadcast`, honoring only the master switch (`enabled: false`, `IDPF_X_SESSION=off`, `discovery: false`). `announcement.shouldSend` true → `SendMessage` to every `announcement.recipients` entry with `announcement.text`, then close out with the envelope's `dispatchReport` (`--dispatch-result sent|failed --ledger-id <id>`). A failed `SendMessage` is reported and recorded `failed`; destruction proceeds. `shouldSend` false → report `announcement.notice` once, continue. **Advisory, never a gate:** nothing awaits delivery, no follow-up is sent.

---
## Phase 2: Close Tracker
### Step 2.1: Find Tracker
```bash
gh pmu branch current --json tracker 2>/dev/null
```
### Step 2.1.5: Remove Active Label
If found:
```bash
node .claude/scripts/shared/lib/active-label.js remove [TRACKER_NUMBER]
```
### Step 2.2: Close as Not Planned
```bash
gh issue close [TRACKER_NUMBER] \
  --reason "not planned" \
  --comment "Branch destroyed via /destroy-branch. Work abandoned."
```
### Step 2.3: Close Branch in Project
```bash
gh pmu branch close 2>/dev/null || echo "No branch to close"
```
---
## Phase 3: Delete Artifacts
### Step 3.1: Identify Dir
- `release|patch/vX.Y.Z` → `Releases/release|patch/vX.Y.Z/`
- `feature/name` → `Releases/feature/name/` (if exists)
### Step 3.2: Delete
```bash
ARTIFACT_DIR="Releases/${BRANCH_PREFIX}/${BRANCH_ID}"
if [ -d "$ARTIFACT_DIR" ]; then
  rm -rf "$ARTIFACT_DIR"
  git add -A
  git commit -m "chore: remove artifacts for destroyed branch $BRANCH"
fi
```
---
## Phase 4: Delete Branch
### Step 4.1: Switch to Main (if on target)
```bash
if [ "$(git branch --show-current)" = "$BRANCH" ]; then
  git checkout main
  git pull origin main
fi
```
### Step 4.2: Delete Remote
```bash
git push origin --delete "$BRANCH" 2>/dev/null || echo "Remote branch not found"
```
### Step 4.3: Delete Local
```bash
git branch -D "$BRANCH"
```
`-D` (force) — user confirmed abandoning unmerged work.

<!-- USER-EXTENSION-START: post-destroy -->
<!-- USER-EXTENSION-END: post-destroy -->

### Workstream Metadata Update (Post-Destroy)
After deletion, if applicable:
1. **Read from disk:** no `.workstreams.json` → skip (check first: the loader sets `error` for an absent file too). Else `loadWorkstreamsMetadata('.workstreams.json')`:
   - If `error` is set (unsafe branch name, unparseable file): report `error` verbatim and STOP this step — no persist, commit or epic reassignment; the branch is already destroyed.
   - If `found: false` with no `error`: skip.
2. **Report data:** `postDestroyWorkstreamUpdate(metadata, branchName)` returns `orphanedEpics` and `reassignmentOptions`. It writes nothing.
3. **Persist:** call `isWorkstreamBranch(branchName, metadata)` from `.claude/scripts/shared/lib/workstream-utils.js` first. `false` → skip to step 5, persisting and committing nothing (`updateStatus()` throws `Branch "X" not found`; destroying a non-workstream branch stays a no-op). `true` → `updateStatus(branchName, 'destroyed', '.')`. Do **NOT** write `.workstreams.json` with the Write tool — `updateStatus()` writes atomically and enforces valid transitions (no reviving a destroyed stream).
4. **Commit:** only if step 3 persisted. `git add .workstreams.json && git commit -m "Update workstream metadata: $BRANCH destroyed"`
5. **Epic reassignment:** If `orphanedEpics` non-empty, present `reassignmentOptions`:
   - Each option shows a sibling branch and its epics; user selects a target or "leave unassigned"
   - Target selected: `gh pmu move [epic#] --branch [target]` per epic
6. **All destroyed:** No active streams remain → "No active workstreams remain. Consider removing `.workstreams.json`."

---
## Completion
Branch destroyed: ✅ confirmed · tracker closed (not planned) · artifacts, remote and local deleted

**Cannot be undone.** Unpushed commits are lost.
---
## Recovery
1. **Pushed:** check teammate clones
2. **Local only:** `git reflog` within ~30 days
3. **Artifacts:** backups or git history
---
**End of Destroy Branch**
