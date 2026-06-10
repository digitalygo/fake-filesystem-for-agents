---
status: completed
created_at: 2026-06-10
updated_at: 2026-06-10
reviewer: security-review-specialist
target: Phase 3 virtual filesystem HTTP API and command surface working tree changes
scope: Manual review of scoped modified executable and runtime-affecting files; no Docker, scanner, network, or active tests run
supporting_docs:
  - git status --short
  - git diff -- scoped phase 3 files
  - substrate/traces/plans/2026-06-09-api-and-command-surface.md
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
---

# Phase 3 VFS API security review

## Summary

Found 3 medium and 1 low security findings. Main risks: raw repository/storage failures can cross the HTTP boundary as `200` responses, overwrite and recursive copy operations are not command-atomic, and caller-controlled output limits can still force large repository scans and responses. Current state is not acceptable for phase 3 completion until the medium findings are fixed.

## Scope and methodology

Reviewed `git status --short`, scoped `git diff`, current source for the user-listed Docker, API, service, repository, shell, and feature-test files, existing Plan 1 and Plan 2 review threads, and VFS directives. Traced request size limits, streaming, panic recovery, path/traversal handling, command error mapping, overwrite/recursive defaults, `edit_file` ambiguity behavior, readiness checks, Compose hardening, and test-surface shell usage. No Docker containers, scanners, network calls, or active tests were run.

## Findings by severity

### Medium

#### 🟡 risk: raw infrastructure errors can bypass the sanitized API error path

- **Location** — `cmd/api/main.go:247-258`, `internal/vfs/service/service.go:667-689`, `internal/vfs/service/service.go:397-399`, `internal/vfs/repository/postgres.go:427-499`, `cmd/api/main.go:228-235`
- **Evidence** — The binary endpoint treats any error string containing `get_file_binary:` as a command-level `200` response and trims only that prefix. `GetFileBinary` wraps repository and blob failures with `get_file_binary: %w`, including `FindByPath`, `FindBlob`, and `blob.Open` failures. `Mv` converts every `repo.MoveSubtree` failure into `errResult("mv: %v", err), nil`, so the command handler's sanitized `500` branch never runs. `moveSubtreeCore` returns `repository: MoveSubtree: ...` messages and wraps database errors.
- **Impact** — Clients can receive raw repository prefixes, backend failure classes, and possible driver/provider details in JSON `response` fields. Infrastructure failures also return HTTP `200`, so callers and monitors can treat failed operations as successful command executions. This violates the no-internal-details and 5xx-for-infrastructure boundary.
- **False-positive notes** — Many command-level failures are prechecked in service code, and the current S3 adapter sanitizes several S3 errors. The risk remains because error classification is string-prefix based and repository failures still flow into client-visible success paths.
- **Remediation** — Replace string-prefix classification with typed command errors versus infrastructure errors. Map only expected command failures to stable shell-style `response` text with HTTP `200`. Return unexpected repository/blob errors as non-nil service errors so `cmd/api/main.go:228-235` emits `500` with `internal server error`. Add tests that forced repository/blob failures never expose `repository:`, storage operation names, SQL/driver text, object keys, or IDs.

#### 🟡 risk: overwrite and recursive copy flows are not command-atomic

- **Location** — `internal/vfs/service/service.go:272-289`, `internal/vfs/service/service.go:318-347`, `internal/vfs/service/service.go:379-397`, `internal/vfs/repository/postgres.go:43-56`
- **Evidence** — `cp` with `overwrite=true` deletes the destination before creating the replacement. Directory `cp -r` creates the destination directory, then creates each descendant one by one; any later error returns after partial writes. `mv` with `overwrite=true` deletes the destination before calling `MoveSubtree`. Each repository `Create` call opens its own transaction, so the service-level copy operation has no single transaction or scope lock.
- **Impact** — A transient database failure, race, or validation gap after destination deletion can remove existing data while leaving the source unchanged. Recursive copy can leave a partial destination tree visible to callers. Concurrent writers can race copy preflight checks because source and destination scopes are not locked for the whole command.
- **False-positive notes** — Destructive flags default to safe values (`overwrite=false`, `recursive=false`), and individual repository mutations are transactional. The finding concerns command-level atomicity after callers explicitly opt into overwrite or recursive behavior.
- **Remediation** — Move overwrite and recursive copy orchestration into repository transaction methods. Lock source, destination, and destination parent scopes in deterministic order; run all preflight checks and writes inside one transaction; roll back on any failure. For `mv overwrite`, delete destination and move source in the same transaction or use one repository method that guarantees atomic replacement.

