# Design Decision: config verify --fix Write Model and the config verify --json Contract
**Date:** 2026-12-05
**Status:** Accepted
**Context:** Issue #958 -- Add config verify --fix to add missing default field options (P3), with an offline advisory and --json output

## Decision
**Offline detection.** Plain `gh pmu config verify` runs `missingDefaultOptions` (`cmd/config.go`) on the local file. It reports each default Priority option (`create_if_missing` in `internal/defaults/defaults.yml`) that has no case-insensitive match in `fields.priority.values`, as a boxed stderr advisory naming `gh pmu config verify --fix`. When the cached Priority metadata has `kind: ISSUE_FIELD`, the advisory instead says the options are managed in organization settings. A missing option whose derived alias (`optionNameToAlias`, for example `p3`) already maps to another value, such as `"p3": "Low"`, is reported in a separate advisory that is not repairable: `--fix` never repoints an alias, so the remedy is to add an alias for the option to `fields.priority.values` by hand. It makes no API call and never changes the exit code, strict mode included, the same as the #917 Status advisory.

**The --fix write model.**
1. **Explicit only.** `--fix` is the only path that adds options. Plain `verify` stays read-only, offline and unauthenticated.
2. **Before the comparison.** `--fix` runs, as `--resolve-view` does, before the local file is read. The drift comparison, the checksum line and the advisory all see the repaired file.
3. **Add-only board repair.** `reconcilePriorityOptions` (`cmd/init.go`) is the result-returning core split out of `reconcileInitPriority`. It returns the options added, a skip with a reason code, or the API error. `reconcileInitPriority` is now a wrapper that prints init's existing warnings, so both init callers keep their warn-only behavior. Existing options are sent with their IDs, so items keep their values. The board field it reconciles is passed in: init passes `Priority`, the field it creates, and `--fix` passes `fields.priority.field` (falling back to `Priority`), the name the missing-default-option advisory reports against. Detection and repair therefore address the same field, and a config that maps Priority to a renamed board field is repaired rather than told `Nothing to fix` while the advisory keeps firing.
4. **Targeted config write.** After a change on the board, `--fix` re-fetches the fields, as init's refetch does. `refreshFieldConfig` then adds the missing aliases, derived with init's `optionNameToAlias` (for example `p3: P3`), and replaces the cached Priority metadata entry using `configFieldMetadata`, which carries init's field classification. It saves the Config it loaded and refreshes the checksum through `persistLoadedConfig`, the single write path that `--fix` and `--resolve-view` share. The file is rewritten only when an alias or the metadata actually differs, so a second run sends nothing, writes nothing and prints `Nothing to fix`. An option whose derived alias is already taken is not aliased and the existing alias is left as it is. It is reported as `Priority: skipped — alias "p3" already maps to "Low", so P3 was not aliased; add an alias for P3 to fields.priority.values by hand`, with a `skipped[]` entry of reason `alias-taken`, and the run exits 0. The run never prints `Nothing to fix` while a skip is reported, so `--fix` and the advisory agree about the gap.
5. **Drift until committed.** The rewritten file differs from HEAD, so the same run reports drift, and strict mode fails. The last line of the human report says `.gh-pmu.json changed: the repair must be committed`.
6. **Fail loud.** A missing client, a failed project or field fetch, a failed options update or a failed write returns an error, and the command exits non-zero. A field `--fix` cannot repair is reported as `Priority: skipped — <reason>`, leaves the config untouched and exits 0. Such a field is an org issue field, cached metadata, an unclassified field, a field that is not single-select, or one with invalid options.

**Upgrade hint.** When `refreshConfigVersionInDir` (`cmd/root.go`) stamps a new version and the offline check finds a repairable gap, it prints one stderr line naming `gh pmu config verify --fix`. It prints nothing when the version was already current, and nothing for an unrepairable gap: an org issue field, or an option whose derived alias is taken.

**The `config verify --json` contract** (consumed by idpf-praxis-dev):

```json
{
  "drifted": true,
  "criticalDrift": false,
  "criticalCheckSkipped": [],
  "strict": false,
  "advisories": [
    { "id": "missing-default-option", "field": "Priority", "missing": ["P3"],
      "repairable": true, "remedy": "gh pmu config verify --fix" }
  ],
  "fixed":   [ { "field": "Priority", "action": "added-option", "value": "P3" } ],
  "skipped": [ { "field": "Priority", "reason": "org-issue-field", "detail": "..." } ]
}
```

