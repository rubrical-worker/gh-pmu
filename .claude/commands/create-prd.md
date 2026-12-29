---
version: "v0.133.0"
description: Transform a proposal into an Agile PRD using the IDPF framework.
argument-hint: "<issue-number> | --extract [<directory>] [--help]"
copyright: "Rubrical Works (c) 2026"
---
<!-- EXTENSIBLE -->
# /create-prd
Transform a proposal document into an Agile PRD with user stories, acceptance criteria, and epic groupings.
**Extension Points:** `.claude/metadata/extension-points.json` or `/extensions --list --command create-prd`

## Prerequisites
Load shared from `.claude/metadata/command-boilerplate.json` -> `prerequisites.common`. **Graceful degradation when boilerplate not found:** use defaults — `gh pmu` installed, `.gh-pmu.json` configured.
**Command-specific:** proposal issue with `proposal` label; body links `Proposal/[Name].md`; document exists in `Proposal/`; (Recommended) `CHARTER.md` + `Project/` documents.

## Arguments
| Argument | Description |
|----------|-------------|
| `<issue-number>` | Proposal issue (`123` or `#123`) |
| `--extract` | Extract PRD from codebase (requires `/charter`) |
| `--extract <directory>` | Extract from specific directory |
| `--assignee <value>` | GitHub login for the new issue. Omitted → `@me`. |
| `--help` | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js create-prd`, report its output, and STOP.

**Retired forms:** `extract` typed bare is no longer accepted — reject it with a message naming `--extract`, and do nothing else.

## Modes
| Mode | Invocation | Description |
|------|------------|-------------|
| **Issue-Driven** | `/create-prd 123` | Transform proposal to PRD |
| **Extract** | `/create-prd --extract [src/]` | Extract PRD from codebase |
| **Interactive** | `/create-prd` | Prompt for mode selection |

## Execution Instructions
**REQUIRED:** Load from `.claude/metadata/command-boilerplate.json` -> `executionInstructions.steps` and `executionInstructions.todoRules`. Defaults if missing: generate TaskCreate tasks from phases/steps, include extension point todos, track progress, re-read spec after compaction.

## Workflow (Issue-Driven Mode)

### Phase 1: Fetch Proposal from Issue
**Step 1: Parse issue number**
```bash
issue_num="${1#\#}"
```
**Step 2: Fetch and validate**
```bash
gh issue view $issue_num --json labels,body --jq '.labels[].name' | grep -q "proposal"
```
If not a proposal issue, error: `Issue #$issue_num does not have the 'proposal' label.` Tell user to create with `proposal: <description>`.

**Step 3: Extract proposal document path** — pattern `/Proposal\/[A-Za-z0-9_-]+\.md/`. If not found, error: `Could not find proposal document link in issue #$issue_num. Expected: File: Proposal/[Name].md`.

**Step 4: Load context files**
| File | Required | Purpose |
|------|----------|---------|
| `<extracted-proposal-path>` | Yes | Source proposal |
| `CHARTER.md` | Recommended | Project scope validation |
| `Project/Constraints.md` | Optional | Technical constraints |
| `Project/Architecture.md` | Optional | System architecture |

**Load Anti-Hallucination Rules:**
| Context | Rules Path |
|---------|------------|
| All projects | `{frameworkPath}/Assistant/Anti-Hallucination-Rules-for-PRD-Work.md` |

<!-- USER-EXTENSION-START: pre-analysis -->
<!-- USER-EXTENSION-END: pre-analysis -->

