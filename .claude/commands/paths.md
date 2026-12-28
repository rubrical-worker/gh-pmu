---
version: "v0.133.0"
description: Analyze paths collaboratively for proposals and enhancements, using the IDPF framework.
argument-hint: "#issue [--quick] [--dry-run] [--auto] [--categories IDs] [--from-code [path]] [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /paths
Turn-based collaborative scenario path discovery on proposals/enhancements. AI and user work through scenario categories to identify paths early.
**Extension Points:** `.claude/metadata/extension-points.json` or `/extensions --list --command paths`
## Prerequisites
- `gh pmu` installed
- `.gh-pmu.json` in repo root
## Arguments
| Argument | Required | Description |
|----------|----------|-------------|
| `#issue` | Yes | `#N` or `N` (e.g., `#42`) |
| `--quick` | No | First 3 categories only (Nominal, Alternative, Exception) |
| `--dry-run` | No | Non-interactive summary, no prompts/file changes |
| `--auto` | No | Generate every active category's paths with no per-category prompts, score each, confirm once at Step 5. Composes with `--quick`, `--categories`, `--dry-run` |
| `--categories IDs` | No | CSV IDs for selective re-run. Valid: `nominal`, `alternative`, `exception`, `edge`, `corner`, `negative` |
| `--from-code [path]` | No | Delegate to `code-path-discovery` skill |
| `--help` | No | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js paths`, report its output, and STOP.

## Execution
**REQUIRED:** `TaskCreate` tasks from steps + one per non-empty `USER-EXTENSION` block; mark `in_progress`→`completed`; post-compaction re-read spec and call `TaskList` to resume from first incomplete task.
## Workflow

<!-- USER-EXTENSION-START: pre-paths -->
<!-- USER-EXTENSION-END: pre-paths -->

### Step 1: Setup (Preamble)
```bash
node ./.claude/scripts/shared/paths-preamble.js $ISSUE [--quick] [--dry-run] [--auto] [--categories IDs] [--from-code path]
```
Parse JSON. `ok: false` → report `errors[0].message` → **STOP**.
Extract `context`: issue, config (categories+descriptions), flags, proposalFile, partial/resumeFrom.
**`context.issue.type === 'enhancement'`:** Display `context.config.fromCodeHint`.
### Step 2: Load Content
**`--from-code`:** Validate path → Step 2b.
**Else:** Read `context.proposalFile`. Not found → fall back to issue body.
**Issue body empty:** `"Issue #$ISSUE has no content to analyze."` → **STOP**
#### Step 2a: Load Screen Specs (supplementary)
1. Check proposal/issue body for `## Screen Specs` with file refs (e.g., `Mockups/{Name}/Specs/{Screen}.md`). A spec named there is loaded even when its set is deprecated: the author chose that reference.
2. None: run `node .claude/scripts/shared/lib/mockup-set-deprecation.js list`, then scan `Specs/` of the current sets it returns (`deprecated: false`) only, for specs whose names match issue title/body terms. `ok: false` → report its `error` and continue without screen specs — never scan every folder under `Mockups/` instead.
3. **Found:** Read each, extract element data — types, validation rules (`validationMessage`, `inputRange`), `required`, `dependencies`, `conditionalRender`, `defaultValue`
4. Hold for Step 4. Element data feeds discovery:
   - **Edge:** boundary values from `inputRange`
   - **Exception:** required field violations, validation failures
   - **Corner Cases:** dependency + conditional rendering combinations
   - **Negative Tests:** invalid inputs from type/validation constraints
5. Report: `"Screen specs loaded: {N} screens, {M} elements — will inform path candidate generation."`

