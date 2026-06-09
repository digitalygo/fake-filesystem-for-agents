---
status: completed
created_at: 2026-06-09
updated_at: 2026-06-09
reviewer: security-review-specialist
target: Plan 2 VFS repository, path, blob, migration, and Compose working tree changes
scope: Manual source review of scoped modified and untracked files; no Docker, scanner, network, or active tests run
supporting_docs:
  - git status --short
  - git diff -- scoped Plan 2 files
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/traces/reviews/2026-06-09-plan-1-bootstrap-security-review.md
---

# Plan 2 VFS security review

## Summary

Found 4 medium and 1 low security findings. Main risks: subtree moves can bypass own-descendant checks, subtree mutations are not transaction/lock-enforced, root deletion can remove the whole logical filesystem, and blob temp cleanup is best-effort with weak token validation.

## Scope and methodology

Reviewed `git status --short`, scoped `git diff`, current source for modified/untracked Plan 2 files, existing Plan 1 review thread, and VFS directives. Traced path canonicalization, ltree encoding, SQL construction, PostgreSQL transaction boundaries, advisory locking, blob temp upload/commit/abort flows, error strings, and Compose runtime changes. No Docker containers, scanners, network calls, or active tests were run.

## Findings by severity

### Medium

#### 🟡 risk: deep move into own descendant bypasses subtree guard

- **Location** — `internal/vfs/repository/postgres.go:160-162`, `internal/vfs/repository/postgres.go:196-224`
- **Evidence** — The guard checks `strings.HasPrefix(normalizedSrc+"/", dstParent+"/")`. This catches `/a -> /a/b` but not `/a -> /a/b/c` when `/a/b` exists. The later update rewrites all rows under `srcLTREE`, then tries to set the moved root parent to `dstParent` after that parent path has also been rewritten.
- **Impact** — An authenticated future `mv` caller can move a directory under its own deeper descendant and corrupt hierarchy metadata. Root of the moved subtree can end with a missing or wrong `parent_id`, and descendant paths can be rewritten into impossible shapes.
- **False-positive notes** — Immediate-child tests exist, but no test covers deeper destination paths. No public command layer exists yet, so exploitability depends on future service wiring.
- **Remediation** — Reject when `normalizedDst == normalizedSrc` or `strings.HasPrefix(normalizedDst+"/", normalizedSrc+"/")`; preferably check `dstLTREE <@ srcLTREE` before any lookup/update. Add tests for `/a -> /a/b/c` and `/a/b -> /a/b/c/d`.

#### 🟡 risk: subtree mutations are not transaction and lock enforced

- **Location** — `internal/vfs/repository/postgres.go:114-124`, `internal/vfs/repository/postgres.go:165-224`, `internal/vfs/repository/postgres.go:232-240`, `internal/vfs/repository/postgres.go:343-351`, `internal/vfs/repository/postgres_tx.go:62-68`
- **Evidence** — `Delete` executes direct subtree deletion without `LockScope`. `MoveSubtree` performs destination/source/parent checks, one subtree update, then a second parent update without internally opening a transaction or taking advisory locks. `LockScope` and `BeginTx` are exposed as optional calls, and transaction methods delegate back to the same mutation helpers.
- **Impact** — Concurrent writers can race preflight checks and create conflicting paths or partial subtree moves. If the second `MoveSubtree` update fails, the first path rewrite can already be committed when called on the base repository. Readers can observe inconsistent state between statements.
- **False-positive notes** — A future service could manually call `BeginTx` and `LockScope` correctly, but the repository API currently exposes unsafe mutation methods that work without those guards.
- **Remediation** — Make subtree mutations internally transactional, or expose only transaction-scoped mutation methods. Take advisory locks for source path, destination path, and destination parent in deterministic order before checks. Roll back on any error. Add concurrency tests for create-vs-move, move-vs-move, and delete-vs-create.

#### 🟡 risk: repository delete accepts root and can erase whole VFS