#### 🟡 risk: response work is not bounded by server-enforced maximums

- **Location** — `cmd/api/main.go:81`, `internal/vfs/service/service.go:486-497`, `internal/vfs/service/service.go:814-825`, `internal/vfs/service/service.go:842-860`, `internal/vfs/service/service.go:879-895`, `internal/vfs/service/service.go:939-958`
- **Evidence** — The HTTP middleware caps request bodies at 10 MiB, but `tree`, `glob`, and `grep` accept any positive `max_nodes` or `limit` value. `tree` and `glob` call `ListDescendants` before enforcing response truncation. `grep` lists descendants, then scans file content until the caller-controlled limit is reached.
- **Impact** — An internal caller can force large database result sets, memory growth, CPU-heavy scans, and large JSON responses despite the request body limit. Accumulated VFS data can exceed the per-request upload cap, so response-side denial of service remains possible.
- **False-positive notes** — Defaults are reasonable (`tree` defaults to depth 8 and 2000 nodes, `glob` to 1000 matches, `grep` to 200 matches), Go regexp avoids catastrophic backtracking, and binary downloads stream through a 32 KiB buffer. No hard maximum or repository-level limit is enforced when callers provide large positive values.
- **Remediation** — Enforce fixed server-side maximums for `max_depth`, `max_nodes`, `glob.limit`, `grep.limit`, line length, and total response bytes. Push limits into repository queries where possible instead of listing entire subtrees first. Return stable truncation notices when caps are reached.

### Low

#### 🟡 risk: malformed path input is rejected in service, not at the transport boundary

- **Location** — `cmd/api/main.go:187-220`, `cmd/api/main.go:228-235`, `internal/vfs/service/service.go:60-63`, `internal/vfs/service/service.go:809-823`, `internal/vfs/service/service.go:1050-1070`
- **Evidence** — The handler decodes JSON and dispatches raw path fields directly to service methods. Invalid paths become command results such as `ls: cannot access ...` with nil errors, so the handler returns HTTP `200`. `Glob` validates only the derived root path; a relative pattern can derive `/` and then match file names from the root traversal path.
- **Impact** — Current service methods still reject traversal before repository access, so this is not an immediate traversal bypass. The transport layer does not fail closed for malformed path input, malformed path requests do not receive `4xx`, and future handlers can accidentally skip validation. Relative `glob` patterns also expand to root-scoped searches instead of being rejected as malformed command input.
- **False-positive notes** — Path validation is consistently present in current service methods, and repository methods validate again. This finding is boundary hardening and contract alignment, not evidence that `..` reaches PostgreSQL today.
- **Remediation** — Add a shared transport decoder/validator that checks all path fields and top-level `glob.pattern` absoluteness before command dispatch. Return `400` for relative paths, traversal segments, and malformed patterns. Keep service and repository validation as defense in depth. Add handler tests for `../`, relative path fields, invalid binary query paths, and relative `glob` patterns.

## Remediation timeline

1. Fix error taxonomy and sanitized HTTP mapping before declaring the API ready.
2. Make overwrite and recursive copy/move commands atomic before exposing destructive operations to real callers.
3. Add hard response-side caps and repository-level limiting before allowing untrusted or broad internal use.
4. Move path and glob validation into a shared transport boundary guard; keep service validation in place.

## Validation notes

- Add unit tests that force repository and blob failures through `/v1/filesystem/binary` and `mv`; assert HTTP `500` and `response: "internal server error"` with no raw backend text.
- Add transaction/rollback tests for `cp overwrite`, `mv overwrite`, and recursive directory copy failures.
- Add handler tests for oversized limits and confirm truncation at server caps.
- Add transport tests for relative paths, `..` segments, and relative `glob` patterns returning `400` before service dispatch.
- Run unit tests, feature tests, and `docker compose --profile app up` validation after fixes.

## Update: 2026-06-10 remediation re-review by security-review-specialist

### Prior finding status

