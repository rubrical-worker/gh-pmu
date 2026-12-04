# Design Decision: Network-Error Retry Policy
**Date:** 2026-12-04
**Status:** Accepted
**Context:** Issue #957 -- Retry connection-level network errors and report the real cause when a project lookup fails

## Decision
A connection-level failure is a retryable error. `IsNetworkError` (`internal/api/errors.go`) recognizes one by type (`*net.OpError`, `*net.DNSError`, `syscall.ECONNREFUSED` / `ECONNRESET`, `io.ErrUnexpectedEOF`, a `net.Error` whose `Timeout()` is true) and, for errors a GraphQL client has flattened to text, by string (`dial tcp`, `connectex`, `i/o timeout`, `connection reset by peer`, `connection refused`, `no such host`). An error that carries an HTTP status is never a network error. `IsRetryable` now composes rate limits, transient 5xx and network errors, so queries, raw GraphQL and idempotent mutations retry a network failure within the existing budget (`defaultClientMaxRetries`) and backoff (`DefaultRetryDelays` with jitter).

**Dial-only rule for non-idempotent mutations.** A mutation in `nonIdempotentMutations` (`CreateIssue`, `AddComment`, `CreateLabel`, `CreateProjectV2Field`, `CopyProjectV2`) retries a network error only when the request provably never reached the server: `IsDialNetworkError` accepts a `*net.OpError` with `Op == "dial"`, a DNS failure, a refused connection, or their string forms (`dial tcp`, `connectex`, `connection refused`, `no such host`). A reset, read timeout, client timeout or truncated body after the request was written is excluded. It is as ambiguous as a 502/504: the server may already have created the artifact, so a retry could duplicate it (#858). These mutations still retry rate limits.

**Lookups do not mask a network failure with a fallback.** `GetProject` returns the user-lookup error unchanged, without querying the organization, when that error is retryable (network, rate limit, transient 5xx). `GetOwnerID` reports a retryable org-lookup error instead of falling back to the user lookup. Any other error keeps the existing fallback and the joined error from #861.

**The retry warning names the cause.** A network retry prints `Warning: network error (<cause>), retrying in <delay>...`, with the cause from `networkErrorCause` (`dial timeout`, `connection refused`, `DNS lookup failed`, `connection reset`, ...), distinct from `rate limited` and `transient error`.

## Rationale
- The #957 failure was a dial timeout to api.github.com: no response at all, so nothing could have been applied, and a retry a second later usually succeeds.
- A dial or DNS failure happens before any request byte is written, which is the one network failure where "the server did nothing" is certain. Everything after the write is the #858 ambiguity, and the same answer applies.
- A retryable error on the user lookup says nothing about whether the owner is a user or an organization. The org query for a user-owned project always fails with "Could not resolve to an Organization", and adding that message made a temporary network problem look like a configuration fault.

## Alternatives Considered
- **Retry every network error for every mutation**: rejected. A reset after the request was written can follow a successful create, and the retry would duplicate the issue, comment, label, field or project.
- **Fall back to the org lookup only on a not-found user error**: rejected for now. It would change the #861 behavior for unclassified user-path errors, which still preserve both causes (`TestGetProject_PreservesBothErrors`). Only retryable errors skip the fallback.
- **Classify by string alone**: rejected. Typed checks see through `*url.Error` wrapping and are not fooled by text in a GraphQL message. The string fallback covers clients that flatten errors with `fmt.Errorf("%v")`.

## Consequences
- `gh pmu move` and every other command survive a short network outage of up to about 15s (1+2+4+8s plus jitter) without a user-visible failure.
- When the budget runs out, the error that reaches the user is the network error itself, not a joined organization error.
- `api.WithRetry` callers in `cmd/move.go` and `cmd/triage.go` (field updates and `AddLabelToIssue`, all idempotent) now also retry network errors.

---
*Documented during implementation of #957*