- **Location** — `internal/vfs/repository/postgres.go:114-124`, `migrations/00001_initial_vfs_schema.sql:35-36`
- **Evidence** — Migration inserts `/` as `path_tree = 'root'`. `Delete` validates the input, converts `/` to `root`, then runs `DELETE FROM vfs_nodes WHERE path_tree <@ $1`, which matches root and every descendant.
- **Impact** — A future `rm /` path reaching the repository can delete all metadata rows and break the logical filesystem. This violates the directive requirement to block root deletion explicitly.
- **False-positive notes** — Command-level `rm` is not implemented yet, so another layer could still block this. Repository tests call destructive methods directly, and storage layer currently has no root guard.
- **Remediation** — Add `if normalized == "/" { return error }` in `Delete`, keep a command-layer root guard, and add unit/feature tests proving `Delete(ctx, "/")` leaves root and descendants intact.

#### 🟡 risk: blob temp lifecycle can leave or misuse temporary objects

- **Location** — `internal/platform/blob/s3.go:86-110`, `internal/platform/blob/s3.go:116-120`, `internal/platform/blob/s3.go:162-167`
- **Evidence** — `CommitTemp` uses `strings.TrimPrefix` without requiring `tmp/`, so tokens like `x/y` are parsed as valid. It returns success even when deleting the temp object fails. `AbortTemp` deletes whatever key is supplied. `Put` uploads temp data and calls `CommitTemp` without aborting the temp object if commit fails.
- **Impact** — Commit/copy failures and delete failures can leave orphaned temp objects. If an untrusted or corrupted token reaches these methods later, `AbortTemp` can delete non-temp objects and `CommitTemp` can copy arbitrary bucket keys into final content-addressed keys.
- **False-positive notes** — Current tests cover happy-path cleanup only. No public API exposes temp tokens yet, so token misuse depends on future service design or internal bugs.
- **Remediation** — Validate temp tokens with a strict `tmp/<64-hex-sha256>/<random-hex>` pattern. Make `AbortTemp` refuse non-temp keys. In `Put`, abort temp on any commit error. If temp deletion after copy fails, return an error or enqueue guaranteed cleanup with durable retry.

### Low

#### 🟡 risk: storage internals can leak through returned errors

- **Location** — `internal/platform/blob/s3.go:90`, `internal/platform/blob/s3.go:102`, `internal/platform/blob/s3.go:122`, `internal/platform/blob/s3.go:133`, `internal/platform/blob/s3.go:144`, `internal/platform/blob/s3.go:155-157`
- **Evidence** — Error strings can include temp tokens, bucket names, object keys, endpoint/SDK details, and wrapped S3 responses. Example classes include invalid temp token text, bucket-not-found text, and raw wrapped AWS SDK operation errors.
- **Impact** — If future handlers return these errors to callers, client-visible responses can expose storage topology and object identifiers, violating the no-storage-internals contract.
- **False-positive notes** — No HTTP command layer currently returns these errors to clients. This is a boundary-hardening issue before command handlers are wired.
- **Remediation** — Split internal errors from client errors. Return stable sanitized errors across service boundaries, log internal S3 details only in restricted operator logs, and redact temp tokens, bucket names, object keys, endpoints, and request IDs from command responses.

## Remediation timeline

1. Fix `MoveSubtree` own-descendant detection before exposing `mv`.
2. Enforce transactions and advisory locks inside subtree mutations before concurrent command execution exists.
3. Block root deletion in repository and command layers before `rm` ships.
4. Harden blob temp token validation and cleanup before binary write commands ship.
5. Add sanitized error mapping before returning blob/repository errors to clients.

## Validation notes

- Add unit tests for deep own-descendant moves and root deletion denial.
- Add repository integration tests that force the second move update to fail inside a transaction and confirm rollback.
- Add concurrent feature tests for move/create/delete races once command handlers exist.
- Add S3 adapter tests for invalid temp tokens, commit-copy failure cleanup, delete-after-copy failure handling, and abort refusal for non-temp keys.
- Verify future command responses never include storage keys, bucket names, request IDs, DB IDs, or raw driver errors.

