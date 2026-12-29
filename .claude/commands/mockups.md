---
version: "v0.133.0"
description: Create text-based or diagrammatic screen mockups, using the IDPF framework.
argument-hint: "[#NN] [--from-image <path>] [--no-design-system] [--help]"
copyright: "Rubrical Works (c) 2026"
---

<!-- EXTENSIBLE -->
# /mockups
Creates text-based or diagrammatic UI screen mockups. Fully interactive — asks what is needed using `AskUserQuestion`. Optional `#NN` pre-populates context from a bug, enhancement, proposal, or PRD.
**Extension Points:** See `.claude/metadata/extension-points.json` or run `/extensions --list --command mockups`
**Prerequisites:** shared screen spec schema `.claude/metadata/screen-spec-schema.json`; a design system at `Design-System/idpf-design.tokens.json` — missing → Step 1e creates it inline; `--no-design-system` opts one run out.
## Arguments
| Argument | Required | Description |
|----------|----------|-------------|
| `#NN` | No | Bug, enhancement, proposal, or PRD issue; body pre-populates the interactive flow. |
| `--from-image <path>` | No | AC21 — reference image as visual baseline. Validated by `validateScreenshotFile` (`.claude/scripts/shared/lib/screenshot-input.js`; NFR-3 mime allowlist png/jpeg/webp). Bypasses Q4. With no design system, Step 1e bootstraps tokens from this image. |
| `--no-design-system` | No | Per-run opt-out (throwaway mockup): no design system created or read; built-in styling. Step 7 reports `Tokens: skipped (--no-design-system)`; the catalog entry records `designTokens: "skipped"`. |
| `--help` | No | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js mockups`, report its output, and STOP.

**Removed flags (#4253):** `--serve`, `--port` / `-p`, `--open`, `--showcase` and `--apply-decisions` were removed; this command starts no server. When one is passed, never drop it and carry on: report `{flag} was removed. Open this project in Praxis Hub Manager to view Mockups/.` for each one, then STOP: create no task list and run no step.
```
/mockups #42                         # Interactive with issue #42 context
/mockups --from-image ./design/home.png
/mockups --no-design-system        # Throwaway: no design system created or read
```
## Execution Instructions
**REQUIRED:** Before executing:
1. **Create Task List:** Parse workflow steps, use `TaskCreate` to create tasks
2. **Include Extensions:** Add task for each non-empty `USER-EXTENSION` block
3. **Track Progress:** Mark tasks `in_progress` → `completed` as you work
4. **Post-Compaction:** Re-read spec and call `TaskList` to resume from first incomplete task
## Workflow

<!-- USER-EXTENSION-START: pre-mockup -->
<!-- USER-EXTENSION-END: pre-mockup -->

### Step 1: Discovery and Interactive Setup
### Step 1a: Load Context
**If `#NN` provided:**
1. Read the issue: `gh issue view #NN --json body,title,labels`
2. Extract issue type (labels: bug, enhancement, proposal, prd), screen/feature names in title or body, existing mockup or spec references.
**Always:** Read `.claude/metadata/screen-spec-schema.json` for spec creation.
### Step 1b: Discover Existing Content
Before any question, run `node .claude/scripts/shared/lib/mockup-set-deprecation.js list`, which returns every `Mockups/{Name}/` and each folder inside `Mockups/Deprecated/` (itself, in any letter case, never a set). `ok: false` → report its `error` and STOP. Inventory each set's `Specs/`, `Screens/`, `AsciiScreens/` (names, types, counts) and note its `deprecated` flag. **Deprecated mark (#4706):** an empty regular file `Mockups/{Name}/.deprecated` (content never read), which Praxis Hub Manager also reads and writes. A directory or link of that name, or one whose existence cannot be determined, leaves the set current. A set inside `Mockups/Deprecated/` is deprecated with or without it. This informs which options Step 1d pre-selects; it never removes a question or an option, except that Step 1c, Q2 and Q4 "From screen catalog" leave out a deprecated set (not current).
### Step 1b-ii: ASCII-Only Detection and Conversion Offer
ASCII-only set = `Mockups/{Name}/AsciiScreens/` has files AND `Mockups/{Name}/Screens/` holds no `.html` mockups (empty, missing, or other files only).
**If detected**, use `AskUserQuestion`:
- Question: "This mockup set contains only ASCII mockups. Would you like to convert them to interactive mockups and create specs?"
- Options: **Yes, convert** — generate interactive `.html` mockups from ASCII sources and create screen specs in `Specs/`; **No, continue** — skip conversion
**If Yes:**
1. For each ASCII mockup, generate `Screens/{Screen-Name}-mockup.html` from its layout/element data — the Step 2 **Interactive HTML mockup** format, themed via `paletteToCSS()` (conversion runs before Step 1e, so run Step 1e here first — its decision and palette carry over; `'stop'` ends the run before any conversion is written)
2. Create `Mockups/{Name}/Specs/{Screen-Name}.md` for each converted screen if absent
3. Report: `"Converted {N} ASCII mockups to interactive mockups. Created {M} screen specs."`
4. Continue normal processing
**If No:** continue; ASCII mockups remain. **Not ASCII-only** (has interactive mockups, or empty/new): skip silently.
### Step 1c: Pipeline Context Detection
**If `#NN` provided**, check for other UI pipeline artifacts:
**Screen specs:**
1. Issue body or linked proposal has a `## Screen Specs` section with file references
2. Scan `Mockups/*/Specs/` of current sets only, never a deprecated set's (Step 1b), for specs matching screens named in issue title/body
3. Found → at Q4 pre-select "From existing material" (level 1) and "From existing screen specs" (level 2), and list the matches. Report: `"Screen specs found: {names} — available as starting point."`
**Path analysis:**
1. Proposal with linked file: read it for a `## Path Analysis` section
2. Enhancement or bug: check the issue body for `## Path Analysis`
3. Found → parse categories and path counts. Report: `"Path analysis found: {N} paths across {M} categories."`
4. Use `AskUserQuestion`:
   - "Use path analysis to scope mockups" — mockups organized by scenario paths (nominal flow, error states, edge cases)
   - "Ignore path analysis — scope mockups by screen" — standard screen-driven flow
