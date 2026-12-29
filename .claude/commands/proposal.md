---
version: "v0.133.0"
description: Create a proposal document and tracking issue, using the IDPF framework.
argument-hint: "<title> [--prior-art] [--update [changes]] [--help]"
copyright: "Rubrical Works (c) 2026"
---

<!-- EXTENSIBLE -->
# /proposal
Creates `Proposal/[Name].md` and a tracking issue labeled `proposal`. Also triggered by the `idea:` alias.
**Extension Points:** See `.claude/metadata/extension-points.json` or run `/extensions --list --command proposal`
**Prerequisites:** `gh pmu` extension installed; `.gh-pmu.json` in repository root
## Arguments
| Argument | Required | Description |
|----------|----------|-------------|
| `<title>` | No | Proposal title (e.g., `Dark Mode Support`) |
| `--prior-art` | No | Run a prior-art sweep before composing. Absent → no sweep. |
| `--assignee <value>` | No | GitHub login to assign. Omitted → `@me`. |
| `--target <owner/name>` | No | File against a registered companion repository; the document belongs to the companion too (Step 4). |
| `--target-path <dir>` | No | With `--target`: local checkout of the companion; document written to `<target-path>/Proposal/[Name].md` for you to commit there. Omitted → document printed. |
| `--update [changes]` | No | Revise an existing `Proposal/[Name].md`. Following text is applied directly; a bare flag starts an interactive `AskUserQuestion` workflow. Document must exist. |
| `--help` | No | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js proposal`, report its output, and STOP.
No title → prompt for one. **Alias:** `idea:` = `proposal:` — same workflow, same output.
## Execution Instructions
**REQUIRED:** Before executing:
1. **Create Tasks:** `TaskCreate` one task per step below. No routing decisions, so create all upfront in one bulk pass (no two-phase pattern — rule `07-task-creation-timing.md`).
2. **Include Extensions:** Add a task per non-empty `USER-EXTENSION` block.
3. **Track Progress:** Mark tasks `in_progress` → `completed` via `TaskUpdate`.
4. **Post-Compaction:** Re-read this spec, call `TaskList`, resume from the first incomplete task.
## Workflow
### Step 1: Parse Arguments
Extract `<title>`. **Empty:** ask for a title before proceeding. **Special characters** (backticks, quotes): escape for the shell; on Windows use the temp file approach per shell safety rules.
**`--prior-art` token:** recognize it anywhere, **remove it from the title**, set the sweep flag; absent → no sweep. Strip before name conversion or it enters the file name (`Dark-Mode-Support---Prior-Art.md`). `.claude/hooks/workflow-trigger.js` strips flag-shaped tokens by **shape** on the trigger-word path (#2515); this rule still governs direct slash invocation, where no hook runs. A literal `--` that is not flag-shaped (bare `--`, a `---` rule, `--` in prose) is preserved verbatim.
**`--update` token:** recognize it anywhere, **remove it from the title**, set update mode; strip before name conversion for the same reason (`Dark-Mode-Support---Update.md`). Following text is the **change instruction**; empty remainder → interactive form (Step 3b).
**Text form works on both paths (#2770):** `.claude/metadata/trigger-flag-allowlist.json` declares `{"flag": "--update", "attach": "rest-of-line"}` (per flag; others keep one-token). The value **stops at the next flag-shaped token** (`--update rewrite the intro --assignee octocat` binds `rewrite the intro`), so no flag-shaped token is silently discarded (`02-github-workflow.md`). Bare interactive form unchanged.
**Name conversion:** spaces → hyphens, Title-Case each word (`dark mode support` → `Dark-Mode-Support`).
### Step 2: Check for Existing Proposal
**Under `--update`, an existing document is the precondition — do NOT raise the overwrite prompt (#2767).** Overwrite discards `**Tracking Issue:**`, `**Diagrams:**` and any `**Prior Art:**`, and its only alternative is STOP.
**`--update` with no `Proposal/[Name].md` is an error:** report `Proposal/[Name].md does not exist — nothing to update.` and **STOP**. Never fall through to create — a mistyped title would silently create a second proposal while the user believes they edited the first.
Otherwise, if `Proposal/[Name].md` exists, ask `Proposal/[Name].md already exists. Overwrite? (yes/no)` — yes: continue (overwrite); no: STOP.
### Step 3: Gather Description (Mode Selection)
| Input | Title | Mode |
|-------|-------|------|
| Bare `/proposal` (no title, no description) | Ask in Step 1 | **Default to Guided** (no mode prompt) |
| Title only `/proposal Dark Mode` | Provided | **Ask Quick/Guided** via `AskUserQuestion` |
| Title + description `/proposal Dark Mode - adds theme switching` | Provided | **Auto-select Quick** (no mode prompt) |

**Detection:** a descriptive phrase beyond the title (dash-separated explanation, sentence, multi-word detail) → title + description; a short phrase (1-4 words, no separator) → title only.
#### Quick Mode
Single prompt: `Briefly describe the proposal (problem and proposed solution):` — a description populates the template; decline/"skip" → placeholder sections. Asks no question for `## Actors and Goals`: write the section with its "To be documented" placeholder.
#### Guided Mode
Prompt per section:
1. **Problem Statement:** "What problem does this solve?"
2. **Proposed Solution:** "How would you solve it?" (follow-up: "Any specific files/components affected?")
3. **Implementation Criteria:** "What defines 'done'? List the acceptance criteria."
4. **Alternatives Considered:** "What alternatives did you consider and why reject them?" (skippable)
5. **Impact Assessment:** "Scope, risk level (low/med/high), effort estimate?" (skippable)
6. **Actors and Goals:** "Who are the actors? For each, give the goal, the trigger, the preconditions and the success outcome." (skippable)
7. **Screen Discovery:** "Any screens affected?" (skippable — "skip" or "no")
   - **Yes:** offer `/catalog-screens` for the affected screens, or link existing `Screen-Specs/` files
   - **Existing specs found:** list them, ask which to reference
   - **None/skipped:** continue without screen references