## Update: 2026-06-09 remediation re-review by security-review-specialist

### Prior finding status

- Deep move into own descendant bypasses subtree guard (medium): resolved by source review — `internal/vfs/repository/postgres.go:397-402` rejects same-path and any destination below the normalized source path. Unit and feature coverage exists at `internal/vfs/repository/postgres_repo_move_test.go:57-64`, `internal/vfs/repository/postgres_tx_internal_test.go:210-217`, and `tests/feature/feature_test.go:511-540`.
- Subtree mutations are not transaction and lock enforced (medium): partially resolved — `internal/vfs/repository/postgres.go:124-129` and `internal/vfs/repository/postgres.go:139-146` now wrap base delete and move in transactions with advisory locks, and `internal/vfs/repository/postgres_tx.go:35-46` plus `internal/vfs/repository/postgres_tx.go:72-84` lock inside explicit transactions. Residual race remains because creates do not participate in the same hierarchical lock protocol.
- Repository delete accepts root and can erase whole VFS (medium): resolved by source review — `internal/vfs/repository/postgres.go:120-122` and `internal/vfs/repository/postgres_tx.go:40-42` reject root deletion. Regression coverage exists at `internal/vfs/repository/postgres_repo_crud_test.go:283-289`, `internal/vfs/repository/postgres_tx_internal_test.go:201-207`, and `tests/feature/feature_test.go:492-509`.
- Blob temp lifecycle can leave or misuse temporary objects (medium): partially resolved — `internal/platform/blob/s3.go:61-76` validates temp-token shape, `internal/platform/blob/s3.go:201-204` rejects non-temp abort tokens, and `internal/platform/blob/s3.go:259-262` aborts on commit failure. Residual cleanup gap remains when copy succeeds but temp delete fails.
- Storage internals can leak through returned errors (low): partially resolved — invalid temp-token and object-not-found paths are cleaner, but raw S3 operation errors are still wrapped and returned by the store methods.

### New findings

No new independent findings in this update.

### Remaining findings

#### 🟡 risk: hierarchy writes still do not share one lock protocol

- **Location** — `internal/vfs/repository/postgres.go:43-88`, `internal/vfs/repository/postgres.go:139-145`, `internal/vfs/repository/postgres_tx.go:24-27`
- **Evidence** — `Create` performs parent lookup then insert without `withTx` or `lockPath`. `MoveSubtree` locks only source, destination, and destination parent. `postgresTx.Create` delegates to the same unlocked create helper. A concurrent create under a subtree can race with move/delete because it does not lock the moved/deleted ancestor scope.
- **Impact** — Concurrent writers can leave nodes whose `parent_id` points to a moved parent while their `absolute_path` and `path_tree` remain under the old path, or can recreate children during subtree deletion. Future command callers can observe corrupt hierarchy after `mv`/`rm` races.
- **False-positive notes** — Base `Delete` and `MoveSubtree` are now internally transactional and locked. No concurrency test was run here, and no public command layer exists yet. Risk remains in repository API because create calls work without the same locks.
- **Remediation** — Put every hierarchy mutation behind one internal transaction/lock protocol. For create, lock the new path and all ancestor scopes, or use an equivalent row-lock/serializable design, before parent lookup and insert. Make `postgresTx.Create` use the same lock helper without opening a nested transaction. Add create-vs-move and create-vs-delete concurrency tests.

#### 🟡 risk: committed temp uploads can leave orphaned temp objects