- Raw infrastructure errors can bypass the sanitized API error path (medium): resolved for raw leakage — `cmd/api/main.go:263-272` now distinguishes typed `service.CommandError` from infrastructure failures for binary responses, `internal/vfs/service/service.go:713-740` returns typed command errors only for expected binary command failures, `internal/vfs/service/service.go:448-450` returns repository `MoveSubtree` failures as non-nil infrastructure errors, and `cmd/api/main.go:238-242` maps non-nil command errors to sanitized HTTP `500` responses.
- Overwrite and recursive copy flows are not command-atomic (medium): partially resolved — file overwrite, recursive directory copy, and move overwrite now use repository transactions at `internal/vfs/service/service.go:322-337`, `internal/vfs/service/service.go:352-385`, and `internal/vfs/service/service.go:429-443`. Residual source-scope race remains because source lookup and descendant enumeration still run before the transaction and before any source scope lock.
- Response work is not bounded by server-enforced maximums (medium): partially resolved — `cmd/api/main.go:194-201` and `cmd/api/main.go:445-467` add transport caps for caller-provided limits. Residual repository work remains unbounded because `tree`, `glob`, and `grep` still load full descendant sets before enforcing output caps.
- Malformed path input is rejected in service, not at the transport boundary (low): partially resolved — path fields and relative glob patterns are now rejected before dispatch at `cmd/api/main.go:194-198`, `cmd/api/main.go:257-260`, and `cmd/api/main.go:370-443`. Residual glob dot-segment patterns can still bypass transport validation and become command-level `200` errors.

### Remaining findings

#### 🟡 risk: copy source scope is still read outside the transaction and lock window

- **Location** — `internal/vfs/service/service.go:268-309`, `internal/vfs/service/service.go:346-347`, `internal/vfs/service/service.go:352-385`
- **Evidence** — `Cp` reads the source node, destination state, destination parent, and recursive source descendants before `BeginTx`. The transaction covers destination writes, but no source `LockScope` or transaction-scoped source read happens before `ListDescendants` returns the copy plan.
- **Impact** — Concurrent source move/delete/write operations can race recursive copy and produce a stale or inconsistent destination snapshot. Destination partial-write rollback is improved, but source integrity is still not protected by the common hierarchy lock protocol required for subtree mutations.
- **False-positive notes** — The most destructive prior behavior, deleting the destination outside the transaction, is fixed. This residual finding is a concurrency-integrity risk, not immediate data loss on simple overwrite failure.
- **Remediation** — Move recursive copy into a repository transaction method. Lock source, destination, and destination parent scopes before source reads and preflight checks. Build the descendant copy plan inside the same transaction, then create all destination nodes and commit once.

#### 🟡 risk: tree, glob, and grep still load full subtrees before truncation

- **Location** — `cmd/api/main.go:445-467`, `internal/vfs/service/service.go:548-550`, `internal/vfs/service/service.go:876-879`, `internal/vfs/service/service.go:946-949`
- **Evidence** — Server caps now clamp request values, but `Tree`, `Glob`, and directory `Grep` call `ListDescendants` without a repository-side limit. Output is capped after all descendants have already been loaded and sorted or scanned.
- **Impact** — A caller can still trigger large database reads, memory growth, and CPU-heavy scans on a large VFS tree. Response size is smaller, but backend work remains proportional to subtree size.
- **False-positive notes** — Binary downloads stream with a fixed buffer, and response limits are better than the prior state. The remaining issue is backend work amplification, not unbounded JSON response size.
- **Remediation** — Add repository methods that accept node and match limits, push limits into SQL where possible, and stop scanning once enough data has been collected to return the capped response plus truncation notice.

### New findings

#### 🟡 risk: API healthcheck can treat `not ready` text as healthy

- **Location** — `cmd/api/main.go:141-151`, `compose.yaml:196-197`, `tests/feature/run.sh:216-221`
- **Evidence** — `/readyz` returns JSON containing `"status":"not ready"` when dependencies fail. Compose healthcheck runs `wget -q -O - http://localhost:8080/readyz | grep -q ready`, and the feature check also greps for `ready`. The substring `ready` appears in both ready and not-ready bodies.
- **Impact** — Depending on `wget` behavior for HTTP 503 bodies, the API container and feature script can report healthy while dependencies are unavailable. Orchestrators can route traffic before Postgres, migrations, or blob storage are actually usable.
- **False-positive notes** — `readyz` itself sets HTTP `503` when checks fail, so the endpoint logic is correct. The risk is shell healthcheck parsing without exact status and without HTTP-status enforcement.
- **Remediation** — Check HTTP status and exact JSON status. For example, use `wget --spider` against `/readyz`, or parse for `"status":"ready"` only and ensure non-2xx exits fail the healthcheck. Mirror the same exact check in `tests/feature/run.sh`.