### Phase 2: Validate Against Charter
Write proposal title, problem statement and proposed solution to `.tmp-charter-scope-{random}.txt` (suffix shelled out); run `node .claude/scripts/shared/lib/charter-scope.js --command create-prd --text-file <file>`; `rm` after. `skipped` → one line why, continue. Otherwise make the **scope call** from the returned `inputs` as `scopeCall` in `.claude/metadata/charter-enforcement.json` directs — the helper decides nothing (#3645) — and report it in its one-line format, `Charter scope: <verdict> — "<bullet quoted>" — <reason in one sentence>`, with a stated reason; `boardThemes.available: false` → say the board themes were unavailable and decide on the bullets alone. When that verdict's `alignment.<verdict>.ask` is true (under `quiet`, only for `conflicts`), offer `resolutionOptions` from `.claude/metadata/charter-enforcement.json` via `AskUserQuestion` (`expand` follows its `expansionFlow`). Relay `warnings`. Advisory: never blocks the PRD.

### Phase 3: Analyze Proposal Gaps
| Element | Detection Patterns | Gap Action |
|---------|-------------------|------------|
| Problem statement | "Problem:", "Issue:", first paragraph | Ask if missing |
| Proposed solution | "Solution:", "Approach:" | Ask if missing |
| User stories | "As a...", "User can...", a populated `## Actors and Goals` section | Generate questions |
| Acceptance criteria | "- [ ]", "Done when" | Generate questions |
| Priority | A `p<N>` level on the board's priority scale (`node .claude/scripts/shared/lib/priority-scale.js` prints it), "High/Medium/Low" | Ask if missing |

A populated `## Actors and Goals` section (Phase 3.7) counts as user stories present.

<!-- USER-EXTENSION-START: post-analysis -->
<!-- USER-EXTENSION-END: post-analysis -->

### Phase 3.5: Extract Path Analysis (if present)
Check proposal for `## Path Analysis`. **If exists**, extract paths per category to inform PRD:
| Path Category | Informs |
|---------------|---------|
| Exception Paths | Error handling ACs |
| Edge / Corner Cases | Boundary-condition ACs |
| Negative Test Scenarios | Test plan negative cases |
| Nominal Path | Primary user story flow |
| Alternative Paths | Alternative flow ACs |
**Process:** parse each `###` under `## Path Analysis`; extract numbered items as scenarios; store by category for Phase 4.5 / 6.5. Missing: proceed — non-blocking.

### Phase 3.6: Extract Screen Spec References (if present)
**If `## Screen Specs`:** parse refs (e.g. `Screen-Specs/{Screen-Name}.md`); read each; use element data (field names, types, validation, defaults) to inform Phase 4.5 ACs.
**If `## Mockups`:** parse refs (e.g. `Mockups/{Screen-Name}-mockup.md`); note availability for cross-reference.
**Consumption only** — `/create-prd` reads refs, does not discover/create. Missing files: warn, continue. Neither section present: proceed — non-blocking.

### Phase 3.7: Extract Actors and Goals (if present)
**If the proposal has `## Actors and Goals`:** read each actor's entry (Actor, Goal, Trigger, Preconditions, Success outcome); store for Phases 3, 4, 4.5.
**Absent, or only the `To be documented` placeholder:** proceed — non-blocking; the Phase 3 gap questions stay.

### Phase 4: Dynamic Question Generation
Context-aware questions for missing elements. Reference specific proposal details; only ask truly missing items; allow "skip"/"not sure"; 3-5 questions at a time. Ask no user-story question that a populated `## Actors and Goals` section (Phase 3.7) answers.

<!-- USER-EXTENSION-START: pre-transform -->
<!-- USER-EXTENSION-END: pre-transform -->

### Phase 4.5: Story Transformation
Transform proposal requirements into Agile stories: identify USER, CAPABILITY, BENEFIT, then transform.
**With a populated `## Actors and Goals` section (Phase 3.7):** per entry, the story role (`As a …`) is the entry's Actor and the story's want (`I want …`) is that actor's Goal; its Trigger and Preconditions inform its stories' ACs. Requirements no entry covers follow the steps above.
**Anti-Pattern:** flag implementation details (file operations, internal changes, code-level) and move to Technical Notes.

**E2E Detection (#3490).** Before transforming stories, resolve the gate e2e suites through `framework-config.js` — never a raw read of `framework-config.json`:
```bash
node -e "const fc=require('./.claude/scripts/shared/lib/framework-config.js');let s=[];let error=null;try{const t=(fc.read(process.cwd()).testing||{}).suites;if(t!==undefined&&!Array.isArray(t))throw new Error('testing.suites is not an array');s=(t||[]).map(fc.normalizeSuite)}catch(e){error=e.message}const e2e=s.filter((x)=>x.role === 'e2e');console.log(JSON.stringify({gate:e2e.filter((x)=>x.execution === 'gate'),manualOnly:e2e.filter((x)=>x.execution === 'manual-only'),error}))"
```
`normalizeSuite` applies the defaults, so an absent `execution` reads as `gate`. **`error` set → the declaration could not be read** (missing or invalid `framework-config.json`, a non-array `testing.suites`): report `E2E: testing.suites[] could not be read (<error>) — no E2E requirements added.` and continue as absent. Never report an unread declaration as `No gate e2e suite declared`.
- **`gate` non-empty — declared.** Mark every story `**User journey:** yes | no` (prd-template field): `yes` when the story describes a user journey or UI flow a user drives end to end. The line makes the classification visible and correctable at `/review-prd`. Every `yes` story gains one acceptance criterion requiring an E2E test with the declared harness and suite id: `- [ ] An E2E test in suite \`{id}\` (\`{full}\`) covers this journey`. More than one gate e2e suite → name each one the journey crosses.
- **Only `manual-only` records** (a `none-<key>-e2e` none-applicable record, or an install pending): a `manual-only` e2e record does not declare support. Report `E2E: <id> is manual-only — not applicable; no E2E requirements added.` and continue as absent.
- **Neither:** report `No gate e2e suite declared — no E2E requirements added.` Stories carry no `**User journey:**` line and no E2E acceptance criterion; the PRD is unchanged from a run before #3490.

<!-- USER-EXTENSION-START: post-transform -->
<!-- USER-EXTENSION-END: post-transform -->

#### Solo-Mode Epic Preference
Check `reviewMode` from `framework-config.json`:
```javascript
const { getReviewMode } = require('./.claude/scripts/shared/lib/review-mode.js');
const mode = getReviewMode(process.cwd(), null);
```
| Mode | Behavior |
|------|----------|
| `solo` | Prompt user: consolidate into single epic? |
| `team` / `enterprise` | No prompt — standard multi-epic grouping |
**Solo prompt** (via `AskUserQuestion`):
```javascript
AskUserQuestion({
  questions: [{
    question: "Solo mode detected. Group all stories under a single epic for simplicity? (Or keep multiple epics for planned workstream use)",
    header: "Epics",
    options: [
      { label: "Single epic (Recommended)", description: "Consolidate all stories under one epic — simpler for solo dev" },
      { label: "Keep multiple epics", description: "Standard multi-epic grouping (e.g., for concurrent workstreams)" }
    ],
    multiSelect: false
  }]
});
```
Confirmed: consolidate to 1 epic, title from proposal name (e.g. "Epic 1: {Feature Name}"), stories become Story 1.1, 1.2, ... Declined: standard multi-epic grouping. `team`/`enterprise`: skip entirely.
### Phase 4.6: AC Feasibility Gate (#2425)
Re-read `.claude/metadata/ac-feasibility-prompts.json`. For each AC produced in Phase 4.5, apply `classify`, `verificationGate`, `deliverableSplit`, `phaseFeasibility` prompts. On `verificationGate.triggerPhrases` match + no existing test using that mechanism (Grep), **ASK USER**: (a) rewrite, (b) feasibility spike + issue, or (c) weaker mechanism. **Do not proceed to Phase 5 until each flagged AC resolved.** Trigger list heuristic; prompts load-bearing. No `prdLevel` block needed — the four prompts handle coarse ACs.

**`phaseFeasibility` — blocking here, as the other three are** — the question `verificationGate` does not ask: can this AC close inside the phase that owns it? A named mechanism can exist and the AC still be unsatisfiable ("user-reviewed and approved before merge" names a real review whose output does not exist when the box must be checked). Ask whether the condition is knowably true when `/work` reaches Step 5. Apply `phaseFeasibility.actionIfOutOfPhase`:
| Disposition | When | Result |
|---|---|---|
| **Drop** | Work appears in `phaseFeasibility.ownedElsewhere` — CHANGELOG, tagging, release publication belong to `/prepare-release` | Do not author the AC; report which command owns it |
| **Drop** | AC restates the project's test command passing ("`npm test` passes", "the test suite passes") — `dischargedByWorkflow`; the `/work` Step 4f sweep already runs it | Do not author the AC; report that `/work` Step 4f owns it. **Keep it** when `keptWhen` holds (no verification set declared, so Step 4f runs nothing) |
| **Annotate** | Gate is genuinely load-bearing (required human review or sign-off) | `- [ ] {acText} → GATE: {phase}` per `annotationFormat`, and **name the event that resolves it** — a token that cannot name one is not a gate |
**Do not proceed to Phase 5 until every out-of-phase AC is dropped or annotated.** Blocking rather than warning-only because a PRD AC is not authored once: `/create-backlog` materializes it into story bodies, so one unannotated out-of-phase PRD AC becomes one in every inheriting story, each deadlocking its own `in_review`. `/bug` and `/enhancement` warn instead — one issue from free text, no fan-out.

**"Document updated" AC (#3646).** When each story's scope changes the project's architecture, constraints, test strategy or a key decision, **ASK USER** whether to add an AC naming the living document it updates — `Project/Architecture.md`, `Project/Constraints.md`, `Project/Test-Strategy.md` or a `Construction/Design-Decisions/` entry (e.g. `- [ ] Project/Architecture.md updated to describe <the change>`). An AC may name `CHARTER.md` only when the work introduces a new kind of entity or adopts a new technology: a new Key Entities or Tech Stack row, with no count and no version. Never an AC updating a count or a version in `CHARTER.md` — counts are derived, versions live in manifests; `/review-issue` flags one (`charter-ac-stored-value`). Declined → nothing added.
### Phase 4.7: Story Dependencies (#3785)
Every story gets a `**Depends on:**` line (prd-template field) — `Story X.Y, Story X.Z` or `none`. `/create-backlog` copies it into each story issue and `/work` orders members from it, so an omitted edge starts a story before what it uses exists.
**The inference rule lives in one place — `.claude/scripts/shared/lib/story-dependency-inference.js` (`RULE`) — never restated here.** Run it on the final stories (after Phase 4.6): write the draft `### Story X.Y` blocks to `.tmp-prd-stories-{random}.md` (suffix shelled out once, `05-windows-shell.md` § Naming the temp file), then:
```bash
node .claude/scripts/shared/lib/story-dependency-inference.js --prd $STORIES_FILE
```
`rm` it after. JSON: `candidates` (per story: `on`, `artifact`, `ac`, `reason`), `edges`, `lines` (formatted value per story), `ok`, `cycle`, `message`. Add any edge the helper cannot see (behavior extended without a backticked artifact) by the same rule, and say which edges are yours. `unknown` (stated edge to a story not in the PRD) and `unreadable` (stated entry that is not a story id) are shown to the user with the edges — an unreadable line stays verbatim in `lines`, never rewritten as `none`.
**Show the inferred edges for confirmation** before Phase 5: print a table (story, `Depends on`, reason), then **ASK USER** via `AskUserQuestion` to accept or name corrections. Write the **confirmed** line into every story. `none` is written only when no edge applies to that story — it asserts no dependency, never "unknown".
**Cycle → report, never write.** The helper checks the graph that would be written (a stated line where present, else inferred edges), so put the confirmed lines into the scratch stories and re-run before writing. `ok: false` → print `message` (names every story in the cycle), ask which edge to drop; no Phase 5 until a re-run returns `ok: true`. A cyclic `**Depends on:**` set is never written to the PRD.
### Phase 5: Priority Validation
| Priority | Distribution |
|----------|--------------|
| First level (Must) | <=40% |
| Second level (Should) | 30-40% |
| Every later level (Could) | >=20% |
**Small PRD Exemption:** skip for <6 stories.

<!-- USER-EXTENSION-START: pre-diagram -->
<!-- USER-EXTENSION-END: pre-diagram -->

### Phase 5.5a: Diagram Style Selection
Guarded load: verify `.claude/skills/mermaid-uml/SKILL.md` exists before offering Mermaid; build options from the check:
```javascript
AskUserQuestion({
  questions: [{
    question: "Which diagram style should this PRD use?",
    header: "Diagrams",
    options: [
      { label: "Mermaid (UML, renders on GitHub)", description: "Mermaid UML via the mermaid-uml skill — .md source + .html viewer per diagram in Diagrams/; clean diffs, renders on GitHub" },
      { label: "ASCII (Text-based UML)", description: "Text-based UML inline in PRD markdown — renders everywhere, clean diffs, no external tooling" }
    ],
    multiSelect: false
  }]
});
```
Skill present → both. Missing → ASCII only: print `mermaid-uml skill is not installed — Mermaid diagrams unavailable; install it via Praxis Hub Manager. Using ASCII.` and select ASCII without asking (one option is no choice); never blocks. Store selection for 5.5b.

### Phase 5.5b: Diagram Generation
| Type | Default | When |
|------|---------|------|
| Use Case | ON | User-facing features |
| Activity | ON | Multi-step workflows |
| Sequence | OFF | API/service interactions |
| Class | OFF | Data models, entities |
| Component | OFF | System architecture |
| State | OFF | State machines |
**Mermaid style:** read `.claude/skills/mermaid-uml/SKILL.md` (verified in 5.5a) and follow its `resources/*.md` relative to the skill directory. **Do NOT invoke it with the Skill tool** — read the file, so Phase 6 still runs. If missing since 5.5a, report `mermaid-uml skill not installed. Install via Praxis Hub Manager.` and fall back to ASCII. **MUST** write each diagram as the skill's `.md` (holds the ```mermaid block; renders on GitHub) + `.html` (browser viewer) pair at `PRD/{PRD-Name}/Diagrams/{Epic-Name}/{type}-{description}.md` / `.html`; link the `.md` from the PRD's Diagrams table; commit both.
**Pair check (MUST):** verify the pair, never assume it — run from the project root. Each `Diagrams/` `.md` lacking its `.html` gets the viewer from the skill's `resources/viewer-template.html` (source escaped per the skill) and a `viewer written: <path>` line; a `.md` with no ```mermaid block prints `no mermaid block: <path>` and exits non-zero — fix it, re-run. Relay every line.
```bash
node - "PRD/{PRD-Name}/Diagrams" <<'EOF'
const fs = require('fs');
const path = require('path');
const root = process.argv[2];
const template = fs.readFileSync('.claude/skills/mermaid-uml/resources/viewer-template.html', 'utf8');
const fence = /\x60{3}mermaid\r?\n([\s\S]*?)\r?\n\x60{3}/;
const walk = d => fs.readdirSync(d, { withFileTypes: true }).flatMap(e => {
  const f = path.join(d, e.name);
  return e.isDirectory() ? walk(f) : e.name.endsWith('.md') ? [f] : [];
});
let failed = 0;
for (const md of fs.existsSync(root) ? walk(root) : []) {
  const html = md.slice(0, -3) + '.html';
  if (fs.existsSync(html)) continue;
  const m = fs.readFileSync(md, 'utf8').match(fence);
  if (!m) { console.error('no mermaid block: ' + md); failed = 1; continue; }
  const source = m[1].replace(/<(?=[\/\\]|!--)/g, '<\\');
  fs.writeFileSync(html, template.replace('{{MERMAID_SOURCE}}', () => source));
  console.log('viewer written: ' + html);
}
process.exit(failed);
EOF
```
**ASCII style:** generate UML **inline** in PRD markdown with box-drawing characters. Rules: wrap in ` ```text ... ``` ` for monospace; no plain-ASCII substitutes (`+`, `-`, `|`); proper monospace alignment (one col per char); place under `### Diagrams` per epic. No `Diagrams/` directory — all inline.
**ASCII templates:**
| Type | Key Elements |
|------|-------------|
| Use Case | Actors (stick figure), ellipses, system boundary |
| Activity | Start/end nodes, action boxes, decision diamonds, arrows |
| Sequence | Participant boxes, lifelines, arrows, activation bars |
| Class | Class boxes with compartments (name, attributes, methods) |
| Component | Component boxes with stereotype, interfaces |
| State | State boxes, transitions with labels, start/end markers |

<!-- USER-EXTENSION-START: diagram-generator -->
<!-- USER-EXTENSION-END: diagram-generator -->

<!-- USER-EXTENSION-START: post-diagram -->
<!-- USER-EXTENSION-END: post-diagram -->

<!-- USER-EXTENSION-START: pre-generation -->
<!-- USER-EXTENSION-END: pre-generation -->

### Phase 6: Generate PRD
Structure: `PRD/{PRD-Name}/PRD-{PRD-Name}.md` with a `Diagrams/{Epic-Name}/{type}-{description}.md` + `.html` pair under it (Mermaid; the PRD links the `.md`; the `PRD/{name}/` commit includes each `.html` the pair check wrote). ASCII style: diagrams inline, no `Diagrams/`. Flat legacy PRDs (`PRD/PRD-{name}.md`) grandfathered.
Create PRD at `PRD/{name}/PRD-{name}.md`. Load template `{frameworkPath}/Templates/artifacts/prd-template.md` and populate. **Graceful degradation:** template missing — warn `"PRD template file missing, using inline fallback."`, use sections: Overview, Epics, User Stories, Diagrams, Technical Notes, Non-Functional Requirements, Out of Scope, Dependencies, Open Questions.

<!-- USER-EXTENSION-START: post-generation -->
<!-- USER-EXTENSION-END: post-generation -->

<!-- USER-EXTENSION-START: quality-checklist -->
<!-- USER-EXTENSION-END: quality-checklist -->

### Phase 6.5: Generate TDD Test Plan
**Step 1: Load test configuration**
| Source | Data |
|--------|------|
| `Project/Test-Strategy.md` | Test framework, coverage targets, TDD philosophy |
| `CHARTER.md` § Tech Stack | Language (test syntax) |
**Fallback if Test-Strategy.md missing:** check `{frameworkPath}/IDPF-Agile/Agile-Core.md` TDD Cycle section; warn `"No Test-Strategy.md found. Using framework defaults. Run /charter to customize."`; defaults 80% unit coverage, framework "TBD".
**Step 2: Generate** `PRD/{name}/Test-Plan-{name}.md`. Load template `{frameworkPath}/Templates/artifacts/test-plan-template.md`; populate. **Graceful degradation:** template missing — warn `"Test plan template file missing, using inline fallback."`, sections: Source, Test Strategy Overview, Epic Test Coverage, Integration Test Points, E2E Scenarios, Coverage Targets, Approval Checklist.
**Derivation:** parse each story's ACs; generate 2-3 test cases per AC (valid, invalid, edge); identify cross-story/cross-epic integration points; extract E2E scenarios from user journeys.

**E2E from the declaration (#3490).** With a gate e2e suite declared (Phase 4.5), the test plan's E2E framework row is filled from the declared suite — `{full}` (suite `{id}`) — not from Test-Strategy.md, and the E2E Scenarios table gets one row per `User journey: yes` story. Absent or `manual-only`: unchanged — Test-Strategy.md, else "TBD".
### Phase 6.6: Create Test Plan Approval Issue
**Assignee:** substitute `{assignee}` from the helper: `node .claude/scripts/shared/lib/gh-pmu-config.js --assignee <login>` when the user supplied a login, else `node .claude/scripts/shared/lib/gh-pmu-config.js --assignee` (bare flag, no value). NEVER run the helper with no arguments — it exits 1 with a usage message. Returns the login, or `@me` for the bare flag; reads no config file. NEVER hardcode a login or drop the flag (omitted `--assignee` silently creates an unassigned issue). Unresolvable login → `gh pmu` exits 1 and creates nothing; report the error, do NOT retry without the flag. Applies to both `gh pmu create` calls below.
**Body via temp file, never inline `--body`.** Gate `no-aspirational-mechanism`'s text contains backticks; inside a double-quoted `--body` bash runs them as command substitution. `05-windows-shell.md` requires `-F` regardless.
**Generate the approval body path first — once per invocation, before the body is composed.** A fixed path is shared by every session running this command in this working directory: one write landing between another's write and its `gh pmu create` files the second issue with the first one's body, and nothing reports it. The issue number cannot supply the uniqueness — it does not exist until after the body is written, which is why #1034's per-issue fix covers editing and not creation. Take the suffix from a shelled-out command, never invented — **the same scheme `/bug` uses (#2980)**:
```bash
APPROVAL_FILE=".tmp-test-plan-approval-$(node -e "console.log(require('crypto').randomBytes(4).toString('hex'))").md"
```
Use `$APPROVAL_FILE` at every site below — the Write tool target, `gh pmu create -F`, the `rm`. **Keep the `.tmp-` prefix**: it is what lets the startup stale-scratch sweep collect a file an interrupted run left behind.
Write `$APPROVAL_FILE`:
```markdown
## Test Plan Review

A TDD test plan has been generated for **{Name}**.

**Test Plan:** PRD/{name}/Test-Plan-{name}.md
**PRD:** PRD/{name}/PRD-{name}.md

## Review Checklist

- [ ] All PRD acceptance criteria have test cases
- [ ] Edge cases and error conditions identified
- [ ] Integration points between epics mapped
- [ ] E2E scenarios cover critical journeys
- [ ] Coverage targets are realistic
- [ ] No AC names an aspirational verification mechanism (all named mechanisms already in use in this repo; see `.claude/metadata/ac-feasibility-prompts.json`)

## Instructions

1. Review the test plan document
2. Check all boxes above when satisfied
3. Comment with any required changes
4. Close this issue to approve

**⚠️ Create-Backlog is blocked until this issue is closed.**
```
```bash
gh pmu create --label test-plan --label approval-required --assignee {assignee} \
  --title "Approve Test Plan: {Name}" \
  -F $APPROVAL_FILE \
  --status backlog
rm $APPROVAL_FILE
```
**The six `## Review Checklist` lines render from `.claude/metadata/test-plan-approval-gates.json` `gates[].text`, in declared order (#2710).** Do NOT reword here — `tests/metadata/test-plan-approval-gates.test.js` compares them element-wise against the gate file AND the template `## Approval Checklist`; a one-surface change fails CI. The two were independently worded and had diverged (five items vs six).
Update test plan frontmatter with the approval issue number after creation.

### Phase 7: Proposal Lifecycle Completion
**Only Issue-Driven Mode.**

**Step 1: Move proposal document** — check git tracking first.
```bash
git ls-files --error-unmatch Proposal/{Name}.md 2>/dev/null
git add Proposal/{Name}.md       # if untracked
git mv Proposal/{Name}.md Proposal/Implemented/{Name}.md
```
`git ls-files` succeeds = tracked, skip `git add`; fails = untracked, `git add` before `git mv`.

**Step 2: Close proposal issue**
```bash
gh issue close $issue_num --comment "Transformed to PRD: PRD/{name}/PRD-{name}.md"
gh pmu move $issue_num --status done
```

**Step 3: Create PRD tracking issue**
```bash
gh pmu create --label prd --assignee {assignee} \
  --title "PRD: {Name}" \
  --body "## PRD Document

**File:** PRD/{name}/PRD-{name}.md
**Test Plan:** PRD/{name}/Test-Plan-{name}.md
**Source Proposal:** #$issue_num (closed)

## Status

- [ ] PRD reviewed
- [ ] Test plan approved (see #{test_plan_issue})
- [ ] Ready for backlog creation

## Next Step

1. Review and close test plan approval issue: #{test_plan_issue}
2. Run: \`/create-backlog {this-issue-number}\`" \
  --status backlog
```

**Step 3a: Offer to Assign the Test-Plan and PRD Issues to the Current Branch (#2657)**
Runs **immediately after** Step 3 — the first moment both issue numbers exist; earlier would assign half the pair. Both are work on this branch (Step 4 commits their documents with `Refs #N`), but nothing told the branch tracker they exist, so `/done --all` could not discover an in-review test plan and the branch under-reported what shipped. Observed on #2646/#2647: created, reviewed twice, resolved and committed before either reached tracker #2654.
**Offer, never force** (`06-runtime-triggers.md`). `AskUserQuestion`: assign **both** to the current branch (recommended when an open tracker exists for it), another open branch, or skip — assign later with `/assign-branch`.
**Declining mutates nothing** — no assignment, status change, body edit or label; Step 4 proceeds unchanged. A decline is **not** recorded: the step is cheap to re-offer, and a persisted bypass would suppress it forever after one skip.
**On acceptance, delegate** — do not re-derive assignment logic. Report the helper's result verbatim, failures included:
```bash
node .claude/scripts/shared/assign-branch.js "{test_plan_issue} {prd_issue}"
```
**No assignable branch → report and continue.** Detached HEAD, `main`, or no open branch tracker for the current branch: emit **no offer**, report why, proceed to Step 4. **Do NOT escalate into branch creation** — `assign-branch.js` answers `NO_BRANCH_FOUND` with suggestions and `/assign-branch` then offers `gh pmu branch start`, but `/create-prd` must not grow a branch-creation prompt as a side effect of creating a PRD. Delegation is conditional on a branch already existing.
**Already assigned → suppress and report** the existing assignment in Step 5 output, making the step **idempotent**. Re-assignment to a different branch is `/assign-branch`'s.
**Step 4: Commit generated artifacts** — one atomic helper commit (#4311) after Steps 1-3. Name both sides of the Step 1 `git mv`: the old path carries the deletion.
```bash
node .claude/scripts/shared/commit-artifacts.js --issue $issue_num --paths "PRD/{name}/" "Proposal/{Name}.md" "Proposal/Implemented/{Name}.md" --message "generate PRD + Test Plan, move proposal to Implemented"
```
`commit_sha` = JSON `sha` (`null` when nothing committed).
**Edge cases:**
| Situation | Response |
|-----------|----------|
| No changes to commit | Status `noop`; skip, continue — non-blocking |
| Unrelated staged changes | Helper commits named paths only — they stay out, still staged |
| Proposal already in `Implemented/` | `Proposal/{Name}.md` reported in `missing`; commit covers `PRD/{name}/` |
| Diagrams (Mermaid) | `PRD/{name}/Diagrams/` (`.md` + `.html` pair, including each `.html` the 5.5b pair check wrote) — covered by `PRD/{name}/` |
| Status `failed` (hook rejection) or `refused` (closing keyword in the message) | Report its `error`; on disk, uncommitted — never roll back |
**Message discipline:** helper writes `Refs #$issue_num — …`, refuses `Fixes`/`Closes`/`Resolves` (`.claude/rules/02-github-workflow.md`) — Step 2 already closed the proposal.

**Step 5: Report completion**
```
PRD: PRD/{name}/PRD-{name}.md | Test Plan: PRD/{name}/Test-Plan-{name}.md
Proposal archived: Proposal/Implemented/{Name}.md | Proposal issue #{issue_num} closed
PRD tracker issue: #{prd_issue_num} | Test plan approval issue: #{test_plan_issue_num}
Diagrams: PRD/{name}/Diagrams/ (if generated)
Committed: {commit_sha} (empty if skipped)
⚠️ Approve test plan (#{test_plan_issue_num}) before running /create-backlog
Next: /create-backlog {prd_issue_num}
```

## Interactive Mode
For `/create-prd` (no arguments): prompt `1. From a proposal issue (enter issue number)` / `2. From existing code (extraction)`. Option 1: prompt for issue number, run Issue-Driven workflow.

## Workflow (Extract Mode)
For `/create-prd --extract` or `/create-prd --extract <directory>`:

### Step 1: Check Prerequisites
Verify `.claude/skills/codebase-analysis/SKILL.md` exists. Check the `Project/` documents via `node .claude/scripts/shared/lib/charter-shape.js --locate <Architecture.md|Constraints.md|Test-Strategy.md>`.
**If skill missing:** `codebase-analysis skill not installed. Install via px-manager or ask user to install.` -> **STOP**
**If a `Project/` document is missing:** warn; offer `/charter` (non-blocking); `legacy: true` → report its `message` (names `/charter --refresh`), never read the old path.

### Step 2: Load Skill
Read `.claude/skills/codebase-analysis/SKILL.md` for analysis capabilities and workflow.

### Step 3: Run Codebase Analysis
Delegate to codebase-analysis skill (entire project or specified directory). Skill handles tech stack, architecture inference, test parsing, NFR detection.

### Step 4: Bridge to Phase 6
Use skill output to generate PRD via Phase 6. Same diagram selection (5.5a) and generation (5.5b) as Issue-Driven. Present extracted features with confidence levels for user selection before generation.

### Step 5: Add Extraction Metadata
Augment Phase 6 output: confidence levels per story, extraction metadata section, evidence citations per feature.

### Step 6: Commit generated PRD
No proposal to move, no PRD tracker yet — PRD directory only, `--no-issue`, message names the extraction source instead of `Refs #`:
```bash
node .claude/scripts/shared/commit-artifacts.js --no-issue --paths "PRD/{name}/" --message "Add extracted PRD: {name} (source: {extract_path})"
```
`commit_sha` = JSON `sha` (`null` on `noop`). `failed` or `refused` → report its `error`, continue — never roll back; PRD stays on disk uncommitted.
**Why no `Refs #`:** Extract Mode runs without upstream proposal issue. PRD tracker (if manually created later) can be linked via follow-up commit. Commit unconditional (no flag to suppress) — `git reset HEAD~1` if user wants to regroup.

## Error Handling
| Situation | Response |
|-----------|----------|
| Issue not found | "Issue #N not found. Check the issue number?" |
| Missing proposal label | "Issue #N does not have 'proposal' label." |
| No proposal path in body | "Could not find proposal document link in issue body." |
| Proposal file missing | "Proposal not found at <path>. Check the file exists?" |
| No `Project/` documents | "No charter context. Proceeding with limited validation." |
| User skips all questions | "Insufficient detail. Add more to proposal first?" |
| Empty proposal | "Proposal needs more detail. Minimum: problem + solution." |

## Quality Checklist
- [ ] All user stories have acceptance criteria
- [ ] Requirements prioritized on the board's priority scale
- [ ] Priority distribution valid (or <6 stories)
- [ ] Every story has a confirmed `**Depends on:**` line; no cycle (Phase 4.7)
- [ ] Technical Notes separated from stories
- [ ] Out of scope explicitly stated
- [ ] Open questions flagged
- [ ] PRD is Create-Backlog compatible
### Step 8: Closing Cleanup
The prune is **part of** this step, and this step is **numbered** — what makes the claim hold. `One task per numbered step` now covers it, so an unpruned list surfaces as an unfinished task like any other step. The same claim as prose alone was overridden by the rules beside it (#2641).

**Prune the task list** (unconditional — every path, including early-exit paths where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/create-prd` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (user TODOs).

**End of /create-prd Command**