- stdout carries exactly one JSON object. The human report moves to stderr, beside the boxed alerts.
- `criticalDrift` is a boolean, true only when a critical-field check ran and found a differing field (`project.owner`, `project.number` or `repositories[0]`).
- `criticalCheckSkipped` (#1135) is always an array. It names each reference, `HEAD` or `origin/main` (the latter only under `--remote`), whose critical-field check could not run because the local or the reference config could not be parsed, and is empty when every attempted check ran. A reference git could not read is reported in the human report, as before, and is not listed. So `criticalDrift: false` means no difference was found, and only an empty `criticalCheckSkipped` means that every attempted check ran.
- `advisories` is always an array, possibly empty. For an org issue field, `repairable` is `false` and `remedy` is `manage the field's options in the organization settings`. For default options whose derived alias is taken, a separate advisory with the same `id` and `field` has `repairable: false` and the remedy `add an alias for <options> to fields.priority.values by hand (the derived alias is taken)`.
- `fixed` and `skipped` appear only under `--fix`, as arrays that may be empty. `fixed[].action` is `added-option`, `added-alias` (value `alias: Option`) or `refreshed-metadata`. `skipped[].reason` is `org-issue-field`, `cached-metadata`, `unclassified`, `not-single-select`, `invalid-options` or `alias-taken` (an option whose derived alias already maps to another value; the detail names the alias, its current value and the option).
- Exit codes match a run without `--json`: 1 only in strict mode, for drift or a non-empty `criticalCheckSkipped` (the error names each reference), and non-zero for a `--fix` failure. In strict mode the object is still written before the failure. A `--fix` API failure writes no object.

## Rationale
- **Detection from contents, not version.** `RefreshVersion` overwrites the stored version on the first command after an upgrade. That command is usually the IDPF startup hook's `config verify`, whose output is discarded on exit 0. A version-based trigger would therefore fire once, unseen. The content check fires on every run until the gap is repaired. The version stamp only adds a one-time hint.
- **Explicit write.** A verification that rewrites what it verifies is a surprise, and it would need network and auth for a command that otherwise needs neither. `--resolve-view` set this precedent.
- **Before the comparison.** Otherwise the run would compare the old file and report a state that no longer exists on disk.
- **A result-returning core rather than a second reconcile.** `planStatusReconcile`'s add-only mode already guarantees that option IDs are kept (#955). `--fix` needs the outcome to report `fixed[]` and `skipped[]` and to fail loud, and init needs it to warn. One core serves both.

## Alternatives Considered
- **Rewrite the config through `writeConfigWithMetadata`, as init does**: rejected. Init rebuilds the whole file and resets `defaults`, `triage` and every alias map from the board. A repair command must not discard a user's customizations. `--fix` reuses init's alias derivation and metadata conversion, and writes only the Priority alias map and its metadata entry.
- **Repoint or prune aliases to match the board**: rejected. An alias for a value not on the board may be deliberate. `--fix` is add-only on both the board and the config.
- **Treat a `--fix` API failure as a warning, as `--resolve-view` does**: rejected. The repair was requested explicitly. Exiting 0 after it failed would let the caller believe P3 exists.
- **Report the #917 Status advisory in `advisories[]` too**: deferred. The issue defines the `missing-default-option` id only. A Status id can be added without breaking consumers, because `advisories[]` entries are keyed by `id`.

## Consequences
- `gh pmu move --priority p3` works on an upgraded project after one `gh pmu config verify --fix` and a commit of `.gh-pmu.json`.
- `TestSaveCallSiteInventoryIsUnchanged` (`internal/config/config_save_test.go`) still counts one `Save` site in `cmd/config.go`. That site is now `persistLoadedConfig`, which saves a Config loaded from disk for both `--resolve-view` and `--fix`. The inventory comment there still names only `resolveAndPersistView`. That file was outside this issue's scope.
- The companion change in idpf-praxis-dev can switch its startup check to `--json` and act on `advisories[]`. Until it does, plain-run exit codes are unchanged, so the current consumer keeps working.

---
*Documented during implementation of #958*