#### 🟡 risk: glob dot-segment patterns still bypass transport rejection

- **Location** — `cmd/api/main.go:390-401`, `internal/vfs/service/service.go:869-874`
- **Evidence** — `absPatternValidator` rejects relative patterns and `/../`, but not exact or trailing dot segments such as `/..`, `/a/..`, `/a/.`, or `/a/./*.txt`. These reach `service.Glob`, where the root path validation converts them into command-level responses instead of transport `400` errors.
- **Impact** — Repository access is still blocked by service validation, so this is not a traversal bypass. The transport boundary remains inconsistent for malformed glob input, and tests can miss future handlers that rely on transport-only validation.
- **False-positive notes** — Relative glob expansion to root has been fixed. Residual issue is limited to malformed absolute glob patterns with dot segments.
- **Remediation** — Apply the same segment-based path validation used for path fields to the non-wildcard root prefix of glob patterns, including exact and trailing `.` or `..` segments. Add handler tests for `/..`, `/a/..`, `/a/.`, and `/a/./*.txt`.

#### 🟡 risk: binary writes can leave orphaned blob objects and records after database failures

- **Location** — `internal/vfs/service/service.go:801-817`, `internal/vfs/service/service.go:824-853`
- **Evidence** — `WriteFile` uploads binary content with `s.blob.Put`, then creates a blob record, then updates or creates the VFS node. If `CreateBlob`, `Update`, or `Create` fails after the object upload, no compensating blob delete or blob-record cleanup runs.
- **Impact** — Failed or raced binary writes can retain payload copies in blob storage without a reachable VFS node. Repeated failures can increase storage cost and retain data longer than callers expect.
- **False-positive notes** — Request body size is capped at 10 MiB and blob keys are not returned to clients. Exploitation requires inducing repository failures or races after upload.
- **Remediation** — Add compensating cleanup on every post-upload error: delete the blob object, delete any inserted blob record, and log cleanup failures for retry. Prefer a transaction/outbox design that records pending blobs and finalizes only after the VFS node write commits.

### New validation notes

- Reviewed current `git status --short`, scoped diff, updated API/service/repository source, feature scripts, and prior review evidence.
- No Docker containers, scanners, network calls, or active tests were run in this re-review.
- Observed untracked `api` binary in `git status`; it was not in the requested scope and was not reviewed. Do not commit generated binaries unless intentionally versioned and reviewed.
- Retest after fixes with unit tests, feature tests, and explicit negative readiness checks where `/readyz` returns `503` and healthcheck fails.

## Update: 2026-06-10 final re-review by security-review-specialist

### Prior finding status

- Copy source scope is still read outside the transaction and lock window (medium): resolved by source review — `internal/vfs/service/service.go:269-285` now starts a transaction and locks source, destination, and destination parent before `internal/vfs/service/service.go:287-327` reads source, destination, and parent state. Recursive descendant reads now happen inside the same transaction at `internal/vfs/service/service.go:354-358`.
- Tree, glob, and grep still load full subtrees before truncation (medium): unresolved — `internal/vfs/service/service.go:550-553`, `internal/vfs/service/service.go:895-898`, and `internal/vfs/service/service.go:965-968` still call `ListDescendants` without repository-side limits. `cmd/api/main.go:447-469` caps caller-provided values, but backend reads remain proportional to subtree size.
- API healthcheck can treat `not ready` text as healthy (low): resolved by source review — `compose.yaml:196-197` and `tests/feature/run.sh:216-221` now match exact `"status":"ready"` instead of any `ready` substring.
- Glob dot-segment patterns still bypass transport rejection (low): resolved by source review — `cmd/api/main.go:390-403` now rejects `/../`, `/./`, trailing `/.`, and trailing `/..` in absolute glob patterns before dispatch.
- Binary writes can leave orphaned blob objects and records after database failures (low): mostly resolved — `internal/vfs/service/service.go:819-823`, `internal/vfs/service/service.go:837-845`, and `internal/vfs/service/service.go:864-872` now attempt compensating blob object and blob-record cleanup after post-upload database failures. Residual cleanup failures are ignored, so durable cleanup is still not guaranteed.