**For each prompt:** capture answer, or on "skip" leave "To be documented" placeholder. Populated sections replace placeholders.
#### Title-Only Mode Prompt
When only a title is provided, use `AskUserQuestion`:
```javascript
AskUserQuestion({
  questions: [{
    question: "How would you like to create this proposal?",
    header: "Mode",
    options: [
      { label: "Quick", description: "Single prompt — describe the proposal in one go" },
      { label: "Guided", description: "Step-by-step — prompted for each section individually" }
    ],
    multiSelect: false
  }]
});
```
### Step 3b: Apply the Update (`--update` only)
**Trigger:** update mode from Step 1. **Replaces** Step 3's mode selection entirely — Quick/Guided author *new* proposals.
**Text form (`--update <changes>`):** apply the changes to the existing document. **Preserve `**Tracking Issue:**`, `**Diagrams:**` and any `**Prior Art:**` section verbatim** unless the instruction names them — they record history, not content. **Leave `## Actors and Goals` unchanged unless the instruction names it**, even when it rewrites the Problem Statement or Proposed Solution.
**Interactive form (bare `--update`):** offer the editable sections via `AskUserQuestion`, then prompt for each selected section's revision:
```javascript
AskUserQuestion({
  questions: [{
    question: "Which sections of this proposal do you want to revise?",
    header: "Sections",
    options: [
      { label: "Problem Statement", description: "What problem this solves" },
      { label: "Proposed Solution", description: "How it would be solved" },
      { label: "Implementation Criteria", description: "What defines done" },
      { label: "Alternatives Considered", description: "Options weighed and rejected" }
    ],
    multiSelect: true
  }]
});
```
**Actors and Goals** and **Impact Assessment** are each offered the same way when present, in a second `multiSelect` question of the same call (the first already holds the four options `AskUserQuestion` accepts): one option per section present plus `None of these`, so it always has at least two. Neither present → ask the first question alone. A skipped section is left exactly as it was, never reset to a placeholder.
#### Tracking-issue propagation
**The update reaches the tracking issue's `### Summary`, and nothing else.** Resolve the number from `**Tracking Issue:**`, rewrite `### Summary` to match the revised Problem Statement and Proposed Solution via `gh pmu view $N --body-stdout` → edit → `gh pmu edit $N -F` → `rm`.
**Preserve `**File:** Proposal/[Name].md` and the `### Lifecycle` checklist verbatim** — `/create-prd` reads `**File:**` to find the document. Leaving the issue stale reintroduces the divergence this mode exists to close.
**No resolvable tracking issue** (missing/unparseable field, or closed issue) → report `Document updated; tracking issue not updated — <reason>.` and continue; never blocks the document update.
### Step 3a: Prior-Art Sweep (`--prior-art` only)
**Trigger:** sweep flag from Step 1; absent → skip entirely. Runs **before** composing, so findings change what gets written.
**Additional to Step 2** (a filename check only).
**Re-read `.claude/metadata/prior-art-sweep.json` from disk at use** (rule `01-anti-hallucination.md`, Externalized File References). Surfaces, excludes, stopwords, disposition signals and body formats live only there.
1. **Resolve surfaces:** `node -e "console.log(JSON.stringify(require('./.claude/scripts/shared/lib/prior-art-surfaces.js').resolveSurfaces(require('./.claude/metadata/prior-art-sweep.json'), process.cwd())))"`. A configured surface absent from disk is skipped, not fatal. **`partial: true` is a failed sweep** — zero surfaces resolved, or only decision-record roots did (`reason` says which). Per Error Handling, still search what `resolved` lists and issue history, then emit `PARTIAL` in place of the found or none-found line, never a clean result. A STOP disposition still stops.
2. **Derive terms** per `termDerivation` — feature nouns from title and description, **and** terms from the files a change of this shape would touch (not optional: prior work often shares no vocabulary with the request).
3. **Search** resolved surfaces honoring `excludes`, plus issue history per `searchSurfaces.issueHistory` including closed issues.
4. **Apply the `questions` block** to the results.
5. **Classify** against `dispositions` and take that disposition's `action`.
| Verdict | Action |
|---|---|
| `already-shipped` | **STOP.** Create neither the proposal document nor the tracking issue. Report the conflicting issue numbers and file paths. |
| `found-but-warranted` | Continue. Record a `**Prior Art:**` section listing what exists and how this work differs. |
| `none-found` | Continue. Record the `noneFoundFormat` line, including the terms searched. |

