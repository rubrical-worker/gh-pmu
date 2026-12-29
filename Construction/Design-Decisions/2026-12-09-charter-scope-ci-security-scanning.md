# Design Decision: Charter scope expanded to CI security scanning

**Date:** 2026-12-09
**Status:** Accepted
**Context:** Issue #1081 — Add GitHub Actions scanning to the CodeQL workflow

## Decision

Add to the CHARTER.md In Scope list: "Static security analysis in CI (gosec and CodeQL over the Go code and GitHub Actions workflows)".

## Rationale

The /enhancement charter scope check called #1081 possibly-misaligned: no In Scope bullet covered CI or security scanning, although the repository already runs gosec and CodeQL on every pull request and push to main. The scanning is part of how the project is built and released, not a side project, so the charter now names it rather than leaving each scanning change to look out of scope.

## Alternatives Considered

- Proceed anyway (scope-drift warning only): rejected, because every later scanning change would raise the same warning.
- Defer #1081: rejected, because the GitHub Actions workflows have gone unscanned since 2026-03-26.

## Consequences

- Scanning work (gosec, CodeQL, alerts they raise) passes the charter scope check as aligned.
- The bullet names the tools and targets, not counts or versions, so it does not go stale as the workflows change.

## Issues Encountered

None.

---
*Documented during the /enhancement filing of #1081*