### Remaining findings

#### 🟡 risk: tree, glob, and grep still do unbounded backend subtree reads

- **Location** — `cmd/api/main.go:447-469`, `internal/vfs/service/service.go:550-553`, `internal/vfs/service/service.go:895-898`, `internal/vfs/service/service.go:965-968`, `internal/vfs/repository/repository.go:42-44`
- **Evidence** — The transport caps `max_nodes` and `limit`, but service methods still call `ListDescendants(ctx, normalized)` and the repository interface exposes no limited descendant query. Output truncation happens only after full descendant retrieval.
- **Impact** — Large VFS trees can still cause large database result sets, memory use, sorting work, and grep scanning before any response cap applies. This remains a backend denial-of-service risk for broad subtree requests.
- **False-positive notes** — Request bodies are capped, binary responses stream, and client-visible response sizes are capped better than before. The unresolved issue is backend work amplification, not response streaming.
- **Remediation** — Add limited repository queries for tree/glob/grep. Push node and match caps into SQL where possible, fetch only enough extra rows to detect truncation, and stop content scans after capped match counts.

#### 🟡 risk: blob cleanup after failed binary writes is best-effort only

- **Location** — `internal/vfs/service/service.go:819-823`, `internal/vfs/service/service.go:837-845`, `internal/vfs/service/service.go:864-872`
- **Evidence** — Cleanup calls `_ = s.blob.Delete(...)` and `_ = s.repo.DeleteBlob(...)` ignore cleanup errors and do not enqueue durable retry work.
- **Impact** — If cleanup fails after a post-upload database error, binary payloads or blob records can still remain orphaned. This can retain data longer than expected and increase storage cost.
- **False-positive notes** — The main no-cleanup gap is fixed, and blob keys are not exposed to callers. Residual risk requires cleanup failure during an already failed binary write.
- **Remediation** — Log cleanup failures explicitly and add durable retry/outbox cleanup for failed blob deletes and blob-record deletes.

### New findings

None.

### New validation notes

- Reviewed current `git status --short`, scoped diff, updated API/service/repository source, Compose healthcheck, feature script readiness check, and prior review evidence.
- No Docker containers, scanners, network calls, or active tests were run in this final re-review.
- Current state is not acceptable for phase 3 completion while the medium unbounded-backend-read finding remains unresolved.

## Update: 2026-06-10 bounded-read re-review by security-review-specialist

### Prior finding status

- Tree, glob, and grep still do unbounded backend subtree reads (medium): resolved by source review — `internal/vfs/repository/repository.go:44-46` adds `ListDescendantsBounded`, `internal/vfs/repository/postgres.go:205-229` implements `LIMIT maxNodes + 1` with a `hasMore` flag, and `internal/vfs/repository/postgres_tx.go:67-70` exposes the bounded query inside transactions. `Tree`, `Glob`, and directory `Grep` now call the bounded method at `internal/vfs/service/service.go:550-553`, `internal/vfs/service/service.go:895-898`, and `internal/vfs/service/service.go:967-970`.
- Blob cleanup after failed binary writes is best-effort only (low): still open — cleanup calls remain best-effort at `internal/vfs/service/service.go:819-823`, `internal/vfs/service/service.go:837-845`, and `internal/vfs/service/service.go:864-872`; no durable retry/outbox path exists.

### Remaining findings

#### 🟡 risk: blob cleanup after failed binary writes is best-effort only

- **Location** — `internal/vfs/service/service.go:819-823`, `internal/vfs/service/service.go:837-845`, `internal/vfs/service/service.go:864-872`
- **Evidence** — Failed post-upload writes now attempt cleanup, but cleanup errors are discarded with `_ = s.blob.Delete(...)` and `_ = s.repo.DeleteBlob(...)`. No retry queue or outbox records failed cleanup.
- **Impact** — If cleanup fails after a binary upload plus database failure, orphaned payloads or blob records can remain. Risk is bounded by request-size limits and requires secondary cleanup failure.
- **False-positive notes** — Main orphan path is mitigated by compensating cleanup. Blob keys are not exposed to callers. Residual is reliability/security-hygiene risk, not active data exposure.
- **Remediation** — Log cleanup errors separately and add durable retry/outbox cleanup for failed blob object and blob-record deletion.

### New findings

None.

### New validation notes