**Two marker forms recognized on read (#2700).** Emission always uses bold inline `**Prior Art:**` from `bodyFormat`; detection also accepts a heading:
| Form | Example | Recognized |
|---|---|---|
| Bold inline (emitted) | `**Prior Art:** found — … (searched: …)` | yes |
| Markdown heading | `## Prior Art` / `### Prior Art:` — any level | yes |
| Bare, neither | `Prior Art: found — …` | **no** |

Authoritative list: `bodyFormat.recognizedForms`, pinned to `classifyMarker` by test.
**Both artifacts carry the section** — `Proposal/[Name].md` (Step 4) **and** the tracking issue body (Step 5). **Emitted on every `--prior-art` invocation, including a nil result** — presence records that the sweep ran; absence means none was performed. Use the exact `bodyFormat` strings (`heading`, `noneFoundFormat`, `foundEntryFormat`, `partialFormat`), never paraphrase. Consumers treat `PARTIAL` as an absent marker and re-sweep.
**`reviewSweep` gates this path in exactly one mode (#2564).** `framework-config.json` `reviewSweep` (absent = `recommend`): `full`, `recommend`, `flag-only` honor an explicit `--prior-art`; only `off` refuses it. Delegate, do not re-derive:
```bash
node -e "console.log(JSON.stringify(require('./.claude/scripts/shared/lib/prior-art-marker.js').decideFlagSweep({reviewSweep:REVIEW_SWEEP})))"
```
`REVIEW_SWEEP` ← `framework-config.json` `reviewSweep` (absent = `recommend`). Returns `{sweep, refused, mode, message}`.
- `sweep: true` → run the sweep as written.
- `refused: true` → **do not sweep.** Report `message` verbatim, emit **no** `**Prior Art:**` section, continue creating the proposal. Never a silent no-op — the user must learn why and what to change.
Mode `off` deliberately overrides an explicitly typed flag (#2564 inverted earlier promises; the refusal message keeps it honest).
### Step 3c: Charter Scope Check (#3001)
Create and `--update`. Write title and problem statement to `.tmp-charter-scope-{random}.txt` (suffix shelled out), run `node .claude/scripts/shared/lib/charter-scope.js --command proposal --text-file <file>`, `rm` it. `skipped` → one-line reason, continue. Else make the **scope call** from returned `inputs` per `scopeCall` in `.claude/metadata/charter-enforcement.json` — the helper decides nothing (#3645) — reported as `Charter scope: <verdict> — "<bullet quoted>" — <reason in one sentence>`; `boardThemes.available: false` → say so, decide on bullets alone. When `alignment.<verdict>.ask` is true (under `quiet`, only `conflicts`), offer `resolutionOptions` from that file via `AskUserQuestion` (`expand` follows `expansionFlow`). Relay `warnings`. Advisory: never blocks creation.

<!-- USER-EXTENSION-START: pre-create -->
<!-- USER-EXTENSION-END: pre-create -->

### Step 4: Create Proposal Document
Create `Proposal/` if missing.
**With `--target` the document belongs to the companion (#3067)** — its issue's `**File:** Proposal/[Name].md` is read by `/create-prd` *there*. No `Proposal/[Name].md` is written in this repo:
| Given | Action |
|---|---|
| `--target-path <dir>` | Confirm `<dir>` is a checkout of the target: `git -C <dir> remote get-url origin` must name `<owner/name>` (HTTPS or SSH form). Mismatch or not a git repo → report it and **STOP** before writing anything. Match → write `<target-path>/Proposal/[Name].md` (create `Proposal/` there if missing; Step 2's overwrite check applies to that path). Commit nothing — tell the user to commit it in the companion. |
| No `--target-path` | Write nothing. After Step 5, **print the document** in full, with the instruction to add it to the companion as `Proposal/[Name].md` and commit it there. |

Either way `**File:**` stays `Proposal/[Name].md`, relative to the companion root (a URL into this repo is unreadable by the companion's `/create-prd`). `--target-path` without `--target` → report that it requires `--target`, **STOP**.
Template:
```markdown
# Proposal: [Title]

**Status:** Draft
**Created:** [YYYY-MM-DD]
**Author:** AI Assistant
**Tracking Issue:** (will be updated after issue creation)
**Diagrams:** None

---

## Problem Statement

[Problem description or "To be documented"]

[When the sweep ran (Step 3a): a **Prior Art:** section here, using the bodyFormat strings from prior-art-sweep.json]

## Proposed Solution

[Solution description or "To be documented"]

## Actors and Goals

[One entry per actor: Actor, Goal, Trigger, Preconditions, Success outcome — or "To be documented"]

## Implementation Criteria

- [ ] [Criterion 1]
- [ ] [Criterion 2]

## Alternatives Considered

- [Alternative 1]: [Why not chosen]

## Impact Assessment

- **Scope:** [Files/components affected]
- **Risk:** [Low/Medium/High]
- **Effort:** [Estimate]
```
**Actors and Goals:** who wants what and when, one entry per actor. Step-by-step flows are not written in `## Actors and Goals`; `/paths` owns them.
**Diagrams:** when a diagram path is specified (Guided mode or manually), change `**Diagrams:**` from "None" to the path(s). Create `Proposal/Diagrams/` lazily — only then. Naming: `Proposal/Diagrams/[Name]-*.md`, a `.md` holding a ```mermaid block, which renders on GitHub (e.g., `Proposal/Diagrams/Dark-Mode-Support-architecture.md`). The `mermaid-uml` skill, when installed, also writes an `.html` viewer beside it; `**Diagrams:**` names the `.md`.
**"Document updated" AC (#3646).** When scope changes the project's architecture, constraints, test strategy or a key decision, **ASK USER** whether to add an AC naming the living document it updates — `Project/Architecture.md`, `Project/Constraints.md`, `Project/Test-Strategy.md`, or a `Construction/Design-Decisions/` entry — e.g. `- [ ] Project/Architecture.md updated to describe <the change>`. An AC may name `CHARTER.md` only when the work introduces a new kind of entity or adopts a new technology: a new Key Entities or Tech Stack row, with no count and no version. Never author an AC updating a count or version in `CHARTER.md` — counts are derived, versions live in the manifests; `/review-issue` flags one (`charter-ac-stored-value`). A declined prompt adds nothing.
### Step 5: Create Tracking Issue
Issue body:
```markdown
## Proposal: [Title]

**File:** Proposal/[Name].md

### Summary

[Brief description from Step 3]

### Lifecycle

- [ ] Proposal reviewed
- [ ] Ready for PRD conversion
```
**Critical:** the body MUST include `**File:** Proposal/[Name].md` — required for `/create-prd` integration.
**When the sweep ran (Step 3a):** include the `**Prior Art:**` section here too, after `### Summary`.
**Generate the body path first — once per invocation, before composing the body.** A fixed path collides across sessions in one working directory and silently files the wrong body; no issue number exists yet. Shell out for the suffix — **the same scheme `/bug` uses (#2980)**:
```bash
PROPOSAL_BODY_FILE=".tmp-proposal-body-$(node -e "console.log(require('crypto').randomBytes(4).toString('hex'))").md"
```
Write the body to `$PROPOSAL_BODY_FILE` and use that path at every site below (`gh pmu create -F`, `rm`). **Keep the `.tmp-` prefix** so the startup stale-scratch sweep collects it after an interrupted run.
Create the issue:
```bash
gh pmu create --title "Proposal: {title}" --label proposal --status backlog --priority p2 --assignee {assignee} -F $PROPOSAL_BODY_FILE
```
**Cross-repo filing (`--target <owner/name>`, #2665):** resolve the target BEFORE composing the issue — a refusal after the body is written wastes work and tempts a wrong-repo retry.
```javascript
const { resolveFilingTarget, resolveBoardFields, formatUnresolvedBoardFields } = require('.claude/scripts/shared/lib/companion-projects.js');
const target = resolveFilingTarget(charterContent, requestedRepo);   // charterContent = CHARTER.md
```
`ok: false` → report `reason` verbatim and **STOP**. The two refusals are distinct; never merge them when reporting:
| Condition | Remedy the message names |
|---|---|
| Not a registered companion | Register it: `/charter --update --register-proj` |
| Registered, `fileIssues: false` | It was marked read-only on purpose; enable filing with `--register-proj` |

`ok: true` → **do not run the `gh pmu create` above, with or without `-R`** (#3067): gh-pmu takes the repository from `-R` but the project from the **local** `.gh-pmu.json`, so the issue would land on **this** repo's board (px-manager#1155; #2775 fixed `/bug` and `/enhancement`). Delegate to the companion helper:
```javascript
const { fileCompanionIssue } = require('.claude/scripts/shared/file-companion-issue.js');
const resolution = resolveBoardFields(target.entry);   // { resolved, fields, board, reason }
const result = fileCompanionIssue({
  repo: target.entry.repo, title: `Proposal: ${title}`, bodyFile: $PROPOSAL_BODY_FILE,
  labels: ['proposal'], assignee, status: 'backlog', priority: 'p2',
  board: target.entry.board || null, fields: resolution.fields,
});
```
The helper uses the bare `gh issue create` form, then adds the issue to the *companion's* board — the one case the bare form is correct. `priority` resolves against the companion board's options; no match → `fields.unset`, never guessed. `assignee` is the `{assignee}` value below.
**Report the envelope; re-derive none of it.** `{ok, issue:{number,url}, board:{added, owner, number, fields:{set,unset}}, errors}`.
| Envelope | Report |
|---|---|
| `ok: false` | The `errors` verbatim; nothing was created, or the failure is named |
| `board.added: true`, `fields.unset` empty | Issue number/URL, the board joined, the fields set |
| `board.added: true`, `fields.unset` non-empty | The same **plus every `errors` entry** — an unset field must never pass for a set one |
| `board.added: false` with a board registered | Issue created, board-add failed; print `errors`. The issue **exists** — do not file it again |
| No board registered | Issue created, no board touched. Print `formatUnresolvedBoardFields(repo, resolution)` unchanged |

**Never guess a field or option id** — the helper resolves them from the companion's `gh project field-list`; unresolvable → unset.
```bash
rm $PROPOSAL_BODY_FILE
```
**Note:** Always `-F $PROPOSAL_BODY_FILE` for the body (never inline `--body`).
**Assignee:** `{assignee}` = output of `node .claude/scripts/shared/lib/gh-pmu-config.js --assignee <login>` when `--assignee <login>` was supplied, else `node .claude/scripts/shared/lib/gh-pmu-config.js --assignee` (flag, no value → `@me`). Never run it with no arguments (exits 1). Never hardcode a login or drop the flag on `gh pmu create` — omitted `--assignee` silently creates an unassigned issue. Unresolvable login → `gh pmu` exits 1, creates nothing; report it, never retry without the flag.
### Step 6: Update Proposal with Issue Reference
Set the document's field to `**Tracking Issue:** #[issue-number]`. With `--target` the number is the companion's: write it into `<target-path>/Proposal/[Name].md`, or into the printed document when no `--target-path`.
### Step 6a: Commit Proposal
**Skipped with `--target`** — nothing was written here; the user commits the companion's copy (Step 4).
Commit the created/updated document through the shared helper (#4311) so proposals are version-controlled immediately. New proposal:
```bash
node .claude/scripts/shared/commit-artifacts.js --issue $ISSUE_NUM --paths "Proposal/[Name].md" --message "docs: add proposal — [Title]"
```
Modification of an existing proposal:
```bash
node .claude/scripts/shared/commit-artifacts.js --issue $ISSUE_NUM --paths "Proposal/[Name].md" --message "docs: update proposal — [Title]"
```
The helper stages the named path only and commits as `Refs #$ISSUE_NUM — …`; it refuses `Fixes`/`Closes`/`Resolves` — the proposal issue stays open. JSON `status`: `committed` → continue; `noop` → no changes to the proposal file, skip silently; `failed` or `refused` → report its `error` and continue — never roll back the document write, the proposal stays on disk uncommitted.
### Step 7: Cleanup, Report, and STOP
Three parts, in order. The prune is **part of** this step, and this step is **numbered** — `One task per numbered step` covers it, so an unpruned list surfaces as an unfinished task. The halt is part (3) and nowhere earlier: in the title it stopped readers before the prune (#2641).
**(1) Prune the task list** (unconditional — every path, including early exits where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/proposal` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (e.g., TODOs the user added by hand).
**(2) Emit the closing output:**
```
Created:
  Document: Proposal/[Name].md
  Issue: #$ISSUE_NUM — Proposal: {title}
  Status: Backlog
  Label: proposal

Say "/review-proposal #$ISSUE_NUM" or "/create-prd #$ISSUE_NUM", if ready
```

<!-- USER-EXTENSION-START: post-create -->
<!-- USER-EXTENSION-END: post-create -->

**(3) STOP.** Do not begin work unless the user explicitly says "work", "implement the proposal", or "work issue".
## Error Handling
| Situation | Response |
|-----------|----------|
| No title provided | Prompt user for title |
| Empty title after prompt | "A proposal title is required." → STOP |
| Existing file, user declines overwrite | STOP without creating anything |
| `Proposal/` directory missing | Create it silently |
| `gh pmu create` fails | "Failed to create issue: {error}" → STOP |
| Special characters in title | Escape for shell safety |
| Sweep: issue history unavailable (e.g. `gh` error) | Warn, emit `partialFormat` naming what ran and what failed, continue. Never claim a clean sweep. |
| Sweep: **`partial: true`** — zero `searchSurfaces` resolved, or only decision-record roots | Warn, emit `partialFormat` naming `reason`, continue. A sweep that searched no code is a failed sweep, not an empty one — never emit `noneFoundFormat` here. |
| Sweep: `prior-art-sweep.json` missing or unreadable | Warn, skip the sweep, emit no `**Prior Art:**` section. Absence correctly reads as "no sweep ran". |

**End of /proposal Command**
