---
version: "v0.133.0"
description: Discover and catalog screen elements from source code, using the IDPF framework.
argument-hint: "[#NN] [--from-screenshot <path> | --from-screenshots <dir>] [--help]"
copyright: "Rubrical Works (c) 2026"
---

<!-- EXTENSIBLE -->
# /catalog-screens
Catalogs UI screen elements from source into per-screen specs. Fully interactive — asks what is needed using `AskUserQuestion`. All element fields come from the shared schema `.claude/metadata/screen-spec-schema.json`.
**Extension Points:** See `.claude/metadata/extension-points.json` or run `/extensions --list --command catalog-screens`
**Prerequisites:** UI source code (React, Electron, Vue, vanilla HTML, or React Native); schema `.claude/metadata/screen-spec-schema.json`
## Arguments
| Argument | Required | Description |
|----------|----------|-------------|
| `#NN` | No | Enhancement, bug, or proposal issue: context plus spec-reference writeback. |
| `--from-screenshot <path>` | No | AC11 — extract one spec from a screenshot. Validated by `validateScreenshotFile` (`.claude/scripts/shared/lib/screenshot-input.js`; NFR-3 mime allowlist png/jpeg/webp). |
| `--from-screenshots <dir>` | No | AC12 — bulk-extract; each file validated by `validateScreenshotFile`, non-images skipped with warning. |
| `--help` | No | Open this command's docs page. Takes precedence over every other argument and performs no action. |

**`--help` takes precedence over every other argument and performs no action:** run `node .claude/scripts/shared/command-help.js catalog-screens`, report its output, and STOP.

