---
status: completed
created_at: 2026-06-11
updated_at: 2026-06-11
reviewer: security-review-specialist
target: convert_file post-conversion persistence lock ordering
scope: Manual source review of current working tree changes in internal/vfs/service/service.go and repository lock helpers after conversion sidecar remediation
supporting_docs:
  - git status --short
  - git diff -- scoped conversion files
  - substrate/traces/reviews/2026-06-11-conversion-sidecar-security-review.md
---

# Convert file lock order security review

## Summary

Found 1 low availability finding. `convert_file` remediation revalidates destination state after conversion, but its new persistence helpers acquire advisory locks in child-before-parent order while other repository mutations use sorted parent/child order.

## Scope and methodology

Reviewed current working tree source for `internal/vfs/service/service.go`, repository transaction helpers, and related conversion-sidecar remediation context. Traced advisory-lock ordering across conversion persistence, create, copy, and move paths. No Docker containers, scanners, network probes, or active tests were run.

## Findings by severity

### Low

#### 🟡 risk: `convert_file` persistence can deadlock on parent/child advisory locks

- **Location** — `internal/vfs/service/service.go:1504-1510`, `internal/vfs/service/service.go:1615-1623`; compare sorted lock patterns at `internal/vfs/service/service.go:292-300` and `internal/vfs/repository/postgres.go:71-78`.
- **Evidence** — `persistTextOutputTx` and `persistBinaryOutputTx` lock `[]string{p, dstParent}` in that order. Existing mutation helpers sort lock scopes before acquisition. A concurrent conversion to `/a/b` can hold `/a/b` and wait on `/a`, while another mutation holds `/a` and waits on `/a/b` through sorted create/move/copy paths.
- **Impact** — Callers can pin conversion transactions and database sessions until context cancellation or lock wait resolution. Repeated parent/child races can degrade API availability. No data exposure or path-bypass impact was found.
- **False-positive notes** — No concurrent PostgreSQL test was run. PostgreSQL advisory locks are transaction-scoped and reentrant, but inconsistent ordering across separate transactions is sufficient for deadlock or long lock waits.
- **Remediation** — Acquire conversion persistence locks in the same deterministic order used elsewhere. Prefer a shared helper that sorts destination, parent, and ancestors before locking, then re-fetches state. Add concurrency tests where `convert_file` races with create/move/copy on parent and child paths.

## Remediation timeline

1. Low — sort `convert_file` lock acquisition before merge because fix is small and prevents availability regressions under concurrent writers.
2. Add regression tests with fake or real transaction locks before expanding conversion use.

## Validation notes

Retest with concurrent operations targeting `/parent/out.ext` and `/parent` in opposite orders. Confirm no lock wait hangs and `convert_file` still refuses stale destination writes after conversion.

## Update: 2026-06-11 final re-review by security-review-specialist

### Prior finding status

- `convert_file` persistence can deadlock on advisory locks (low): still open / partially resolved — direct destination/parent acquisition now uses `sortScopes` at `internal/vfs/service/service.go:1123-1135`, `internal/vfs/service/service.go:1504-1510`, and `internal/vfs/service/service.go:1615-1623`. Residual deadlock remains on create paths: when destination is absent or was deleted during conversion, `internal/vfs/service/service.go:1518-1528` and `internal/vfs/service/service.go:1674-1681` call `tx.Create`; `internal/vfs/repository/postgres.go:71-78` then locks all ancestors in sorted order. For `/a/b/out.ext`, conversion already holds `/a/b` before `tx.Create` later asks for `/a`, while another mutation can hold `/a` and wait on `/a/b`.

### New findings

No new independent vulnerability. This update narrows the same lock-order finding after latest fix.

### New validation notes

Add regression coverage for deep destinations, not only one-level `/deep/path.ext` cases. Test create and overwrite-after-delete flows for `/a/b/out.ext` racing with create/move/copy/delete touching `/a` and `/a/b`. Manual source review only; no Docker, PostgreSQL concurrency test, scanner, network probe, or active test was run by this reviewer.


## Update: 2026-06-11 second final re-review by security-review-specialist

### Prior finding status

- `convert_file` persistence can deadlock on advisory locks (low): resolved — `internal/vfs/service/service.go:1138-1147` now includes the destination, parent, and all non-root ancestors; `internal/vfs/service/service.go:1123-1135` sorts and deduplicates scopes; `internal/vfs/service/service.go:1515-1522` and `internal/vfs/service/service.go:1627-1636` lock that full sorted set before create/update paths. `internal/vfs/repository/postgres_tx.go:24-38` calls `createLocked`, and `internal/vfs/repository/postgres.go:71-78` locks the same destination-plus-ancestor set in sorted order, so later `tx.Create` does not introduce an opposite parent/child lock order.

### New findings

No new independent vulnerability added to this review thread.

### New validation notes

Manual source and diff re-review only. No Docker, PostgreSQL concurrency test, scanner, network probe, or active test was run by this reviewer. Retest with concurrent create, move, copy, delete, and `convert_file` operations on deep paths such as `/a/b/out.ext`.