**None found:** Skip silently.
#### Step 2b: Code Paths (--from-code)
Validate path, scan `.ts/.tsx/.js/.jsx`, warn if >50 files. Invoke skill with `path`/`issueTitle`/`issueBody`. Zero candidates → `AskUserQuestion`: "Yes, manual discovery" / "No, stop".
### Step 3: Check Existing / Partial
Search `## Path Analysis`. Use `context.partial`.
**Partial marker:** Load completed categories, resume at `context.resumeFrom`.
**Full found:** Load as starting point for re-run.
An italic description line under a `###` heading (`--auto`, Step 6) is not a path: load only numbered items.
**Not found:** Empty path sets.
### Step 4: Turn-Based Discovery (or Dry-Run, or Automatic)
**`--auto`:** Generate candidates for every category in `context.config.categories` (preamble already applied `--quick`/`--categories`) in one pass — no per-category `AskUserQuestion`, no 4c/4d prompt, no breadcrumbs. Generate every path the content supports, not a 2–3 slate; score each (4f); then Step 5 confirms the whole list once.
**`--auto` + `--dry-run`:** Generate and score as `--auto`, print the scored list grouped by category; write nothing (no Path Analysis, ACs or marker) → skip to Step 7. **STOP.**
**`--dry-run`:** Generate candidates for all active categories, display single grouped summary (show existing alongside new). No prompts/changes → skip to Step 7. **STOP.**

**For each category in `context.config.categories`:**

**4a: Breadcrumb** (N = 1-based, clamped 1..total)
```
[N/{total}] {category.name} — {X} paths confirmed so far
            {category.description}
            Remaining: {remaining category names}
```
**4b:** AI generates 2–3 candidates specific to proposal. With screen spec data (Step 2a), use element details for precision — boundary values from `inputRange`, required field violations, dependency chains, conditional rendering edge cases.
**4c: User validates via AskUserQuestion**
```javascript
AskUserQuestion({
  questions: [{
    question: `${category.name}: Select the paths that apply:`,
    header: category.shortName,
    options: [...candidates, { label: "Skip this category", description: "Move on without confirming paths" }],
    multiSelect: true
  }]
});
```
"Skip this category" → record 0, proceed.
Re-run: existing paths count toward the 3 candidate slots — ≤3 options + "Skip this category" per prompt, further rounds of 3 when more remain.
**Why:** `AskUserQuestion` rejects >4 options or a `header` >12 chars ("Invalid tool parameters") — so 3 candidates + skip is the ceiling and `header` is config `shortName` (≤12, schema-enforced), never `name`. Other prompts (2b, 4d, 5) have 2–3 options; "Generate more" yields 2–3, presented the same way.
**4d: User contributes / generates more.** `AskUserQuestion`: "No, continue" / "Yes, add paths" / "Generate more candidates". "Generate more": AI produces 2-3 additional avoiding duplicates. All duplicates → "No new unique candidates."
**4e: Buffer confirmed** for incremental save.
**4f: Score each path** (`--auto` only). Re-read `.claude/metadata/paths-config.json` `scoring` from disk — it defines the scale and each dimension (`feasibility`, `complexity`, `value`); not restated here. One score per dimension per path, each justified by issue content or screen spec data. Unsupported → the config's `unscored` literal. Never guess a number to fill the slot.

<!-- USER-EXTENSION-START: post-category -->
<!-- USER-EXTENSION-END: post-category -->