**Removed flags (#4253):** `--showcase` and `--apply-decisions` were removed with the Living Style Guide showcase; this command starts no server. When one is passed, never drop it and carry on: report `{flag} was removed. Open this project in Praxis Hub Manager to view Mockups/.` for each one, then STOP: create no task list and run no step.
Former arguments (screen names, `--scope`, `--update`) are now part of the interactive flow.
## Execution Instructions
**REQUIRED:** Before executing:
1. **Create Task List:** Parse workflow steps, use `TaskCreate` to create tasks
2. **Include Extensions:** Add task for each non-empty `USER-EXTENSION` block
3. **Track Progress:** Mark tasks `in_progress` → `completed` as you work
4. **Post-Compaction:** Re-read spec and call `TaskList` to resume from first incomplete task
## Workflow

<!-- USER-EXTENSION-START: pre-catalog -->
<!-- USER-EXTENSION-END: pre-catalog -->

### Step 1: Discovery and Interactive Setup
**Step 1a: Load Shared Schema and Issue Context** — read `.claude/metadata/screen-spec-schema.json`; it is the source of truth for element fields — do not define fields inline.
**If `#NN` provided:**
1. Read the issue:
```bash
gh issue view #NN --json body,title,labels
```
2. Extract issue type (labels) and screen/feature names; hold for Q2 and Step 7 writeback
**Step 1b: Discover Existing Content** — before any question, run `node .claude/scripts/shared/lib/mockup-set-deprecation.js list` (`ok: false` → report its `error` and STOP) and list the current sets it returns (`deprecated: false`) — never a deprecated set or `Mockups/Deprecated/` — and each one's `Specs/` (last-updated dates, element counts) to shape questions and options. A deprecated set is not current: Q1's condition and Q2 leave it out.
**Step 1c: Interactive Question Flow**
**Spec-literal option lists (#2383 design decision):** the lists below are the contract. Present each question with its options **verbatim**. Context may only **pre-select** a listed option — never substitute, omit (a question whose options are still valid), or invent options. Keep the full list visible so the user can override. Rationale: `Construction/Design-Decisions/2026-04-19-mockups-catalog-screens-spec-literal-questions.md`.
#### Step 1c-i: Mode Selection (Q1–Q3)
**Q1: What would you like to do?** Use `AskUserQuestion`:
- "Create new screen specs" (replaces bare `/catalog-screens`)
- "Update existing screen specs" (replaces `--update`)
- "Re-scan source for changes" (replaces `--update` with diff)
- "Initialize full screen catalog" (brownfield — `node .claude/scripts/shared/lib/bulk-discover-screens.js` seeds `Mockups/screen-catalog.json`, writes a `placeholder: true` spec per screen at `Mockups/Catalog/Specs/{Name}.json` (never overwriting) so every `canonicalSpec` resolves and Step 6 validation passes, then renders `Mockups/NAVIGATION.md` via `navigation-graph.js`. Refs #2340, #3089)
No existing specs in any current set's `Specs/` → skip Q1, default "Create new screen specs".
**Q2: Which mockup set should these specs belong to?** Use `AskUserQuestion`:
- Each current `Mockups/{Name}/` set as an option (deprecated sets are left out, Step 1b) — **directory name verbatim**. Do NOT annotate with type, element count, or metadata; set names only.
- "Create a new mockup set"
- No current set → Q2 is not asked (`AskUserQuestion` needs at least 2 options); continue at Q2a.
**Q2a** (if "Create a new mockup set"): ask the name via `AskUserQuestion` free text. Creates `Mockups/{Name}/Specs/`. `Deprecated` and the name of a marked set are refused, in any letter case: report why (`Mockups/Deprecated/` holds retired sets; a marked set is deprecated) and ask Q2a again.
**Q3: How should screens be discovered?**
**Always ask in the Create-new flow — full option set verbatim.** Do NOT substitute (e.g., "Re-scan {screenName}" for "Scan source code automatically") or drop options; only pre-select. Every discovery path must remain reachable.
Use `AskUserQuestion`:
- "Scan source code automatically" (replaces default discovery behavior)
- "Scan a specific directory" (replaces `--scope <path>`)
- "Enter screen details manually" (replaces manual catalog mode)
- "From screenshot(s)" (AC13 — `validateScreenshotFile` / `validateScreenshotDir` from `.claude/scripts/shared/lib/screenshot-input.js`, then multimodal Read extracts spec(s) from the validated image(s))
- "From existing mockup files" (AC14 — reads existing `Mockups/{Name}/Screen.html` or `.svg` outputs and extracts spec structure)
Create-new flow only; "Update existing" or "Re-scan" skip to Q6 (a spec-documented conditional, not a reshape).
**Q3a** (if "Scan a specific directory"): ask the path via `AskUserQuestion` free text; validate existence. Missing → report `Directory not found: {path}` with `Did you mean one of these?` and similar paths → re-ask Q3a.
#### Step 1c-ii: Screen Selection and Review (Q4–Q6)
**Q4** (after automated scan): **Which screens should be cataloged?** Use `AskUserQuestion` with `multiSelect: true`:
- Discovered screens with element counts (e.g., "Login — 5 elements (2 inputs, 2 buttons, 1 link)")
- "All of the above"
(Replaces named screen arguments like `/catalog-screens Login Dashboard`)
**Q5** (per screen, after extraction): **Review elements for {Screen}?** Present elements with known/unknown fields. Use `AskUserQuestion`:
- "Looks good, save as-is"
- "I'd like to add or correct details"
- "Skip this screen"
"add or correct" → prompt per element for missing schema fields.
**Q6** ("Update existing" or "Re-scan"): **Which specs should be updated?** Use `AskUserQuestion` with `multiSelect: true`:
- Specs in the set's `Specs/` with last-updated dates (e.g., "{Screen-Name}.md — last updated {date}")
- "All specs in this set"
### Step 2: Framework Detection
Scan source to identify the UI framework(s).
#### Detection Strategies
| Framework | Detection Signals | Discovery Approach |
|-----------|-------------------|--------------------|
| React / Next.js | `.jsx`/`.tsx` files, React imports, JSX syntax, form libraries (Formik, React Hook Form) | Parse JSX components for props, form elements, event handlers; traverse component hierarchy for nested screens |
| Electron | `BrowserWindow` usage, electron main process, IPC-bound forms | Identify BrowserWindow views, parse IPC channel bindings, extract form elements from renderer process HTML/JSX |
| Vue | `.vue` files, single-file components, `<template>` blocks | Parse `<template>` blocks for form elements, extract `v-model` bindings, `v-if`/`v-show` conditions |
| Vanilla HTML | `.html` files with `<form>`, `<input>`, `<select>` elements | Parse HTML form elements, extract `name`, `type`, `required`, `pattern` attributes directly |
| React Native | React Native imports, `NavigationContainer`, screen components | Identify screen components via navigation structure, extract `TextInput`, `Picker`, `Switch` elements |
| Mockup files | `.md`/`.txt` with ASCII art (box-drawing chars, `[ ]` inputs), `.html` with Tailwind/CSS and form elements | Parse ASCII art for labeled elements (text inputs `[___]`, buttons `[ Label ]`, checkboxes `[x]`, dropdowns); parse HTML for `<input>`, `<button>`, `<select>`, `<form>` and interactive components |

**Consistent output:** schema fields regardless of framework; `framework` metadata records the strategy (`mockup-ascii`/`mockup-html` for mockups).
**Conditionally rendered elements** (`v-if`, ternary JSX, feature flags) must populate `conditionalRender`.
**Deeply nested components:** traverse 10+ levels; flatten into one element table with the parent component in `componentRef`.
**Abstraction-layer tracing (CRITICAL):** when a component delegates rendering (e.g., a Svelte bridge calling vanilla `addEditOps()`), follow the chain to the DOM-producing code and classify by the implementation, not the wrapper API (3 bridge methods may render one 12-option `<select>` — the element). On disagreement trust the implementation. Delegation source → `componentRef`; library wrapper → `libraryComponent`.
**Circular element dependencies:** A↔B → document both with a `(circular)` warning in `dependencies`. Do not fail — report the cycle and continue.
#### Framework Edge Cases
**No UI framework detected:** before stopping, check for mockup files:
```bash
# ASCII mockups (box-drawing characters)
find $SCAN_DIR -maxdepth 2 \( -name "*.md" -o -name "*.txt" \) -exec grep -l '[+|┌┐└┘├┤─│\[___\]]' {} \;
# HTML mockups (form elements or Tailwind)
find $SCAN_DIR -maxdepth 2 -name "*.html" -exec grep -l 'tailwindcss\|<form\|<input\|<button\|<select' {} \;
```
**Mockup files found:** Use `AskUserQuestion`: "This directory contains mockup files. Extract screen specs from mockups?" — options "Yes, extract from mockups", "No, enter manually", "Cancel". Yes → mockup discovery strategy (ASCII art labeled elements, HTML form elements).
**None found:** report `No recognized UI framework found in project source.` suggesting "Scan a specific directory", verifying UI code exists, or "Enter screen details manually" → **STOP**
**Multiple frameworks:** apply all relevant strategies; report `"Detected frameworks: {list}"`.
**Unparseable source** (binary, minified, unsupported language): report `Cannot parse source files in {path} — falling back to manual catalog mode.` → **Manual Catalog Mode** (Step 3b).
### Step 3: Screen Discovery
**Step 3a: Automated Discovery** — per discovered screen, extract:
- Screen name (component name, route, or file name)
- All interactive elements (inputs, buttons, selects, checkboxes, etc.)
- Every schema field determinable from source — core: type, label, default values, validation, dependencies; convention: `dataTestId`, `ariaLabel`, `ariaRole`, `cssSelector`, `placeholder`, `autocomplete`, `eventHandlers`, `stateBinding`, `conditionalRender`, `componentRef`, `libraryComponent`
- Screen metadata: `libraries` (component/CSS/form/animation/icon)
**Delegation chain verification:** for bridges, imperative rendering or vanilla JS called from components, read the delegated implementation before classifying: which DOM elements are created (`<select>`, `<input>`, `<button>`), how many distinct interactive ones, and whether conditional (e.g., button only for image shapes).
Present screens via Q4.
**Screen not found:** report `Screen "{name}" not found in source.` with `Did you mean one of these?` fuzzy suggestions (name and path).
**CLI-only or API-only project:** report `No screens found in project source.` / `This appears to be a CLI-only or API-only project.`, suggest "Scan a specific directory" → **STOP**
**Step 3b: Manual Catalog Mode (Fallback)** — discovery failed or Q3 "Enter screen details manually": ask the screen name, then per element all schema fields (core required, convention optional); build the spec.
Use `AskUserQuestion` for each element to gather field values.

<!-- USER-EXTENSION-START: post-discovery -->
<!-- USER-EXTENSION-END: post-discovery -->

### Step 4: Element Specification and Enrichment
Build each confirmed screen's per-element spec from `.claude/metadata/screen-spec-schema.json`. **Discovery fills what it can**; present via Q5, marking each field `(from source)`/`(from validation)` or `(unknown — please specify)`. Use `AskUserQuestion` to let the user enrich fields the agent couldn't determine.
### Step 5: Incremental Update (Q1 "Update" or "Re-scan" flow)
1. **Read existing specs** from `Mockups/{Name}/Specs/` (Q2 set, Q6 filter)
2. **Re-scan source** for current elements
3. **Diff** against the spec:
   - **New elements:** report, append
   - **Removed elements:** mark `(source removed)`, preserve all user-enriched data, flag for review
   - **Changed elements:** report, preserve user-enriched fields (defaults, validation, notes, populated convention fields)
   - **Orphaned specs:** screen renamed in source — detect via fuzzy matching (similar element sets, file path patterns), suggest rename via `AskUserQuestion`
   - **Deleted source components:** mark all elements `(source removed)`, preserve user data, flag `"Source component deleted — spec preserved for review"`
4. **Present changes** for confirmation before writing
5. **Registry drift report (AC9):** print `formatDriftReport(detectDrift(catalog, sourceFiles))` (`.claude/scripts/shared/lib/screen-catalog.js`) before writing
6. **Registry validation (AC44):** run `node .claude/scripts/shared/validate-screen-catalog.js` and print the result. Report-only — warnings and errors do not halt the re-scan.
**Conflict resolution:** re-read the spec file before writing in case the user edited it. **Never silently overwrite user-enriched data.**
### Step 6: Write Screen Specs
#### Step 6a: Collision Protection
- **File exists:** Use `AskUserQuestion`: "Overwrite existing spec" / "Save with alternative name" (suggest `{Screen-Name}-v2.md` or similar) / "Skip this screen"
- **Absent:** write directly
Create `Mockups/{Name}/Specs/` (and parents) if missing. One file per screen: `Mockups/{Name}/Specs/{Screen-Name}.md`
**Registry upsert (AC8):** after each spec, thread the upsert return value through `saveCatalog` — `upsertScreen` is a **pure function** (returns a new catalog; does NOT mutate input). Discarding the return persists the pre-upsert catalog and silently drops the screen (#2380):
```js
catalog = upsertScreen(catalog, screenName, { status: 'active', kind, canonicalSpec, source, route });
saveCatalog(catalog);
```
Both from `.claude/scripts/shared/lib/screen-catalog.js`. `Mockups/screen-catalog.json` must reflect the screen after `saveCatalog` returns; helper failure halts spec creation (atomic).
**Navigation graph regeneration (AC40):** after Step 6, write `renderNavigationMarkdown(catalog)` (`.claude/scripts/shared/lib/navigation-graph.js`) to `Mockups/NAVIGATION.md` — Pages, Wizards (with steps), Unreachable (AC41); 200+ screens paginate per NFR-4 (50).
#### Step 6b: Screen Spec Format
```markdown
# Screen: {Screen Name}

**Source:** {source file path}
**Framework:** {detected framework}
**Route:** {route/URL pattern, if applicable}
**Last Updated:** {YYYY-MM-DD}
**Elements:** {count}
**Parent Screen:** {parent screen name, or "none"}
**Authentication:** {none|required|optional}
**Libraries:** {component: [...], css: [...], form: [...], animation: [...], icon: [...]}

---

## Elements

| Element ID | Type | Label | Default Value | Valid Input | Input Range | Required | Validation Message | Dependencies | Notes |
|------------|------|-------|---------------|-------------|-------------|----------|--------------------|--------------|-------|
| username | text-input | Username | (none) | Non-empty string | {"minLength":3,"maxLength":50} | Yes | "Username is required" | — | — |

### Convention Fields (per element, when discovered)

For each element with convention data, list below the table:

**username:**
- dataTestId: `username-input`
- ariaLabel: `Enter your username`
- cssSelector: `.login-form input[name="username"]`
- stateBinding: `formik.values.username`

---

## Related Artifacts

- **Mockup:** (none — run `/mockups` to create)

---

*Cataloged {YYYY-MM-DD} by /catalog-screens*
```

<!-- USER-EXTENSION-START: post-catalog -->
<!-- USER-EXTENSION-END: post-catalog -->

### Step 7: Issue Writeback (if applicable)
With `#NN`, write spec references back to the source.
**Proposal:** read the proposal document; append or update `## Screen Specs` with lines `` - `Mockups/{Name}/Specs/{Screen-Name}.md` — {element count} elements ``. Invalid/deleted proposal path → warn, skip writeback, spec still created.
**Enhancement or Bug:** append or update `## Screen Specs` in the same format, replacing an existing section's contents:
```bash
gh pmu view #NN --body-stdout > .tmp-#NN.md
# Update ## Screen Specs section
gh pmu edit #NN -F .tmp-#NN.md && rm .tmp-#NN.md
```
**No `#NN` provided:** skip writeback.
### Step 8: Report
Report `Screen Catalog complete.` with screens cataloged, total elements, output paths (`Mockups/{Name}/Specs/{names...}.md`), and `Next: Run /mockups to create visual mockups.`
### Step 9: Commit Offer
If any files were created or modified, use `AskUserQuestion`:
- Question: "Stage and commit catalog changes?"
- **Yes** — Stage and commit all screen spec artifacts
- **No** — Skip, leave changes uncommitted
**If Yes:**
```bash
git add Mockups/{Name}/Specs/
git commit -m "Refs #NN -- Catalog screen elements for {Name}"
```
With issue context use `Refs #NN` (cataloging does not close issues); without: `"Catalog screen elements for {Name}"`. **If No:** Do not stage or commit.
### Step 10: Closing Cleanup
The prune is **part of** this step, and this step is **numbered**, so an unpruned list surfaces as an unfinished task (#2641).
**Prune the task list** (unconditional — every path, including early exits where Phase 1 created tasks and later phases never ran):
1. `TaskList` — enumerate all tasks.
2. For every task owned by this `/catalog-screens` invocation, `TaskUpdate status=deleted`.
3. Do **not** delete tasks created outside this invocation (e.g., TODOs the user added by hand).
**STOP.** Do not proceed without user instruction.
## Error Handling
| Situation | Response |
|-----------|----------|
| No UI framework detected | Report failure with suggestions → STOP |
| Scan directory not found | Error with path suggestion → re-ask Q3a |
| Screen not found in source | Report with fuzzy suggestions → continue with others |
| CLI/API project, no screens | Report no screens found, suggest re-running → STOP |
| Unparseable source files | Fall back to manual catalog mode |
| No existing specs (Update flow) | Skip Q6, report "No specs found in this set" → redirect to Create flow |
| `#NN` issue not found | "Issue #NN not found" → continue without issue context |
| Writeback path invalid (proposal) | Warn, skip writeback, spec still created |
| Writeback update fails (enhancement/bug) | Warn, skip writeback, spec still created |
| `Mockups/{Name}/Specs/` missing | Create directory automatically |
| File collision on write | Ask user: overwrite, alternative name, or skip |
| Schema file missing | "Shared schema not found at .claude/metadata/screen-spec-schema.json" → STOP |
| A flag listed under **Removed flags** is passed | "{flag} was removed. Open this project in Praxis Hub Manager to view Mockups/." → STOP. Never discarded silently. |

**End of /catalog-screens Command**
