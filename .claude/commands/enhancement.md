---
version: "v0.133.0"
description: Create an enhancement issue from the IDPF framework's standard template.
argument-hint: "<title> [--prior-art] [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /enhancement
Create a labeled enhancement issue with standard template and add to project board.
**Extension Points:** `.claude/metadata/extension-points.json` or `/extensions --list --command enhancement`
---
## Prerequisites
- `gh pmu` extension installed
- `.gh-pmu.json` configured
---
## Arguments
| Argument | Description |
|----------|-------------|
| `<title>` | Enhancement title (e.g., `add dark mode`) |
| `--prior-art` | Run prior-art sweep before composing body. Absent = current behavior, no sweep. |
| `--assignee <value>` | GitHub login for the new issue. Omitted → `@me`. |
| `--target <owner/name>` | File the issue against a registered companion repository instead of this one. |
| `--help` | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js enhancement`, report its output, and STOP.

If not provided, prompt user.
---
## Execution
**REQUIRED before executing:**
1. Use `TaskCreate` for one task per step below. No routing → bulk create upfront (see rule `07-task-creation-timing.md`).
2. Include one task per active (non-empty) `USER-EXTENSION` block.
3. Mark tasks `in_progress` → `completed` via `TaskUpdate`.
4. **Post-Compaction:** re-read spec, call `TaskList`, resume from first incomplete task.
---
## Workflow
### Step 1: Parse Arguments
Extract `<title>`.
**Empty:** Ask user before proceeding.
**Special chars** (backticks, quotes): Escape for shell. On Windows, use temp file per shell safety.
**`--prior-art` token:** recognize anywhere in argument text, **remove it from the title**, set sweep flag. Absent → no sweep. Required for direct slash-command invocation (no hook runs there); on the trigger-word path `workflow-trigger.js` already strips flag-shaped tokens by **shape**, not allowlist membership (#2515). A `--` that is not flag-shaped (bare separator, `---` rule, `--` in prose) is preserved verbatim.
### Step 2: Gather Description
Extract `<body>` from args.
**IF insufficient detail**, THEN:
```
Describe the enhancement (what it does, why it's useful):
```
**Description provided:** use as body. **Declined/"skip":** minimal body.
### Step 2a: AC Feasibility Quick-Check (#2424)
If AC text in description mentions a verification mechanism (see `.claude/metadata/ac-feasibility-prompts.json` `verificationGate.triggerPhrases`), apply the `verificationGate` prompt. Append warning to issue body's Scope section; do **not** block. Trigger list is heuristic.
**Also apply `phaseFeasibility` (#2726)** — the question `verificationGate` does not ask: can this AC close inside the phase that owns it? A named mechanism can exist and the AC still be unsatisfiable ("user-reviewed and approved before merge" names a real review whose output does not exist when the box must be checked). Ask whether the condition is knowably true when `/work` reaches Step 5. Apply `phaseFeasibility.actionIfOutOfPhase`:
| Disposition | When | Result |
|---|---|---|
| **Drop** | Work appears in `phaseFeasibility.ownedElsewhere` — CHANGELOG, tagging, release publication belong to `/prepare-release` | Do not author the AC; tell the user which command owns it |
| **Drop** | AC restates the project's test command passing ("`npm test` passes", "the test suite passes") — `dischargedByWorkflow`; the `/work` Step 4f sweep already runs it | Do not author the AC; tell the user `/work` Step 4f owns it. **Keep it** when `keptWhen` holds (no verification set declared, so Step 4f runs nothing) |
| **Annotate** | Gate is genuinely load-bearing (required human review or sign-off) | `- [ ] {acText} → GATE: {phase}` per `annotationFormat`, and **name the event that resolves it** — a token that cannot name one is not a gate |
| **File post-release** | Check runs only on the released hub | Once the issue exists, `node .claude/scripts/shared/lib/qa-issue.js --title "QA: <criterion>" --body-file $QA_BODY_FILE` (never `--parent`); write the AC **checked** `- [x] {acText} → GATE: release → QA: #N` — never blocks; `/qa` verifies it post-release |
Prefer annotation over deletion when the requirement is real: the goal is to stop the gate deadlocking `in_review`, not to remove the requirement. **Warning-only, as `verificationGate` is** — do **not** block creation. `/bug` and `/enhancement` take free text and often carry no ACs, so blocking would stop capture over an AC nobody wrote.
**"Document updated" AC (#3646).** When the enhancement's scope changes the project's architecture, constraints, test strategy or a key decision, **ASK USER** whether to add an AC naming the living document it updates — `Project/Architecture.md`, `Project/Constraints.md`, `Project/Test-Strategy.md` or a `Construction/Design-Decisions/` entry (e.g. `- [ ] Project/Architecture.md updated to describe <the change>`). An AC may name `CHARTER.md` only when the work introduces a new kind of entity or adopts a new technology: a new Key Entities or Tech Stack row, with no count and no version. Never an AC updating a count or a version in `CHARTER.md` — counts are derived, versions live in manifests; `/review-issue` flags one (`charter-ac-stored-value`). Declined → nothing added.
### Step 2b: Prior-Art Sweep (`--prior-art` only)
**Trigger:** sweep flag from Step 1. Absent the flag, skip this step entirely.
Runs **before** the body is composed, so findings change what gets written rather than annotating a body already wrong.
**Re-read `.claude/metadata/prior-art-sweep.json` from disk at use** (rule `01-anti-hallucination.md`). Surfaces, excludes, stopwords, disposition signals and body formats live only there — not restated here.
1. **Resolve surfaces:** `node -e "console.log(JSON.stringify(require('./.claude/scripts/shared/lib/prior-art-surfaces.js').resolveSurfaces(require('./.claude/metadata/prior-art-sweep.json'), process.cwd())))"`. Missing surface → skipped, not fatal. **`partial: true` is a failed sweep** — zero surfaces resolved, or only decision-record roots did (`reason` says which). Per Error Handling, still search what `resolved` lists and issue history, then emit `PARTIAL` in place of the found or none-found line, never a clean result. A STOP disposition still stops.
2. **Derive terms** per `termDerivation`: feature nouns, **and** terms from the files this change would touch. The second axis is not optional — prior work often shares no vocabulary with the request.
3. **Search** resolved surfaces honoring `excludes`; search issue history per `searchSurfaces.issueHistory`, including closed.
4. **Apply `questions`** to what the search returned.
5. **Classify** against `dispositions`; take that disposition's `action`.

| Verdict | Action |
|---|---|
| `already-shipped` | **STOP.** Create no issue. Report conflicting issue numbers and file paths. |
| `found-but-warranted` | Continue. Record `**Prior Art:**` — what exists, how this differs. |
| `none-found` | Continue. Record `noneFoundFormat` line including terms searched. |
**Two marker forms are recognized on read (#2700).** Emission is unchanged — always the bold inline form from `prior-art-sweep.json` `bodyFormat`. Detection also accepts a markdown heading:

| Form | Example | Recognized |
|---|---|---|
| Bold inline (emitted) | `**Prior Art:** found — …` | yes |
| Markdown heading | `## Prior Art` / `### Prior Art:` — any level | yes |
| Bare, neither | `Prior Art: found — …` | **no** |

Before #2700 only the bold counted, so a researched `## Prior Art` read as one nobody wrote. Authoritative: `bodyFormat.recognizedForms`, pinned to `classifyMarker` by test.

**Emit the section on every `--prior-art` invocation, including a nil result.** Presence records the sweep ran; absence means none ran. Omitting on nil makes "nothing found" indistinguishable from "nobody looked".
Use exact `bodyFormat` strings (`heading`, `noneFoundFormat`, `foundEntryFormat`, `partialFormat`) — never paraphrase, so consumers test the marker without parsing prose. `PARTIAL` is treated as equivalent to an absent marker and triggers re-sweep.
**`reviewSweep` gates this path too, in one mode (#2564).** Four values (`framework-config.json`, absent = `recommend`): `full`, `recommend`, `flag-only`, `off`. First three honor `--prior-art`; only `off` refuses. Delegate, do not re-derive:
```bash
node -e "console.log(JSON.stringify(require('./.claude/scripts/shared/lib/prior-art-marker.js').decideFlagSweep({reviewSweep:REVIEW_SWEEP})))"
```
`REVIEW_SWEEP` ← `framework-config.json` `reviewSweep` (absent = `recommend`) → `{sweep, refused, mode, message}`. `sweep:true` → run the sweep step as written. `refused:true` → **do not sweep**; report `message` verbatim, emit **no** `**Prior Art:**` section (absence reads as "no sweep ran"), continue creating the issue. Never a silent no-op — the user typed a flag and must learn why nothing happened and what to change.
Mode `off` deliberately overrides a typed flag. Earlier revisions of this spec, its sibling, and the schema all promised `--prior-art` swept regardless; #2564 inverts that on purpose, and the refusal message is what keeps the inversion honest.

### Step 2c: Charter Scope Check (#3001)
Write title + description to `.tmp-charter-scope-{random}.txt` (suffix shelled out); run `node .claude/scripts/shared/lib/charter-scope.js --command enhancement --text-file <file>`; `rm` after. `skipped` → one line why, continue. Otherwise make the **scope call** from the returned `inputs` as `scopeCall` in `.claude/metadata/charter-enforcement.json` directs — the helper decides nothing (#3645) — and report it in its one-line format, `Charter scope: <verdict> — "<bullet quoted>" — <reason in one sentence>`, with a stated reason; `boardThemes.available: false` → say the board themes were unavailable and decide on the bullets alone. When that verdict's `alignment.<verdict>.ask` is true (under `quiet`, only for `conflicts`), offer `resolutionOptions` from `.claude/metadata/charter-enforcement.json` via `AskUserQuestion` (`expand` follows its `expansionFlow`). Relay `warnings`. Advisory: never blocks creation.

<!-- USER-EXTENSION-START: pre-create -->
<!-- USER-EXTENSION-END: pre-create -->

### Step 3: Create Issue
**Creation goes through the shared script (#3049).** `.claude/scripts/shared/file-issue.js` carries the template, label, status, assignee resolution, a unique `.tmp-` body file and `gh pmu create` — one implementation for `/bug`, `/enhancement` and `/code-review`, so they cannot drift. This step supplies only what it judges: field text, the priority, the Step 2b prior-art line, and which Step 2a gates it applied.
**Generate the entry path first — once per invocation, before the entry is composed.** A fixed path collides across sessions filing in this directory — one write lands between another's write and its filing, filing the wrong content silently; no issue number exists yet to name it after (#1034 covers editing only). Suffix from a shelled-out command, never invented — **the same scheme `/bug` uses (#2980)**, so the siblings do not diverge:
```bash
ENHANCEMENT_ENTRY_FILE=".tmp-enhancement-entry-$(node -e "console.log(require('crypto').randomBytes(4).toString('hex'))").json"
```
**Keep the `.tmp-` prefix** so the startup stale-scratch sweep collects a file an interrupted run left.
Write one entry to `$ENHANCEMENT_ENTRY_FILE`:
```json
{
  "type": "enhancement",
  "title": "{title}",
  "priority": "{priority}",
  "assignee": "{login — only when --assignee was given}",
  "gatesApplied": ["verificationGate", "phaseFeasibility"],
  "fields": {
    "description": "...", "priorArt": "...",
    "motivation": "...", "proposedSolution": "...",
    "inScope": "...", "outOfScope": "...",
    "acceptanceCriteria": ["..."]
  }
}
```
The script renders the standard enhancement template — Description, Motivation, Proposed Solution, Scope, Acceptance Criteria — filling omitted fields with "To be documented". Populate from the user's description; omit a field only without enough input.
**Sweep ran (Step 2b):** set `fields.priorArt` to the `**Prior Art:**` line built from `bodyFormat` strings; the script places it after `**Description:**`. No sweep → omit it, so absence still reads as "no sweep ran".

`{priority}` is the enhancement default: the rubric's `settings.enhancementDefault` (`.claude/metadata/priority-rubric.json`), printed as `enhancementDefault` by `node .claude/scripts/shared/lib/priority-scale.js` after checking it is on the board's priority scale. The script refuses an entry without one rather than defaulting: priority is decided by the caller, never in the script.
`gatesApplied` names the gates Step 2a applied; the script requires both `verificationGate` and `phaseFeasibility`, else it refuses the entry (`ok: false`) and files nothing. A gate that ran and changed nothing was applied. Apply an unreached gate now, then declare it — never declare one not applied. To file without, add `--gates-skipped "<reason>"` to the script command below (`--render-to` too); the result records the reason. Results also carry `gateHints`, a heuristic trigger-phrase scan of each acceptance criterion that judges nothing: re-read a criterion it names.
Create:
```bash
node .claude/scripts/shared/file-issue.js --input $ENHANCEMENT_ENTRY_FILE
rm $ENHANCEMENT_ENTRY_FILE
```
Report from `results[0]`: `number`, `url`, `priority`. `ok: false` → "Failed to create issue: {error}" → STOP. A `warning` means created but number unreadable — it **exists**; do NOT file again.
**Assignee:** the script resolves it via `gh-pmu-config.js` — the entry's `assignee` when `--assignee <login>` was given, else `@me` — and never drops the flag (an omitted `--assignee` silently creates an unassigned issue). NEVER hardcode a login. An unresolvable login makes `gh pmu` exit 1 and create nothing; the script reports it as the entry's `error`. Report it; do NOT retry without the login.
**Cross-repo filing (`--target <owner/name>`, #2665):** resolve BEFORE composing the issue — a refusal after the body is written wastes the work and tempts a retry against the wrong repo.
```javascript
const { resolveFilingTarget, resolveBoardFields, formatUnresolvedBoardFields } = require('.claude/scripts/shared/lib/companion-projects.js');
const target = resolveFilingTarget(charterContent, requestedRepo);   // charterContent = CHARTER.md
```
`ok:false` → report `reason` verbatim, **STOP**. Two refusals, never merged: not registered → register with `/charter --update --register-proj`; registered with `fileIssues:false` → marked read-only on purpose, enable with `--register-proj`. Searchable-but-not-filable is the common case — usually deliberate; one combined message sends the user to the wrong remedy.
`ok: true` → **do NOT run `file-issue.js --input`, and never `gh pmu create -R`.** Render the same template into a body file, then delegate to the companion helper:
```bash
ENHANCEMENT_BODY_FILE=".tmp-enhancement-body-$(node -e "console.log(require('crypto').randomBytes(4).toString('hex'))").md"
node .claude/scripts/shared/file-issue.js --input $ENHANCEMENT_ENTRY_FILE --render-to $ENHANCEMENT_BODY_FILE
```
```javascript
const { fileCompanionIssue } = require('.claude/scripts/shared/file-companion-issue.js');
const resolution = resolveBoardFields(target.entry);   // { resolved, fields, board, reason }
const result = fileCompanionIssue({
  repo: target.entry.repo, title, bodyFile: $ENHANCEMENT_BODY_FILE,
  labels: [LABEL], assignee, status: STATUS, priority: PRIORITY,
  board: target.entry.board || null, fields: resolution.fields,
});
```
```bash
rm $ENHANCEMENT_BODY_FILE $ENHANCEMENT_ENTRY_FILE
```
**Why not `gh pmu create -R` (#2775).** gh-pmu takes the *repository* from `-R` but the *project* from the **local** `.gh-pmu.json`, with no override — so the issue lands on **this** repo's board (px-manager#1155, 2026-09-04).
The helper uses the **bare `gh issue create`** form, then adds the issue to the *companion's* board — the one case the bare form is correct, since the **local** board must not be reached. Membership is redirected, not abandoned.
`PRIORITY` is the same enhancement default, resolved against the **companion board's own** options, not this repo's `.gh-pmu.json`: no matching option → reported under `fields.unset`, filed without a priority rather than on a guess. `assignee` from `node .claude/scripts/shared/lib/gh-pmu-config.js --assignee <login>` when given, else `node .claude/scripts/shared/lib/gh-pmu-config.js --assignee` (bare flag → `@me`); NEVER run the helper with no arguments.
**Report the envelope; re-derive none of it.** `{ok, issue:{number,url}, board:{added, owner, number, fields:{set,unset}}, errors}`.
| Envelope | Report |
|---|---|
| `ok: false` | The `errors` verbatim; nothing was created, or the failure is named |
| `board.added: true`, `fields.unset` empty | Issue number/URL, the board joined, the fields set |
| `board.added: true`, `fields.unset` non-empty | The same **plus every `errors` entry** — an unset field must never pass for a set one |
| `board.added: false` with a board registered | Issue created, board-add failed; print `errors`. The issue **exists** — do not file it again |
| No board registered | Issue created, no board touched. Print `formatUnresolvedBoardFields(repo, resolution)` unchanged |
**Never guess a field or option id** — the helper resolves them from the companion's `gh project field-list`; unresolvable → unset.
**Note:** The body always travels by file (`-F` / `--body-file`), never inline `--body`.
### Step 4: Cleanup, Report, and STOP
Three parts, in order. The prune is **part of** this step, and this step is **numbered** — `One task per numbered step` now covers it, so an unpruned list surfaces as an unfinished task like any other. The halt is part (3) and lives nowhere earlier: while it sat in this step's TITLE a reader stopped at the title and never reached the prune (#2641).
**(1) Prune the task list** (unconditional — every path, including early-exit paths where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/enhancement` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (user TODOs).
**(2) Emit the closing output:**
Report the created issue number and title, Status `Backlog`, Label `enhancement`, then the follow-on sequence: `/review-issue`, `/assign-branch`, `work` with the issue number.

<!-- USER-EXTENSION-START: post-create -->
<!-- USER-EXTENSION-END: post-create -->
**(3) STOP.** Do NOT begin work unless user says "work", "fix that", or "implement that".
---
## Error Handling
| Situation | Response |
|-----------|----------|
| No title | Prompt user |
| Empty after prompt | "An enhancement title is required." → STOP |
| `gh pmu create` fails | "Failed to create issue: {error}" → STOP |
| Special chars | Escape for shell safety |
| Sweep: issue history unavailable (`gh` error) | Warn, emit `partialFormat` naming what ran and what failed, continue. Never claim a clean sweep. |
| Sweep: **`partial: true`** — zero `searchSurfaces` resolved, or only decision-record roots | Warn, emit `partialFormat` naming `reason`, continue. A sweep that searched no code is failed, not empty — never emit `noneFoundFormat` here. |
| Sweep: `prior-art-sweep.json` missing/unreadable | Warn, skip sweep, emit no `**Prior Art:**` section. Absence correctly reads as "no sweep ran". |
---
**End of /enhancement Command**