**On interruption:** Write partial with `(Partial — N/{total} categories)` marker.
### Step 5: Consolidate and Confirm
Display full list grouped:
```
Path Analysis Summary ({total} paths):
  {category.name} ({count}):
    1. {scenario description}
    2. {scenario description}
  ...
```
`AskUserQuestion`: "Write to document" / "Review again" / "Discard".
**`--auto`:** the run's only prompt — one `AskUserQuestion` before Step 6 writes anything. Show the scored list numbered; offer "Write all to document" / "Drop paths" / "Discard". "Drop paths" asks in conversation which numbers to drop, removes them, re-shows the list and asks once more. A path is never dropped without the user naming it.
**Discard:** `"Path Analysis not written."` → **STOP**
**No paths confirmed:** `"No paths confirmed. Path Analysis not created."` → **STOP**
### Step 6: Write Path Analysis
**Proposal file exists:** Append/update `## Path Analysis` (replace if exists, append before `## Review Log` if new).
**No proposal file:** `gh issue comment`.
**Format:** `## Path Analysis` with `###` per category, numbered items, dated footer.
**`--auto`:** each item ends with its scores in the shape `.claude/metadata/paths-config.json` `scoring` `format` documents, one slot per dimension, e.g. `1. <path> — F:4 C:2 V:5` (or `F:unscored` where 4f could not justify one). Footer adds `(Automatic pass)`.
**`--auto` descriptions:** beneath each `###` category heading, before its numbered paths, write that category's `description` from `context.config.categories` as one italic line `*{category.description}*` (the Step 4a breadcrumb text; never restated here) — both destinations. A re-run replaces the whole section, so each description is written once, never a second line under a heading that has one.
**`--quick`:** Footer note `(Quick pass — 3/{total} categories)`.
**File write fails:** `"Failed to update proposal file: {error}"` → **STOP**
**After a successful write:** Step 6b records application on the issue — the proposal file is not the only record.
### Step 6a: Generate ACs (Enhancement Only)
**Trigger:** `context.issue.type === 'enhancement'` AND paths written in Step 6.
```javascript
const { generateACsFromPaths } = require('.claude/scripts/shared/lib/paths-ac-generator.js');
const result = generateACsFromPaths(pathsByCategory, issueType, existingACs);
```
`pathsByCategory` from Step 5; `issueType` from preamble; `existingACs` are current `- [ ]` lines from issue body.
**`--auto`:** strip each path's score suffix with the `.claude/metadata/paths-config.json` `scoring` `pattern` before passing paths to `generateACsFromPaths` — scores rank paths for the reviewer, are not AC text, and would skew the duplicate match. The description line is not a path: build `pathsByCategory` from numbered paths only.

**`result.skipped`:** Continue silently (non-enhancement).

**ACs generated:**
1. Read body: `gh pmu view $ISSUE --body-stdout > .tmp-$ISSUE.md`
2. Append generated ACs after existing Acceptance Criteria section (use `result.markdown`)
3. Update: `gh pmu edit $ISSUE -F .tmp-$ISSUE.md && rm .tmp-$ISSUE.md`
4. Report `result.report` **in full** — even when every path was a duplicate and no AC was generated.