5. "Use path analysis": one mockup per confirmed path implying a distinct screen state; group by scenario category in the README.
**No `#NN` or no artifacts:** skip silently to Step 1d.
### Step 1d: Interactive Question Flow
**Spec-literal option lists (#2383 design decision):** the lists below are the contract. Present each question with its options **verbatim**. Context may only **pre-select** a listed option — never substitute, omit (a question whose options are still valid), or invent options. Keep the full list visible so the user can override. A list over the 4 options `AskUserQuestion` accepts is presented in the grouped (Q4) or paged (Q2) form written below, every option reachable. Rationale: `Construction/Design-Decisions/2026-04-19-mockups-catalog-screens-spec-literal-questions.md`.
**Q1: What would you like to do?** **Always present all three options when existing mockups are found**; issue-type pre-selection never omits an option or skips Q1 (`#NN` on an enhancement/proposal still lists "Modify existing mockups" and "View/browse existing mockup sets"). Use `AskUserQuestion`:
- "Create new mockups"
- "Modify existing mockups"
- "View/browse existing mockup sets"
`#NN` → pre-select by type (enhancement/proposal → "Create new mockups"; bug referencing a screen → "Modify existing mockups"). No existing mockups → skip Q1, default "Create new mockups". Deprecated sets count as existing mockups (still viewed and unmarked).
**View/browse flow** (Q1 "View/browse existing mockup sets"): run `node .claude/scripts/shared/lib/mockup-set-deprecation.js view`, print its `lines` (every set, deprecated ones labeled `Deprecated`), and ask its `question` with exactly the labels it returns — the one place a set is marked or unmarked; only the mark is written. Run the chosen option's `run` as given, report `ok: false` by its `error`, and after a `mark` or `unmark` run `view` again until the chosen option has no `run`, `question` is null or `view` itself fails. No other step then runs but 8 and 9. Step 8 covers only the changed marks `git status --porcelain -- <pathArg>…` lists (`pathArg` as `mark` and `unmark` return it): stage those alone; none listed → skip Step 8.
**Q2: Which mockup set?** Use `AskUserQuestion`:
- Each current `Mockups/{Name}/` set as an option (here and in "existing set" below: current sets only — deprecated sets are left out of both flows) — **directory name verbatim**. Do NOT annotate with type, count or metadata (not `"sandbox (HTML mockups)"` — that conflates Q2 with Q3).
- "Create a new mockup set" (Create-new flow only; the Modify existing flow lists existing sets alone). No existing set → Q2 is not asked (`AskUserQuestion` needs 2+ options); the Create-new flow continues at Q2a.
**More than 4 options:** `AskUserQuestion` accepts at most 4 per question. Over 4 → page the sets alphabetically, **2** per page (Create-new) or **3** (Modify existing). Each page is one `AskUserQuestion`: its sets, "More sets…" (next page; the last returns to the first), then "Create a new mockup set" in Create-new. Every set is on exactly one page; pre-selecting a set opens on its page.
**Q2a** (if "Create a new mockup set"): ask the name via `AskUserQuestion` free text (`#NN` → derive from the issue title's first noun phrase/feature name and pre-suggest it). Creates `Mockups/{Name}/`. `Deprecated` and the name of a marked set are refused, in any letter case: report why (`Mockups/Deprecated/` holds retired sets; a marked set is deprecated) and ask Q2a again.
**Q3: What type of mockups do you need?**
**Always ask in the Create-new flow.** Never skip on inferred type; existing content may only **pre-select**. Skipping Q3 makes the ASCII and Both paths unreachable on sets already containing HTML.
Use `AskUserQuestion`:
- "Interactive HTML mockups" → `Screens/` as `.html`
- "ASCII/text mockups" → `AsciiScreens/`
- "Both ASCII + HTML" → `AsciiScreens/` and `Screens/` as `.html`
`/mockups` produces planning artifacts only (HTML / ASCII); framework-native components (AC15/AC16/AC17 removed per PRD #2333) are out of scope, produced during `/work`.
**Q4: How should screen content be sourced?**
**Present the full option set verbatim.** Do NOT substitute (e.g., "Regenerate Login and/or Dashboard" in place of "From existing screen specs") or drop options ("From screen catalog" always appears when `Mockups/screen-catalog.json` exists). Only permitted adaptations: spec-documented conditional visibility ("From issue #NN description" only with `#NN`), and **pre-selection** from context, made at both levels below (group at level 1, option at level 2).
**Q4 level 1 — source group.** `AskUserQuestion` accepts at most 4 options, so the six sources are asked in two levels, never one flat list; each source is in exactly one group, reached in two picks. Use `AskUserQuestion`:
- "From existing material"
- "Generate fresh"
**Q4 level 2 — source** (`AskUserQuestion` with the chosen group's options):
- Group "From existing material":
  - "From existing screen specs" (replaces `--from-spec`; Q4a lists the specs in `Mockups/{Name}/Specs/`)
  - "From screen catalog" (AC19 — run `node .claude/scripts/shared/lib/mockup-set-deprecation.js screens` (reads `Mockups/screen-catalog.json` via `loadCatalog` from `.claude/scripts/shared/lib/screen-catalog.js`; omits deprecated sets' screens). `ok: false` → report its `error` and return to Q4; otherwise list its `screens` for selection; bypass screens already seeded via `/catalog-screens`. None to list → report `"The screen catalog has no screen in a current set."` and return to Q4)
  - "From reference image" (AC20 — screenshot/external mockup path, validated via `validateScreenshotFile` from `.claude/scripts/shared/lib/screenshot-input.js`; multimodal Read extracts the target visual)
- Group "Generate fresh":
  - "From source code discovery"
  - "Describe screens manually"
  - "From issue #NN description" (only shown when `#NN` provided)
**Q4a** (if "From existing screen specs"): **Which specs should be used?** Use `AskUserQuestion` with `multiSelect: true` listing specs in `Mockups/{Name}/Specs/`, paged as Q6 states (specs for files, Q4a for Q6). No specs in `Mockups/{Name}/Specs/` → Q4a is not asked: report `"Mockups/{Name}/Specs/ has no screen specs."` and return to Q4.
**Q4b** (if "From source code discovery"): **Which directory should be scanned?** Use `AskUserQuestion` free text. Default full project scan.
**Q5** (per screen): **Review mockup for {Screen}?** Present the generated mockup (ASCII preview or diagram description). Use `AskUserQuestion`:
- "Looks good, save it"
- "Make adjustments" → follow-up conversation
- "Skip this screen"
**Q6** ("Modify existing" flow): **Which mockups should be modified?** Use `AskUserQuestion` with `multiSelect: true` listing mockup files in the set (e.g., `Screens/{name}-mockup.html`, `AsciiScreens/{name}-mockup.md`). Over 4 files (`AskUserQuestion` accepts at most 4 options) → page them alphabetically, **3** per page plus "More files…" (the last page's returns to the first); selections are kept across pages: an answer with "More files…" records its picks and shows the next page, one without it ends Q6 with every file picked so far. Every file on exactly one page. Exactly one file → Q6 is not asked; that file is selected.
**Modify existing flow** (Q1 = "Modify existing mockups"):
1. **Q1** — chosen (or pre-selected for a bug referencing a screen, and confirmed).
2. **Q2** — set selection, existing sets only: no "Create a new mockup set" (a new set holds nothing to modify), Q2a never runs. Exactly one existing set → Q2 is not asked (`AskUserQuestion` needs 2+ options): select it and report `"Using mockup set: {Name}"`. No current set (every set deprecated) → report `"Every mockup set is deprecated."` and return to Q1.
3. **Q6** — mockups to modify. Set holds no mockup files → report `"Mockups/{Name}/ has no mockups to modify."` and return to Q1.
4. **Change gathering** — per mockup selected in Q6, ask the changes conversationally; with `#NN`, propose changes from the issue body for the user to confirm or edit.
5. Q3 and Q4 are skipped: each mockup keeps its type (`Screens/*.html` → interactive HTML, `AsciiScreens/*.md` → ASCII) and its source is the existing file plus the changes. Not part of this flow, so skipping them is not an omission under the spec-literal rule.
6. Continue at Step 1e, then per selected screen Step 2 once (regenerate with the changes) and Q5 — HTML and ASCII both selected → one run, kind `both`, never two (both would write its spec). Step 3 writes it, its collision prompt pre-selecting "Overwrite existing mockup" with the other options still listed; with the Agent tool that prompt runs before the spawn, and Step 2 spawns the generator with `"mode": "update"` and the gathered changes as `changes`. Steps 4–10 run as in Create-new.
**Without `#NN`:** no pre-populated answers; start at Q1 (or skip it if no existing mockups).
**Per-screen progress:** after Q4 resolves the screen list (Modify existing flow: after Q6, one per selected mockup), create one task per screen. Post-compaction: re-read spec, check `Mockups/{Name}/` for partial files, resume from first unwritten screen.
### Step 1e: Load Design Tokens
`/mockups` always works from a design system (#4420) — never from built-in defaults while one is missing. Decide first, then load the palette:
```javascript
const { decideMockupTokens, writeInlineDesignSystem, createDesignSystemFromImage, findPendingMockups, pendingRegeneration, getMockupPalette } = require('.claude/scripts/shared/lib/dtcg-token-reader');
const { paletteToCSS } = require('.claude/scripts/shared/mockup-token-styles');
const decision = decideMockupTokens(projectRoot, { fromImage, noDesignSystem }); // --from-image path or null; true under --no-design-system
```
Branch on `decision.action`:
- **`'skip'`** — `--no-design-system`: nothing created or read, even with a token file; the palette load passes `noDesignSystem` — built-in fallbacks.
- **`'apply'`** — `Design-System/idpf-design.tokens.json` exists and is valid.
- **`'stop'`** — the token file fails to parse or DTCG validation. Write nothing (mockup, catalog entry, tokens); never fall back to defaults. Report `decision.message`, each `decision.errors` entry (`{path}: {message}`), and `Run /design-system to repair Design-System/idpf-design.tokens.json, then run /mockups again.` → **STOP**.
- **`'create'`** — no token file. Create it inline before any mockup, by `decision.source`:
  - **`'init'`:** run `/design-system --init`'s Step 3 walkthrough inline (categories from `.claude/metadata/design-system-init-categories.json`, same `AskUserQuestion` options); build with `buildTokens` (`.claude/scripts/shared/lib/dtcg-init-builder.js`); write with `writeInlineDesignSystem(projectRoot, tokens)`.
  - **`'from-image'`:** the `/design-system --from-screenshot` path: validate with `validateScreenshotFile` (`.claude/scripts/shared/lib/screenshot-input.js`), Read the image for token candidates (color, typography, spacing, gradient), present them, `AskUserQuestion`: accept all, reject all or a subset; `createDesignSystemFromImage(projectRoot, candidates, choice)` applies it with `applyCandidateSelection` (`.claude/scripts/shared/lib/screenshot-token-candidates.js`) and writes only accepted candidates. None accepted (`applied: 0`) → nothing written; report `No token candidates were accepted.` and run `'init'` instead.
  Both writers validate DTCG first: `written: false` (validation, a file that appeared meanwhile, or a filesystem error; never thrown) writes nothing — report `errors` → **STOP**. After a write, `decideMockupTokens` again returns `'apply'`.
  **Pending mockups** (after an inline creation only; `/design-system` Step 8's yes / no / select). `loadCatalog` (`.claude/scripts/shared/lib/screen-catalog.js`; no catalog → skip silently). `regenerableScreens(projectRoot, catalog)` from `.claude/scripts/shared/lib/mockup-set-deprecation.js` returns `{ catalog: current, targets }`: `current` omits deprecated sets' screens and feeds both pending functions; upsert and save the full `catalog`, never `current`. `findPendingMockups(current)` lists `designTokens: 'pending'` screens (none → skip silently). Otherwise list them and use `AskUserQuestion` — "Regenerate these {N} mockups with the new design tokens?": **Yes** all; **No** none, entries stay `pending`; **Select** choose (`multiSelect: true`, paged as Q6). `pendingRegeneration(current, choice)` (`{ decision: 'yes' | 'no' | 'select', selected }`) returns `regenerate` (empty on **No**). After this run's screens, run Steps 2 (tokens applied), 3 (pre-select "Overwrite existing mockup") and 4 for each; the upsert records `designTokens: 'applied'`. Each screen's set and kind come from `targets[screen]`, one run per entry (empty list: those of its mockup files in a current set), never a file in a deprecated set. With the Agent tool, Step 2 spawns `idpf-mockup-generator` for each with `"mode": "update"` and no `changes` or `elements`, so only the styling moves to the new tokens.
Then load the palette:
```javascript
const palette = getMockupPalette(projectRoot, { noDesignSystem: decision.action === 'skip' });
const cssVars = paletteToCSS(palette);
```
- **Custom property names:** `paletteToCSS()` emits `--color-*`, `--font-*`, `--spacing-*`, `--gradient-*`, mapping every token-path character outside `[A-Za-z0-9_-]` to `-` (a dotted name is invalid CSS and dropped by the browser). Reference the mapped name: `semantic.background` → `var(--color-semantic-background)`, `primary.50` → `var(--color-primary-50)`, `fontSize.xs` → `var(--spacing-fontSize-xs)`. When two paths map to one name (`a.b`, `a-b`), the first is kept and a warning names both.
Record from the final decision: `tokenStatus = decision.tokenStatus` (`'Design-System/idpf-design.tokens.json (applied)'` or `'skipped (--no-design-system)'`) for Step 7, and `designTokens = decision.designTokens` (`'applied'` or `'skipped'`) for the Step 4 upsert.
### Step 2: Generate Mockup
From the screen's elements (spec, source discovery, manual description, or issue), create a visual representation.
**One generator per screen.** Step 2 spawns `idpf-mockup-generator` once per screen (role: `Reference/Agent-Architecture.md`): it writes the screen's mockup and spec, replying with the files written. The main session keeps the questions, the Step 3 prompt, Step 1e, catalog upsert, navigation, AC file, README, writeback and report.
1. **Plan:** `node .claude/scripts/shared/lib/mockup-brief.js plan --screens <names>` (comma-separated); spawn its `batches` in turn, each in parallel in one message (max 4). **No Agent tool:** `plan --screens <names> --no-agent`, generate inline in the formats below via Step 3; print its `notice` once per run, never per screen.
2. **Collision first:** Step 3's check runs before each spawn, once per screen (never per file); its answer sets the mode.
3. **Brief:** write the input to `.tmp-mockup-in-<suffix>.json` (suffix from `node -e "console.log(require('crypto').randomBytes(4).toString('hex'))"`):
   ```json
   { "set": "{Name}", "screen": "{Screen-Name}", "kind": "html", "mode": "create", "elements": ["..."], "issue": 42, "noDesignSystem": false }
   ```
   `kind` `html`/`ascii`/`both` (Q3); an update carries `changes`. `node .claude/scripts/shared/lib/mockup-brief.js brief --input <file> --snapshot .tmp-mockup-snap-<suffix>.json` (one per screen, reused by its every brief; records the targets before each spawn, keeping the first) loads the Step 1e palette, derives targets, returns `request` and `targets`; `ok: false` → report `error`, screen not generated. Spawn the Agent tool with the request's `description`, `subagent_type` and `prompt`, plus its `model` and `effort` when present (the project's `framework-config.json` `agents` override); on `Agent type 'idpf-mockup-generator' not found` follow its `onNotFound`. Print `specialistNotice`, when not null, once per run.
4. **Check the reply:** write it to `.tmp-mockup-reply-<suffix>.json`, run `node .claude/scripts/shared/lib/mockup-brief.js check-result --input <in> --file <reply> --snapshot <snap>`. `ok: true` → written: Q5 shows the reply's `preview`, Step 4 records check-result's `tokenDependencies` (token-tree paths, e.g. `color.primary`, `fontFamily.sans`). `ok: false` → report its `problems` (or `error`, when the reply is not JSON); not recorded, never reported as written; undo it: `mockup-brief.js undo --input <in> --snapshot <snap>` returns each target to its state before the first spawn (uncommitted edits kept; a create can be retried); report its `left`. Remove both scratch files; the snapshot once the screen is recorded, skipped or left failed (none left at run end).
5. **Q5:** "Make adjustments" re-spawns with `"mode": "update"` and the adjustments as `changes`, without `basedOn` (a saved copy is its own screen). "Skip this screen" records nothing and runs `mockup-brief.js undo` with the screen's snapshot.
The generator writes these formats; inline, the main session does.
**ASCII/text mockup** (`Mockups/{Name}/AsciiScreens/{Screen-Name}-mockup.md`):
```markdown
# Mockup: {Screen Name}

**Screen Spec:** Mockups/{Name}/Specs/{Screen-Name}.md
**Created:** {YYYY-MM-DD}

---

## Layout

{ASCII/Unicode box drawing of the screen layout}

Example:
+------------------------------------------+
|              Login Screen                 |
+------------------------------------------+
|  Username:  [____________________]        |
|  Password:  [____________________]        |
|  [x] Remember me                         |
|         [ Login ]   [ Cancel ]            |
|  Forgot password?                         |
+------------------------------------------+

## Element Placement Notes

| Element | Position | Size/Span | Notes |
|---------|----------|-----------|-------|
| username | Row 1 | Full width | Auto-focus on load |
| login | Row 4, Left | Button | Primary action |

---

*Mockup created {YYYY-MM-DD} by /mockups*
```
**Interactive HTML mockup** (`Mockups/{Name}/Screens/{Screen-Name}-mockup.html`): self-contained HTML, Tailwind CSS via CDN:
1. **Header badge:** fixed mockup label with issue reference (`MOCKUP — Issue #NN`)
2. **Visual states:** all relevant states — before/after, collapsed/expanded, state variations (current/outdated, enabled/disabled, loading/loaded); label each with a colored chip (State 1, State 2, …)
3. **Interactive elements:** `onclick` demo behavior where helpful
4. **Implementation notes:** bottom `<div>` with component names and file paths to modify, line references, CSS/class cleanup for removed elements, test selector impact (`data-testid` changes breaking tests), post-success behavior
5. **Fonts:** `palette.fonts.sans` for UI text, `palette.fonts.mono` for code; either unset (a design system with no `fontFamily`) → `Plus Jakarta Sans` and `JetBrains Mono`
```html
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<title>{Screen Name} Mockup (#NN)</title>
<script src="https://cdn.tailwindcss.com"></script>
<style>
{cssVars from paletteToCSS() — e.g.:
:root {
  --color-primary: #3b82f6;
  --color-background: #ffffff;
  --color-text: #111827;
  --font-sans: Inter, sans-serif;
  --spacing-md: 16px;
}}
</style>
</head>
<body class="min-h-screen flex flex-col items-center gap-8 py-8" style="background: var(--color-background, #f8fafc); color: var(--color-text, #111827); font-family: var(--font-sans, system-ui)">
<!-- Mockup badge -->
<div class="fixed top-2 right-3 z-50 text-xs font-bold uppercase tracking-wider px-2.5 py-1 rounded"
     style="background:rgba(220,38,38,0.1);border:1px solid rgba(220,38,38,0.3);color:#dc2626;">
  MOCKUP — Issue #NN
</div>
<!-- State 1: {Description} -->
<div>
  <div class="flex items-center gap-2 mb-2">
    <span class="text-xs font-bold uppercase tracking-wider px-2 py-0.5 rounded bg-emerald-50 text-emerald-700 border border-emerald-200">State 1</span>
    <span class="text-xs text-slate-400">{state description}</span>
  </div>
  <!-- UI content here -->
</div>
<!-- Implementation Notes -->
<div class="bg-slate-50 rounded-lg border border-slate-200 p-4 text-sm text-slate-500 space-y-2">
  <p class="font-semibold text-slate-600">Implementation Notes — Issue #NN</p>
  <ul class="list-disc pl-4 space-y-1.5">
    <li><strong>{Change}:</strong> {specific guidance with file paths and line references}</li>
    <li><strong>Test selectors:</strong> {impact on data-testid attributes}</li>
  </ul>
</div>
</body>
</html>
```
### Step 3: Collision Protection and Write
**Before writing each file**, check whether it exists. **Exists:** Use `AskUserQuestion`: "Overwrite existing mockup" / "Save with alternative name" (suggest `{Screen-Name}-v2-mockup.md` or similar) / "Skip this mockup". **Absent:** write directly.
**With the Agent tool** the check precedes the spawn (Step 2), asked **once per screen**: one `AskUserQuestion` naming every existing mockup target, its answer governing the whole screen (a `both` screen never gets two disagreeing answers; "Skip this mockup" skips the screen, its other mockup and spec included): "Overwrite existing mockup" spawns `idpf-mockup-generator` with `"mode": "update"` and the new Q4 elements as `elements` (replaces the content); "Save with alternative name" spawns it with `"mode": "create"` at `{Screen-Name}-v2` (Modify-existing: `"basedOn"` the original screen, the gathered changes as `changes`; Step 1e pending regeneration: `"basedOn"` the original, no `changes`); "Skip this mockup" spawns nothing.
Create missing directories: `Mockups/{Name}/`, `Mockups/{Name}/AsciiScreens/`, `Mockups/{Name}/Screens/`, `Mockups/{Name}/Specs/`, `Mockups/{Name}/AC/`.
### Step 4: Cross-Reference Updates
**Update screen spec** (if in `Mockups/{Name}/Specs/`; inline only — with the Agent tool the generator writes the spec and its `## Related Artifacts`): read `Mockups/{Name}/Specs/{Screen-Name}.md`, update its `## Related Artifacts` section with `- **Mockup:** \`Mockups/{Name}/AsciiScreens/{Screen-Name}-mockup.md\`` and/or `- **Mockup:** \`Mockups/{Name}/Screens/{Screen-Name}-mockup.html\``, write it. The mockup's `**Screen Spec:**` header field points back to the spec.
**Registry upsert (AC18, AC22):** after each mockup, thread the upsert return value through `saveCatalog` — `upsertScreen` is a **pure function** (returns a new catalog; does NOT mutate input). Discarding the return persists the pre-upsert catalog and silently drops the screen (#2380):
```js
catalog = upsertScreen(catalog, screenName, { status: 'active', kind, canonicalSpec, designTokens, tokenDependencies });
saveCatalog(catalog);
```
Both from `.claude/scripts/shared/lib/screen-catalog.js`. `designTokens` = the Step 1e value (`'applied'`, or `'skipped'` under `--no-design-system`); `tokenDependencies` = token keys consumed (empty when skipped; for Story 1.14 token-change propagation) — with the Agent tool, check-result's `tokenDependencies`.
**Navigation graph regeneration (AC40):** after upsert, regenerate `Mockups/NAVIGATION.md` via `renderNavigationMarkdown(catalog)` from `.claude/scripts/shared/lib/navigation-graph.js` — same Pages/Wizards/Unreachable sections as `/catalog-screens` (AC41).

<!-- USER-EXTENSION-START: post-mockup -->
<!-- USER-EXTENSION-END: post-mockup -->

### Step 4b: AC JSON Generation (if `#NN` provided)
1. Extract acceptance criteria with `mockup-ac-generator.js`:
   ```javascript
   const { extractAC, generateACFile, mergeACFile } = require('.claude/scripts/shared/mockup-ac-generator');
   ```
2. ACs = checkbox items under `**Acceptance Criteria:**`; none → infer from description and proposed solution
3. `generateACFile()` maps each criterion to the mockup file(s) demonstrating it
4. Write `Mockups/{Name}/AC/ac-{NN}.json`
**Re-run:** if the file exists, merge with `mergeACFile()` — preserves `verified` state and mappings, adds new criteria.
```json
{
  "issue": 42,
  "title": "Issue title",
  "generated": "YYYY-MM-DD",
  "criteria": [
    { "id": "AC-1", "description": "Criterion text", "mockups": ["Screens/Login-mockup.html"], "verified": false }
  ]
}
```
**No `#NN`:** skip entirely — no AC file.
### Step 5: README.md Auto-Generation
After creating or modifying mockups, generate/update `Mockups/{Name}/README.md`:
```markdown
# Mockup Set: {Name}

**Last Updated:** {YYYY-MM-DD}

## Contents

### Specs
- `Specs/{Screen-Name-1}.md`

### Screens (Interactive)
- `Screens/{Screen-Name-1}-mockup.html`

### ASCII Screens
- `AsciiScreens/{Screen-Name-1}-mockup.md`

### Acceptance Criteria
- `AC/ac-{NN}.json` — Issue #{NN}

---

*Auto-generated by /mockups*
```
List all files per subdirectory; omit empty sections (including Acceptance Criteria with no AC files).
### Step 6: Issue Writeback (if applicable)
**Trigger:** `#NN` supplied AND at least one mockup artifact written this invocation. The only skip condition is "no `#NN`".
**Unconditional on discovery path:** runs **regardless of which discovery path** produced the artifacts. Do not gate on Q1–Q6 having executed, any specific answer, or the sourcing option. Every bypass still triggers writeback when `#NN` is present: `--from-image <path>` (bypasses Q4); Q4 "From source code discovery" (no Q4a), "From issue #NN description", "From screen catalog" / "From reference image"; Step 1c pre-selected pipeline paths (auto-matched specs, path-analysis generation); Step 1b-ii ASCII-only conversion; any future Step 1 bypass — the contract is "artifact written + `#NN` supplied → writeback runs".
`tests/commands/mockups-writeback-unconditional.test.js` (#2417 AC5) guards this; do not relocate or demote Step 6 below `### Step 6` heading depth.
**Proposal:** read the proposal document; append or update a `## Mockups` section of file references (`` - `Mockups/{Name}/AsciiScreens/{Screen-Name-1}-mockup.md` ``, `` - `Mockups/{Name}/Screens/{Screen-Name-1}-mockup.html` ``). Invalid/deleted proposal path → warn, skip writeback, mockup still created.
**Enhancement or Bug:** update via `gh pmu view #NN --body-stdout` / `gh pmu edit #NN -F`; append or update `## Mockups` in the same format, replacing an existing section's contents.
**No `#NN` provided:** skip writeback.
### Step 7: Report
Report `Mockup complete.` with: mockup set (`Mockups/{Name}/`), screens, created/modified files, AC file (`Mockups/{Name}/AC/ac-{NN}.json` created/merged, or skipped — no issue reference), tokens (`tokenStatus`), README (`Mockups/{Name}/README.md` updated), cross-references (updated | no spec exists), `View: Open this project in Praxis Hub Manager to view Mockups/.` and `Related: /catalog-screens to create or update screen specs.`
### Step 8: Satisfaction Check and Commit Offer
If any files were created or modified:
**Step 8a: Satisfaction Check** — Use `AskUserQuestion`:
- Question: "Are the mockups satisfactory?"
- Options: **Yes, looks good** — proceed to commit offer; **No, make changes** — return to revisions; **No, discard** — skip commit, leave files for manual cleanup
**"No, make changes":** ask adjustments, revise, return to Step 8a. **"No, discard":** report "Mockups left uncommitted." → **STOP**.
**Step 8b: Commit Offer** — only after satisfaction. Use `AskUserQuestion`:
- Question: "Stage and commit mockup changes?"
- **Yes:** Stage and commit all mockup artifacts
- **No:** Skip — do not stage/commit.
**If Yes:**
```bash
git add Mockups/{Name}/
git commit -m "Refs #NN -- Add/update mockups for {Name}"
```
With issue context always use `Refs #NN` — mockup creation does not close issues. Without: `"Add/update mockups for {Name}"`. **If No:** do not stage or commit.
### Step 9: Cleanup and STOP
Two parts, in order. The prune is **part of** this step, and this step is **numbered** and final — `One task per numbered step` covers it, so an unpruned list surfaces as an unfinished task. The halt is part (2) and nowhere earlier: in Step 8's title it stopped readers before the prune (#2641).
**(1) Prune the task list** (unconditional — every path, including early exits where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/mockups` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (e.g., TODOs the user added by hand).
**(2) STOP.** Do not proceed without user instruction.
## Error Handling
| Situation | Response |
|-----------|----------|
| No argument and no existing mockups | Skip Q1, default to "Create new mockups" |
| `#NN` issue not found | "Issue #NN not found" → continue without issue context |
| Source discovery fails (no spec, no source) | Suggest "Describe screens manually" or "Run /catalog-screens first" |
| `Mockups/` missing | Create directory structure automatically |
| File collision on write | Ask user: overwrite, alternative name, or skip |
| Spec cross-reference update fails | Warn, continue (mockup still created) |
| Proposal writeback path invalid | Warn, skip writeback, mockup still created |
| `Design-System/idpf-design.tokens.json` does not parse or fails DTCG validation | Report it and `/design-system` as the repair → STOP; nothing written, no defaults. |
| Schema file missing | "Shared schema not found at .claude/metadata/screen-spec-schema.json" → STOP |
| A flag listed under **Removed flags** is passed | "{flag} was removed. Open this project in Praxis Hub Manager to view Mockups/." → STOP. Never discarded silently. |

**End of /mockups Command**