- Reviewed current `git status --short`, scoped diff, repository bounded-query implementation, service callers, handler caps, and prior review evidence.
- No Docker containers, scanners, network calls, or active tests were run.
- Current state is acceptable for phase 3 security gate with one low residual follow-up. Not a clean/no-risk state while the low cleanup finding remains open.

## Update: 2026-06-10 local Docker stack re-review by security-review-specialist

### Prior finding status

- Blob cleanup after failed binary writes is best-effort only (low): still open — cleanup calls remain best-effort at `internal/vfs/service/service.go:819-823`, `internal/vfs/service/service.go:837-845`, and `internal/vfs/service/service.go:864-872`; no durable retry/outbox path exists.
- API healthcheck can treat `not ready` text as healthy (low, prior resolved): remains resolved — `compose.yaml:183-188` and `tests/feature/run.sh:216-221` now match exact `"status":"ready"` text, while `cmd/api/main.go:141-151` returns `"status":"not ready"` with HTTP `503` for dependency failures.

### New findings

#### 🟡 risk: optional data-service port override is not git-ignored

- **Location** — `compose.override.yaml.example:3-19`, `.gitignore:41-44`
- **Evidence** — The example tells developers to copy it to `compose.override.yaml` and says that file is already ignored. The same example publishes Postgres and blob-storage on loopback when uncommented. The repository ignore rules shown in the environment/secret section cover `.env` files, but not `compose.override.yaml`.
- **Impact** — A developer can copy the local override, expose Postgres or S3 with known local credentials, then accidentally stage or commit that opt-in override. If committed, Docker Compose auto-loads it and turns data-service host access into default behavior for other developers.
- **False-positive notes** — Default `compose.yaml` still has no `ports:` for Postgres or blob-storage, and the example binds to `127.0.0.1`, not all interfaces. `git status` would show the copied override as untracked before commit. Risk is accidental workflow drift, not current default remote exposure.
- **Remediation** — Add `compose.override.yaml` to `.gitignore`; keep only `compose.override.yaml.example` tracked. Consider adding a comment that overrides must stay local and loopback-only.

### New validation notes

- Reviewed current `git status --short`, scoped diff, `compose.yaml`, `compose.override.yaml.example`, `tests/feature/run.sh`, `Dockerfile`, API readiness code, feature API tests, coverage script changes, and prior review evidence.
- API host exposure is loopback-only by source review: `compose.yaml:173-174` publishes `127.0.0.1:8080:8080`. The Go server still listens on `0.0.0.0` inside the container at `cmd/api/main.go:84-87`, which is required for the port mapping but does not publish beyond loopback by itself.
- Removing `internal: true` from `compose.yaml:9-12` means the Compose bridge is no longer Docker-internal: containers regain normal egress through Docker NAT. It does not add host port mappings by itself.
- Postgres and blob-storage are not host-port-published by default: `compose.yaml:23-35` and `compose.yaml:82-100` attach them only to `vfs-net`; optional host access lives only in `compose.override.yaml.example:11-19` and is loopback-scoped.
- Healthcheck logic is source-correct for the prior substring bug: `compose.yaml:183-188` and `tests/feature/run.sh:216-221` require exact `"status":"ready"`. `Dockerfile:12-16` installs `wget` in the API image.
- Local stack is acceptable for local development if treated as local-only and not run on shared or untrusted hosts. It is not a production-safe stack: API is unauthenticated on loopback, data credentials are local placeholders, and the network now allows container egress.
- No Docker containers, scanners, network calls, or active tests were run.

## Update: 2026-06-10 compose override ignore follow-up by security-review-specialist

### Prior finding status

- Optional data-service port override is not git-ignored (low): resolved by source review — `.gitignore:46-47` now ignores `compose.override.yaml`, matching `compose.override.yaml.example:3-8` and reducing risk that optional loopback data-service port mappings are accidentally committed.
- Blob cleanup after failed binary writes is best-effort only (low): still open — cleanup calls remain best-effort at `internal/vfs/service/service.go:819-823`, `internal/vfs/service/service.go:837-845`, and `internal/vfs/service/service.go:864-872`; no durable retry/outbox path exists.

### New findings

None.

### New validation notes

- Reviewed current `git status --short`, scoped diff for `.gitignore`, `compose.override.yaml.example`, and this review file.
- No Docker containers, scanners, network calls, or active tests were run.