**Skipped paths are listed, never only counted (#3539).** A path is a duplicate when most of its significant words appear in one existing AC; `result.duplicates` holds each skipped path, its number and the matched AC, and `result.report` prints one `Path N "<path>" matches: <existing AC>` line per entry under the count. Print every line — a match can be contested only when named.

**Categorical grouping:** When 6+ paths confirmed, ACs grouped under italic category headings (e.g., *Nominal Flow*, *Error Handling*) per px-manager#782 pattern.
**Deduplication:** Paths fuzzy-matching existing ACs are skipped. Report includes duplicate count.

### Step 6b: Record Application on the Issue
**Trigger:** paths written in Step 6 — **either destination**. Proposals and enhancements alike.
Step 6 writes to the proposal file, leaving the issue with no trace `/paths` ran. This adds one, following the `**Reviews:** N` precedent rather than a second state store.
```javascript
const { composePathMarker, applyPathMarker } = require('.claude/scripts/shared/lib/paths-marker.js');
const marker = composePathMarker({ pathCount, destination, run, automatic });
const updated = applyPathMarker(body, marker);
```
`pathCount` counts numbered paths only, never the `--auto` description line.
**Marker format** (composed by `composePathMarker`):
```
**Path Analysis:** {N} paths — {destination} ({YYYY-MM-DD})
**Path Analysis:** {N} paths — {destination} — Quick pass, {done}/{total} categories ({YYYY-MM-DD})
**Path Analysis:** {N} paths — {destination} — Partial, {done}/{total} categories ({YYYY-MM-DD})
**Path Analysis:** {N} paths — {destination} — Automatic pass ({YYYY-MM-DD})
```
**`--auto` run → automatic pass.** Pass `automatic: true` (from `context.flags.auto`); the helper places `Automatic pass` before any quick/partial qualifier, so an automatic quick pass reads `— Automatic pass — Quick pass, {done}/{total} categories`.
**Both destinations are recorded, and the destination is part of the marker.** `destination` = proposal file path, or literal `issue comment` for the Step 6 fallback. The marker records that `/paths` was applied and names where output went **as data** — the comment fallback is not a second format to recognize.
**Qualifier matches the file footer.** `--quick` and interrupted runs annotate the footer `(Quick pass — 3/{total} categories)` / `(Partial — N/{total} categories)`; the marker carries the same qualifier in the same words, so **a partial or quick pass is never readable as a complete one**. Pass `run: { kind: 'quick' | 'partial', categoriesDone, categoriesTotal }`; omit `run` for a full pass. Helper refuses a qualifier without its counts.
**Update flow** — standard body edit, never inline `--body`:
```bash
gh pmu view $ISSUE --body-stdout > .tmp-paths-marker-$ISSUE.md
# apply applyPathMarker(<file contents>, marker), write the result back to the file
gh pmu edit $ISSUE -F .tmp-paths-marker-$ISSUE.md
rm .tmp-paths-marker-$ISSUE.md
```
**Idempotent re-run.** `applyPathMarker` **replaces** an existing marker line in place rather than appending a second — at most one marker per body however many times `/paths` runs. A resumed run replaces its own superseded `Partial` marker.
**Nothing written when nothing was confirmed.** Step 5 "Discard" and "no paths confirmed" **STOP** before Step 6 and never reach here — **no marker is written** on either outcome. Absence must keep meaning "no analysis was applied", so `composePathMarker` throws on a zero-path run.
**Runs after Step 6a, not beside it.** Both are read-modify-write against the same body; the later write wins. Reversing the order discards the ACs Step 6a just generated.
**Body update fails:** report `"Path Analysis written; issue marker not written: {error}"` and continue to Step 7 — the analysis is saved, and Step 7 reports the marker as not written.

<!-- USER-EXTENSION-START: post-paths -->
<!-- USER-EXTENSION-END: post-paths -->

### Step 7: Report
```
Path Analysis complete for Issue #$ISSUE: $TITLE
  {category.name}: N paths (per active category)
  Total: N paths
  Written to: [file path or "issue comment"]
  Issue marker: [written | not written — {reason}]
```
**The issue marker line is unconditional** — `written` or `not written` with the reason. Omitting it on failure makes a failed write indistinguishable from a step that never ran.
### Step 8: Closing Cleanup
The prune is **part of** this step, and this step is **numbered** — what makes the claim hold. `One task per numbered step` now covers it, so an unpruned list surfaces as an unfinished task like any other step. The same claim as prose alone was overridden by the rules beside it (#2641).
**Prune the task list** (unconditional — every path, including early-exit paths where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/paths` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (user TODOs).
**STOP.** Do not proceed without user instruction.
## Error Handling
| Situation | Response |
|-----------|----------|
| Issue not found | Preamble error → STOP |
| Issue not proposal/enhancement | Preamble error → STOP |
| Issue closed | Preamble warns, ask to confirm |
| Proposal file not found | Fall back to issue body with warning |
| Issue body empty | "No content to analyze." → STOP |
| No paths confirmed | "No paths confirmed." → STOP |
| File write fails | Report error → STOP |
| Issue marker update fails | Report, continue → Step 7 reports `not written` |
| `--from-code` path not found | "Path not found." → STOP |
| `--from-code` no source files | "No source files found." → STOP |
| `--from-code` zero candidates | AskUserQuestion: manual discovery or stop |
| `--from-code` broad scope | Warn, proceed |
| Flag conflict | Preamble error → STOP |
| Invalid `--categories` | Preamble error with valid list → STOP |
**End of /paths Command**