- **Location** — `internal/platform/blob/s3.go:190-196`, `internal/platform/blob/s3_security_test.go:278-280`
- **Evidence** — `CommitTemp` copies the temp object, attempts `DeleteObject`, then returns the final key even when `delErr != nil`. The security test currently expects `CommitTemp` to succeed when temp delete fails.
- **Impact** — Temp data can persist after successful commits. Repeated delete failures can accumulate storage cost and retain binary payload copies longer than expected; any later temp-token exposure can allow reads through `Open` until cleanup happens.
- **False-positive notes** — Token format validation and non-temp abort rejection are fixed. This residual issue is cleanup durability, not arbitrary-key deletion or arbitrary non-temp copy.
- **Remediation** — Treat temp-delete failure as a failed commit unless a durable cleanup queue records the temp key before returning success. Add a retry/backoff cleanup path and tests proving temp delete failure is either surfaced or durably enqueued.

#### 🟡 risk: raw S3 operation errors can still cross the store boundary

- **Location** — `internal/platform/blob/s3.go:161`, `internal/platform/blob/s3.go:187`, `internal/platform/blob/s3.go:211`, `internal/platform/blob/s3.go:225`, `internal/platform/blob/s3.go:236`, `internal/platform/blob/s3.go:249`
- **Evidence** — S3 failures are returned as wrapped SDK errors such as `fmt.Errorf("blob: s3 commit temp: %w", err)`. These errors can include provider operation names, request IDs, host IDs, status text, or backend-specific details.
- **Impact** — If future command handlers return store errors directly, responses can expose storage topology and implementation details, violating the no-storage-internals command contract.
- **False-positive notes** — No HTTP command layer exists yet, and tests now check several value leaks. This remains a boundary-hardening gap because raw driver/provider errors still leave the adapter.
- **Remediation** — Return stable sentinel errors from the store boundary, such as not found, invalid argument, unavailable, and internal storage error. Log wrapped SDK details only in restricted operator logs; never put provider operation names, request IDs, endpoints, bucket names, object keys, or temp tokens in command responses.

### New validation notes

- Reviewed `git status --short`, scoped `git diff`, current Plan 2 source and tests, and prior review evidence.
- No Docker containers, scanners, network calls, or active tests were run in this re-review.
- Retest with unit and feature tests, plus new create-vs-move/create-vs-delete concurrency tests and temp-delete-failure cleanup tests after remediation.

## Update: 2026-06-09 final remediation re-review by security-review-specialist

### Prior finding status

- Hierarchy writes still do not share one lock protocol (medium): resolved by source review — `internal/vfs/repository/postgres.go:43-56` now wraps base `Create` in `withTx`, `internal/vfs/repository/postgres.go:71-78` locks the new path plus ancestor scopes before parent lookup and insert, and `internal/vfs/repository/postgres_tx.go:24-38` uses the same lock helper inside explicit transactions. Existing delete and move locks still cover their affected scopes at `internal/vfs/repository/postgres.go:142-146` and `internal/vfs/repository/postgres.go:156-162`.
- Committed temp uploads can leave orphaned temp objects (medium): resolved by source review — `internal/platform/blob/s3.go:194-207` now fails `CommitTemp` when temp deletion fails and rolls back the final content-addressed object instead of returning success. `internal/platform/blob/s3.go:270-273` still aborts the temp token when `Put` sees commit failure.
- Raw S3 operation errors can still cross the store boundary (low): resolved by source review — `internal/platform/blob/s3.go:61-63` returns stable sanitized S3 operation failures, and store methods now use that sanitizer at `internal/platform/blob/s3.go:164-166`, `internal/platform/blob/s3.go:190-192`, `internal/platform/blob/s3.go:221-223`, `internal/platform/blob/s3.go:232-237`, `internal/platform/blob/s3.go:246-248`, and `internal/platform/blob/s3.go:256-260`.

### New findings

None.

### New validation notes

- Reviewed `git status --short`, scoped Plan 2 diff, current repository/blob source, and remediation tests.
- No Docker containers, scanners, network calls, or active tests were run in this final re-review.
- Final validation should run unit tests and feature tests before merge.
