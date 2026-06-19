---
status: completed
created_at: 2026-06-12
updated_at: 2026-06-13
reviewer: security-review-specialist
target: Async archive job and zip bulk upload working tree changes
scope: Manual source and diff review of current uncommitted archive job, zip create/extract, upload-extract route, config, Compose, migration, and related tests
supporting_docs:
  - git status --short
  - git diff -- current working tree runtime files
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/traces/reviews/2026-06-10-phase-3-vfs-api-security-review.md
---

# Async archive jobs security review

## Summary

Found 3 medium and 2 low security findings. Main risks: running archive jobs are never reclaimed after worker crash or hang, async job polling returns raw worker error text, and zip create/extract paths load large archives and entries fully in memory despite small container limits. Feature is disabled by default, but unsafe when `ARCHIVE_JOBS_ENABLED=true`.

## Scope and methodology

Reviewed `git status --short`, tracked diff, untracked archive job files, changed API/config/Compose/migration/runtime files, related tests, existing review threads, and VFS directives. Traced route gating, request caps, multipart upload handling, staging blob lifecycle, worker claim and update flow, zip entry validation, memory use, path traversal, symlink handling, duplicate handling, and client-visible error paths. No Docker containers, scanners, network probes, or active tests were run.

## Findings by severity

### Medium

#### 🟡 risk: running archive jobs are never reclaimed and can orphan staged blobs

- **Location** — `internal/vfs/repository/jobs_postgres.go:57-74`, `internal/vfs/service/archive_worker.go:15-18`, `internal/vfs/service/archive_worker.go:52-61`, `internal/vfs/service/archive_worker.go:82-88`, `cmd/api/main.go:703-718`, `cmd/api/main.go:733-736`, `internal/vfs/service/archive.go:587-590`
- **Evidence** — `ClaimNextPending` sets `status = 'running'`, `claimed_by`, and `claim_expires_at`, but its selector only matches `status = 'pending'`. `workerClaimTTL` exists, but no query reclaims expired `running` jobs. `Run` processes one job synchronously per tick, and `execute` runs under the server shutdown context with no per-job timeout. Upload-extract stages a temp blob and stores only its temp token in the job payload; cleanup runs only after `ExtractZipFromBlob` reaches `AbortTemp`, or best-effort when `CreateJob` fails.
- **Impact** — Worker crash, process restart, or one hung zip job leaves the job in `running` forever. Later workers never pick it up, clients poll a non-terminal job until timeout, and upload-extract temp blobs can remain in blob storage. One long-running job also blocks all later pending jobs in the single worker loop.
- **False-positive notes** — Pending-job claim uses `FOR UPDATE SKIP LOCKED`, so duplicate pending claims are unlikely. The issue is stale `running` jobs and missing execution timeout, not pending claim atomicity. Feature is disabled unless `ARCHIVE_JOBS_ENABLED=true`.
- **Remediation** — Claim expired `running` jobs as retryable work, for example `WHERE status = 'pending' OR (status = 'running' AND claim_expires_at < now())`, with attempt limits. Add per-job `context.WithTimeout`, heartbeat or lease extension for long jobs, and a startup sweeper that marks stale jobs failed or pending. Store staging cleanup tasks durably and retry failed `AbortTemp` calls.

#### 🟡 risk: async job polling exposes raw worker and backend errors

- **Location** — `internal/vfs/service/archive_worker.go:84-88`, `cmd/api/main.go:635-642`, `internal/vfs/service/archive.go:79-82`, `internal/vfs/service/archive.go:147-148`, `internal/vfs/service/archive.go:388-389`, `internal/vfs/service/archive.go:430-433`, `internal/vfs/service/archive.go:570-578`
- **Evidence** — Worker stores `execErr.Error()` directly into `job.ErrorText`. The polling endpoint returns `job.ErrorText` as `error` and unmarshaled `ResultPayload` as `result`. Archive code wraps repository and blob failures into error text and per-entry reasons with `%w` / `%v`, including lookup, read, open, mkdir, and store failures.
- **Impact** — Poll callers can receive repository prefixes, driver/provider messages, storage operation names, object-key classes, or internal path/state details that the synchronous command handler would sanitize to `internal server error`. This bypasses the API contract that infrastructure failures must not expose storage or database internals.
- **False-positive notes** — Normal command handlers still map non-command errors to HTTP 500 with sanitized text. The leak is specific to async job persistence and polling.
- **Remediation** — Split archive failures into typed command errors and infrastructure errors. Store only stable client-safe strings in `error_text` and per-entry `reason`; log wrapped backend errors separately. Make worker mark infrastructure failures with `error_text: "internal server error"` and optional internal error class, never raw `%w` output.

#### 🟡 risk: archive create and extract paths can exhaust API memory

- **Location** — `cmd/api/main.go:127`, `cmd/api/main.go:650-653`, `cmd/api/main.go:692-699`, `internal/vfs/service/archive.go:23-25`, `internal/vfs/service/archive.go:126-128`, `internal/vfs/service/archive.go:145-159`, `internal/vfs/service/archive.go:405-416`, `internal/vfs/service/archive.go:576-581`, `internal/platform/blob/s3.go:139-140`, `compose.yaml:242-253`
- **Evidence** — Upload-extract allows a 100 MiB body, parses multipart with a 100 MiB memory threshold, then reads the uploaded file into `zipData`. `CreateZip` builds the full archive in a `bytes.Buffer` and has no total output-size cap. Extraction reads staged zip blobs into memory up to `MaxZipTotalSizeBytes` (2 GiB) and reads each entry into memory up to 500 MiB. The S3 temp upload path also calls `io.ReadAll`. The API container limit is 256 MiB and `/tmp` tmpfs is 64 MiB.
- **Impact** — A caller can enqueue or upload archives that OOM the API process, kill the worker, or pin CPU and memory during compression/decompression. VFS-sourced `create_zip` can aggregate many existing files into a large in-memory zip even though individual HTTP requests are capped.
- **False-positive notes** — The upload route has `MaxBytesReader`, so direct uploads cannot exceed 100 MiB. That still approaches container memory once multipart buffers, `zipData`, S3 buffers, and zip metadata are counted. Existing VFS data and `create_zip` bypass the upload body cap.
- **Remediation** — Stream zip input and output instead of using `bytes.Buffer` and `io.ReadAll`. Lower upload and multipart memory caps below container limits, or increase container memory with bounded concurrency. Enforce total source bytes, total output bytes, entry-name length, result-payload size, and per-job CPU/time limits. Make blob `TempUpload` stream to S3 instead of buffering whole readers.

### Low

#### 🟡 risk: zip dot-segment entries are normalized before rejection

- **Location** — `internal/vfs/service/archive.go:289-299`, `internal/vfs/service/archive.go:365-370`
- **Evidence** — Extraction calls `filepath.Clean(f.Name)` before checking for traversal and dot segments. Entries such as `safe/../evil.txt` or `safe/./evil.txt` normalize to `evil.txt` or `safe/evil.txt`, pass the current traversal check, and then are used to build the destination VFS path.
- **Impact** — This does not escape the VFS destination directory because `path.Validate` still checks the final path. It does bypass the documented dot-segment rejection and lets an archive place files in a different subpath than the raw entry name indicates.
- **False-positive notes** — Above-root traversal and absolute paths are still rejected after cleaning, and extraction writes to the VFS, not the host filesystem. Risk is policy bypass and confusing placement, not classic host zip-slip.
- **Remediation** — Validate the raw ZIP entry name as POSIX path text before cleaning: reject empty names, absolute names, exact `.` or `..` segments, and any segment containing `/./` or `/../` semantics. Use `path.Clean` from the standard `path` package after raw validation, not OS-specific `filepath.Clean`. Add tests for `safe/../evil.txt`, `safe/./evil.txt`, `/abs.txt`, `../escape.txt`, and backslash-containing names.

#### 🟡 risk: create_zip on root emits an absolute zip entry

- **Location** — `internal/vfs/service/archive.go:118-119`, `internal/vfs/service/archive.go:133-136`, `internal/vfs/service/archive.go:214-216`
- **Evidence** — Directory zips append the source node itself. For source `/`, `computeZipRelPath` returns `node.Name`, which is empty for the root node. The directory header then uses `relPath + "/"`, producing a ZIP entry named `/`.
- **Impact** — Internal extraction rejects absolute entries, but downloaded archives from `create_zip` can contain an absolute-path entry when source is root. Unsafe external unzip tools can mishandle absolute entries, and consumers get an archive that violates the same path-safety rules enforced on import.
- **False-positive notes** — Non-root sources produce relative names, and the internal extractor rejects `/`. Risk is limited to `create_zip` with source `/` and external consumers of the resulting archive.
- **Remediation** — Skip emitting the source root directory entry when source is `/`, or encode it as a safe relative prefix. Add a regression test that every generated zip entry is relative and contains no dot segments.

## Remediation timeline

1. Fix stale job reclaim, per-job timeout, and durable staging cleanup before enabling archive jobs outside controlled tests.
2. Sanitize async error persistence and poll responses before exposing job polling to callers.
3. Replace full-buffer zip/blob handling with streaming and strict total-size caps before accepting large archives.
4. Reject raw dot-segment ZIP entries before cleaning.
5. Stop root `create_zip` from emitting absolute entries.

## Validation notes

- Add worker tests for expired `running` reclaim, crash/restart simulation, per-job timeout, and temp blob cleanup retry.
- Add polling tests that forced repository/blob failures return only sanitized client text.
- Add memory-limit tests or bounded integration tests for 100 MiB uploads, large VFS-sourced zips, high entry counts, long entry names, and compression bombs.
- Add zip safety tests for raw dot segments and root-source generated archives.
- Run unit tests, feature tests with `ARCHIVE_JOBS_ENABLED=true`, and Compose readiness after remediation.

## Update: 2026-06-12 remediation re-review by security-review-specialist

### Prior finding status

- Running archive jobs are never reclaimed and can orphan staged blobs (medium): partially mitigated — `internal/vfs/repository/jobs_postgres.go:70-71` now reclaims expired `running` jobs, and `internal/vfs/service/archive_worker.go:118-121` adds per-job timeout. Still open at low for non-durable temp cleanup and retry/idempotency gaps: `internal/vfs/service/archive.go:619-622` only logs failed `AbortTemp`, `internal/vfs/service/archive.go:601-605` returns on staging-blob open errors before cleanup, and `migrations/00002_vfs_jobs.sql:6-17` has no attempt count or cleanup state.
- Async job polling exposes raw worker and backend errors (medium): fixed — `internal/vfs/service/archive_worker.go:90` stores `sanitizeError(execErr)`, `internal/vfs/service/archive_worker.go:163-175` passes through only typed `CommandError` text and maps other errors to `"internal server error"`, and `cmd/api/main.go:612-616` maps polling DB failures to sanitized 500 responses.
- Archive create and extract paths can exhaust API memory (medium): partially mitigated but still open — limits were lowered to 64 MiB at `internal/vfs/service/archive.go:20-26`, but `create_zip`, VFS-sourced `extract_zip`, upload staging, and S3 temp upload still use full in-memory buffers.
- Zip dot-segment entries are normalized before rejection (low): partially mitigated — raw validation was added at `internal/vfs/service/archive.go:299-309`, but trailing dot segments such as `safe/.` still pass `isValidZipEntryName` because `internal/vfs/service/archive.go:478-483` checks prefix and interior dot segments but not `HasSuffix("/.")` or `HasSuffix("/..")`.
- `create_zip` on root emits an absolute zip entry (low): fixed — `internal/vfs/service/archive.go:133-137` skips the root container entry when the relative name is empty, and `internal/vfs/service/archive_test.go:1490-1528` checks generated entries are not absolute.

### Current residual findings by severity

#### Medium

##### 🟡 risk: archive jobs still use full-buffer ZIP and blob paths

- **Location** — `cmd/api/main.go:650-653`, `cmd/api/main.go:692-703`, `internal/vfs/service/archive.go:126-177`, `internal/vfs/service/archive.go:254-260`, `internal/vfs/service/archive.go:406-439`, `internal/vfs/service/service.go:1714-1729`, `internal/platform/blob/s3.go:139-160`, `compose.yaml:242-253`
- **Problem** — Upload-extract parses up to 100 MiB multipart bodies, then reads the ZIP into `zipData`. `StageUploadedZipBlob` and S3 `TempUpload` buffer again. `CreateZip` builds the entire output in `bytes.Buffer`, reads each source file fully, and has no total source/output byte cap. VFS-sourced `extract_zip` reads blob-backed files through `readNodeData`, which can buffer up to `maxSourceBlobBytes` (500 MiB), before ZIP validation. The API container still has 256 MiB memory and 64 MiB `/tmp`.
- **Scope** — Deployments with `ARCHIVE_JOBS_ENABLED=true`; caller needs access to command or upload routes.
- **Exploitability** — Moderate. A caller can enqueue `create_zip` over many existing VFS files or extract a large VFS-stored zip using normal API calls. Direct upload is capped lower than before, but still causes multiple in-process copies near container limits.
- **Impact** — API worker OOM, job starvation, failed readiness, and partial archive side effects. Availability risk remains medium when archive jobs are enabled.
- **False-positive notes** — Upload body and uncompressed limits now reduce direct zip-bomb blast radius. They do not bound aggregate `create_zip` output, VFS-sourced compressed bytes, S3 temp-upload buffering, or concurrent buffer copies.
- **Remediation** — Stream ZIP creation and extraction. Add hard total source bytes and output bytes for `create_zip`. Reject VFS ZIP blobs above `MaxZipTotalSizeBytes` before full read. Make `TempUpload` stream to S3 or spill to bounded temp storage. Lower multipart memory below container headroom or raise container memory with worker concurrency limits.

#### Low

##### 🟡 risk: upload-extract temp cleanup remains best effort

- **Location** — `internal/vfs/service/archive.go:601-605`, `internal/vfs/service/archive.go:619-622`, `cmd/api/main.go:733-736`, `migrations/00002_vfs_jobs.sql:6-17`
- **Problem** — Cleanup is still tied to one request/job execution path. If staging-blob open fails, extraction returns before aborting the temp token. If abort fails after extraction, the code logs only. Job schema has no attempt count, cleanup state, or sweeper cursor.
- **Scope** — Upload-extract jobs only, with `ARCHIVE_JOBS_ENABLED=true`.
- **Exploitability** — Low direct exploitability; needs blob/backend failure, worker timeout/cancel, or process crash. Malicious users can increase likelihood by submitting many upload-extract jobs.
- **Impact** — Temp blob accumulation and repeated retry side effects. Storage cost/availability risk; no direct data exposure found.
- **False-positive notes** — Expired `running` jobs are now reclaimed, and successful retry can clean the temp token. The residual issue is lack of durable cleanup when cleanup itself fails or job failure occurs before cleanup.
- **Remediation** — Add durable cleanup records or job fields for staging token, cleanup status, attempt count, and last error class. Abort temp blobs with a fresh cleanup context. Add a sweeper that retries aborts and expires unrecoverable staging tokens.

##### 🟡 risk: trailing dot-segment ZIP entries still bypass raw-name policy

- **Location** — `internal/vfs/service/archive.go:299-309`, `internal/vfs/service/archive.go:462-485`, `internal/vfs/service/archive.go:374-379`
- **Problem** — `isValidZipEntryName` rejects exact `.` / `..`, `./`, `../`, and interior `/./` or `/../`, but misses trailing `/.` and `/..` segments. Entry `safe/.` passes raw validation, is normalized by `path.Clean` to `safe`, and then writes to the cleaned destination path.
- **Scope** — `extract_zip` and upload-extract jobs with attacker-controlled archive names.
- **Exploitability** — Low. A crafted ZIP can create a file at a normalized path different from the raw entry name, but cannot escape the destination directory because final VFS path validation still runs.
- **Impact** — Documented traversal/dot-segment rejection can be bypassed for suffix forms. This can confuse audit/result output and place files under a different name than the raw ZIP entry suggests.
- **False-positive notes** — Classic host zip-slip was not found. Writes go through VFS path validation, and `safe/../evil.txt` plus `safe/./evil.txt` are now rejected.
- **Remediation** — In `isValidZipEntryName`, reject `strings.HasSuffix(raw, "/.")` and `strings.HasSuffix(raw, "/..")`. Prefer segment-based validation: split raw name on `/` and reject any segment equal to `.` or `..` before `path.Clean`.

### New findings

No new independent vulnerability added to this review thread. Residual items above are continuations of prior findings.

### New validation notes

Manual source and diff re-review only. Used `git status`, `git diff`, direct source reads, and targeted grep. No Docker, scanners, application network probes, or active tests were run. External network was used only to sync Markdown lint config per repository workflow. Retest with large VFS-sourced `create_zip`, large VFS ZIP extraction, forced `AbortTemp` failure, worker crash/retry, and ZIP entries `safe/.`, `safe/..`, `safe/./x`, and `safe/../x`.

## Update: 2026-06-12 final security re-review by security-review-specialist

### Prior residual finding status

- Memory/resource exhaustion from full-buffer archive paths (medium): partially mitigated; still open at medium — upload body and multipart limits now align to 64 MiB at `cmd/api/main.go:127` and `cmd/api/main.go:649-698`; `create_zip` now rejects total source bytes over 64 MiB at `internal/vfs/service/archive.go:127-137`; `extract_zip` now rejects VFS ZIP metadata over 64 MiB before read at `internal/vfs/service/archive.go:267-278`. Residual risk remains because ZIP creation, upload staging, extraction, per-entry blob storage, and S3 temp upload still make full in-memory copies at `internal/vfs/service/archive.go:139-189`, `cmd/api/main.go:692-703`, `internal/vfs/service/archive.go:424-457`, `internal/vfs/service/archive.go:594-605`, and `internal/platform/blob/s3.go:139-160`, while the API container remains capped at 256 MiB in `compose.yaml:242-253`.
- Temp cleanup reliability (low): partially mitigated; still open at low — `ExtractZipFromBlob` now defers cleanup before validation/open at `internal/vfs/service/archive.go:611-624`, and cleanup now uses a fresh 10-second background context at `internal/vfs/service/archive.go:642-649`. Residual risk remains because failed `AbortTemp` is still log-only, and `migrations/00002_vfs_jobs.sql:6-17` has no durable cleanup state, attempt count, or retry/sweeper cursor.
- Trailing dot-segment raw-name validation (low): fixed — `isValidZipEntryName` now splits raw ZIP names and rejects any segment exactly `.` or `..` at `internal/vfs/service/archive.go:480-499`, which covers `safe/.`, `safe/..`, `safe/./x`, and `safe/../x` before `path.Clean` runs.

### Current residual findings by severity

#### Medium

##### 🟡 risk: bounded but still full-buffer archive processing can OOM the API

- **Location** — `cmd/api/main.go:127`, `cmd/api/main.go:649-703`, `internal/vfs/service/archive.go:127-189`, `internal/vfs/service/archive.go:267-278`, `internal/vfs/service/archive.go:424-457`, `internal/vfs/service/archive.go:594-605`, `internal/vfs/service/service.go:1714-1729`, `internal/platform/blob/s3.go:139-160`, `compose.yaml:242-253`
- **Problem** — Runtime now caps archive inputs to 64 MiB, but a single request/job can still hold multiple 64 MiB buffers: multipart memory, `zipData`, `bytes.Buffer` ZIP output, per-entry `entryData`, and S3 `TempUpload`'s own `io.ReadAll` buffer. `create_zip` also reads source file data before writing it into another in-memory ZIP buffer. This can exceed the 256 MiB API container limit once Go heap overhead and AWS SDK buffers are included.
- **Scope** — Deployments with `ARCHIVE_JOBS_ENABLED=true`; reachable through `create_zip`, `extract_zip`, or upload-extract routes.
- **Exploitability** — Moderate. Caller can submit a near-64 MiB ZIP upload, extract a near-64 MiB VFS ZIP, or create a ZIP from near-64 MiB of VFS data. No auth layer exists in the app, though Compose binds host port to loopback by default.
- **Impact** — API process OOM, worker starvation, failed readiness, and partial archive side effects. Availability risk remains medium when archive jobs are enabled.
- **False-positive notes** — This is no longer unbounded 500 MiB/2 GiB behavior. The 64 MiB caps and per-job timeout reduce blast radius. Remaining issue is stacked full-buffer copies under a 256 MiB container, not path traversal or data exposure.
- **Remediation** — Stream ZIP create/extract and blob temp uploads. Avoid `bytes.Buffer` for full archives and avoid `io.ReadAll` for S3 `TempUpload`. Lower route/multipart/archive caps below container headroom, add worker/request concurrency limits, or raise API memory with documented sizing. Enforce output ZIP size while streaming.

#### Low

##### 🟡 risk: upload-extract temp cleanup is still best-effort only

- **Location** — `internal/vfs/service/archive.go:611-624`, `internal/vfs/service/archive.go:642-649`, `cmd/api/main.go:733-736`, `migrations/00002_vfs_jobs.sql:6-17`
- **Problem** — Cleanup now runs on validation/open/read/extract failure and ignores caller cancellation, but failed cleanup is still only logged. There is no durable cleanup queue, attempt count, last-error state, or sweeper. If `AbortTemp` fails, or the process exits before the deferred cleanup runs, a temp blob can remain.
- **Scope** — Upload-extract jobs only, with `ARCHIVE_JOBS_ENABLED=true`.
- **Exploitability** — Low. Requires blob/backend failure, process kill, or repeated attacker uploads that hit cleanup failure windows.
- **Impact** — Temp blob accumulation and storage pressure. No direct confidentiality/integrity impact found.
- **False-positive notes** — Main leak path from open/validation failure was fixed by the early defer. Expired running job reclaim can retry jobs and successful retry can clean still-present temp blobs. Remaining risk is failed or skipped cleanup with no durable retry.
- **Remediation** — Add durable cleanup metadata or a separate cleanup table keyed by staging token. Record cleanup attempts and last failure class. Run a sweeper that retries `AbortTemp` with backoff and expires old temp tokens. Consider making blob storage enforce lifecycle expiration for `tmp/` keys.

### Fixed findings

- Trailing dot-segment raw-name validation: fully resolved in current source by segment-based rejection at `internal/vfs/service/archive.go:493-498`. Add explicit tests for `safe/.` and `safe/..` if not already covered by existing dot-segment tests.

### New findings

No new independent vulnerability added to this review thread. Documentation note only: `README.md:64-65` now says upload-extract is 64 MiB, while `docs/api.md:736-739` still says 100 MiB. That mismatch is not a security vulnerability because runtime enforces 64 MiB, but docs should be corrected to avoid unsafe client/operator assumptions.

### New validation notes

Manual source and diff re-review only. Used `git status`, `git diff`, direct source reads, and targeted grep. No Docker, scanners, application network probes, or active tests were run. External network was used only to sync Markdown lint config per repository workflow. Retest with near-64 MiB upload/extract/create_zip workloads under Compose memory limits, forced S3 `AbortTemp` failures, process-kill cleanup windows, and ZIP names `safe/.`, `safe/..`, `safe/./x`, and `safe/../x`.

## Update: 2026-06-12 focused text-storage re-review by security-review-specialist

### Prior residual finding status

- Memory/resource exhaustion from full-buffer archive paths (medium): still open at medium, with added read/search surface — extracted UTF-8 entries now avoid blob upload but are copied into DB text rows via `string(data)` at `internal/vfs/service/archive.go:592-600`. `read_file` and `grep` then operate over full `ContentText` strings at `internal/vfs/service/service.go:148` and `internal/vfs/service/service.go:1045`, so near-64 MiB extracted text files can still drive heap and DB pressure.
- Temp cleanup reliability (low): unchanged; still open at low — text/blob storage split does not change `ExtractZipFromBlob` cleanup behavior at `internal/vfs/service/archive.go:689-728`.
- Trailing dot-segment raw-name validation (low): unchanged; fixed — segment-based raw-name validation remains at `internal/vfs/service/archive.go:481-500`.

### Current focused findings by severity

#### Medium

##### 🟡 risk: extracted text rows extend archive resource risk into `read_file` and `grep`

- **Location** — `internal/vfs/service/archive.go:425-458`, `internal/vfs/service/archive.go:592-610`, `internal/vfs/service/service.go:127-148`, `internal/vfs/service/service.go:966-1045`
- **Problem** — Extraction still reads each entry fully into `entryData`, then text entries are copied again into `ContentText` with `string(data)`. Those DB-backed text rows can be up to `MaxZipEntrySizeBytes` / `MaxZipTotalSizeBytes` (64 MiB). Later `read_file` and `grep` use full `ContentText` and `splitLines` rather than streaming or bounded slicing.
- **Scope** — Deployments with `ARCHIVE_JOBS_ENABLED=true`; attacker needs access to upload-extract or `extract_zip`, then `read_file` or `grep`.
- **Exploitability** — Moderate. A caller can import a near-64 MiB valid UTF-8 file with no NUL bytes, then issue `read_file` or `grep` to force large DB row reads and line splitting. Repeated archive jobs can accumulate many large text rows under one subtree.
- **Impact** — API heap pressure, DB memory/IO pressure, slow grep/read responses, and possible worker or request OOM. Severity remains medium because feature is disabled by default and sizes are capped, but the new storage split adds runtime paths beyond extraction itself.
- **False-positive notes** — Valid UTF-8/no-NUL detection is conservative for binary rejection and does not create path traversal or code execution. Risk is availability from large accepted text, not text parsing exploitability.
- **Remediation** — Add lower per-text-entry cap for DB `ContentText`, separate from binary/archive caps. Stream or chunk `read_file` and `grep` from DB instead of loading/splitting full strings. Consider storing large text entries as blobs with a text index/preview, or reject extracted text rows above the normal command body/text size budget.

#### Low

##### 🟡 risk: extension-first MIME assignment can make binary blobs look text-readable

- **Location** — `internal/vfs/service/archive.go:606-610`, `internal/vfs/service/archive.go:613-650`, `internal/vfs/service/archive.go:654-663`, `internal/vfs/service/service.go:144-148`, `internal/vfs/service/service.go:1036-1045`, `internal/vfs/service/service.go:1169-1177`
- **Problem** — `isTextContent` correctly sends invalid UTF-8 or NUL-containing entries to blob storage, but `detectMIMEType` returns text-like MIME from extension first (`.txt`, `.json`, `.xml`, etc.) even for data that failed the text heuristic. `isBinaryNode` treats blob-backed nodes with text/json/xml MIME as non-binary when `ContentText` is empty, so `read_file` returns empty text and `grep` silently scans empty content instead of reporting/skipping binary.
- **Scope** — Extracted ZIP entries with text-like extensions but binary/NUL/invalid-UTF-8 content.
- **Exploitability** — Low. Caller can craft `evil.txt` or `data.json` containing binary bytes. This does not expose secrets or execute code, but it can fool downstream agents/tools that rely on `read_file`/`grep` to validate extracted content.
- **Impact** — Content confusion and integrity risk: binary payload remains downloadable through blob-backed binary access while text commands show empty or editable `ContentText`. Automated review/search can miss malicious or unexpected bytes.
- **False-positive notes** — The bytes are not ingested into `ContentText`; the heuristic prevents unsafe UTF-8 conversion. The bug is MIME/classification mismatch after the binary fallback.
- **Remediation** — When `!isTextContent(data)`, force blob node MIME to binary-safe values for text-like extensions, or make `isBinaryNode` return true for any node with `BlobID != nil && ContentText == ""`. Add tests for NUL-containing and invalid-UTF-8 `.txt`, `.json`, and `.xml` extracted entries proving `read_file` returns the binary-file error and `grep` skips them.

### New findings

Added one new low content-confusion finding. The medium resource finding is a changed scope of the prior archive memory/resource finding, not a separate class.

### New validation notes

Manual focused source/diff review only. Reviewed `archive.go`, `read_file`, `grep`, `isBinaryNode`, MIME detection, and text-detection tests. No Docker, scanners, app network probes, or active tests were run. Retest with valid UTF-8 64 MiB text entries, many extracted text rows under one subtree, NUL-containing `.txt`, invalid-UTF-8 `.json`, and text content using binary-looking extensions such as `.pdf`/`.svg`.

## Update: 2026-06-12 archive document text ingestion final review by security-review-specialist

### Prior residual finding status

- Memory/resource exhaustion from full-buffer archive paths (medium): still open at medium, scope expanded — document extraction adds more full-buffer copies and allows up to 100 MiB extracted text from a single document. Evidence: API-side multipart/response buffering at `internal/converter/client.go:308-340`, sidecar source/output buffering at `cmd/converter/main.go:283-304` and `cmd/converter/main.go:579-642`, blob plus text persistence at `internal/vfs/service/archive.go:651-700`, and text consumers at `internal/vfs/service/service.go:144-148` / `internal/vfs/service/service.go:1032-1045`.
- Temp cleanup reliability (low): unchanged; still open at low — document text ingestion does not change upload temp cleanup at `internal/vfs/service/archive.go:797-835`.
- Trailing dot-segment raw-name validation (low): unchanged; fixed — raw segment validation remains at `internal/vfs/service/archive.go:482-501`.
- Extension-first MIME assignment can make binary blobs look text-readable (low): fixed — `internal/vfs/service/service.go:1169-1177` now treats any blob-backed node with empty `ContentText` as binary, regardless of MIME.

### Current findings by severity

#### Medium

##### 🟡 risk: document text extraction adds unbounded process-output buffering before persistence

- **Location** — `cmd/converter/main.go:245-280`, `cmd/converter/main.go:283-304`, `cmd/converter/main.go:579-642`, `internal/converter/client.go:308-340`, `internal/converter/client.go:343-362`, `internal/vfs/service/archive.go:651-700`, `internal/vfs/service/service.go:144-148`, `internal/vfs/service/service.go:1032-1045`, `compose.yaml:181-192`, `compose.yaml:242-253`
- **Problem** — Archive extraction reads each document entry into memory, uploads the original blob, builds a full multipart request to the converter, the sidecar reads the multipart file into memory, writes a temp copy, then captures `pdftotext` or `pandoc` stdout into `bytes.Buffer`. The 100 MiB text cap is checked only after the child process exits. Accepted output is read back into API memory and copied again into `ContentText`. `read_file` and `grep` later load/split that full text. The API container is still capped at 256 MiB; converter is 1 GiB with 256 MiB `/tmp`.
- **Scope** — Deployments with `ARCHIVE_JOBS_ENABLED=true` and `CONVERTER_URL` configured; triggered by extracted `.pdf`, `.docx`, `.odt`, `.rtf`, or `.xlsx` entries.
- **Exploitability** — Moderate. Caller can upload a ZIP containing a document near the converter 50 MiB body cap whose extracted text is large, or many documents whose extracted text persists as large DB rows. No app auth exists, though Compose exposes API only on loopback by default.
- **Impact** — API/converter OOM, worker starvation, DB row bloat, slow `read_file`/`grep`, and partial extraction side effects. Severity remains medium because feature is off by default and request/job timeouts exist, but latest document text ingestion increases memory copies and stored text size beyond the 64 MiB archive entry cap.
- **False-positive notes** — No shell injection or host path traversal found in the PDF path: `pdftotext` is invoked with argv, `srcFmt` is allowlisted before use, temp paths are created under `MkdirTemp`, converter runs non-root, read-only, with `/tmp` tmpfs and no host port. Risk is availability/resource exhaustion.
- **Remediation** — Stream child stdout through `io.LimitReader(max+1)` and kill/reject as soon as the cap is crossed. Cap extracted text at or below archive text limits before returning it to API. Avoid API-side full multipart/response copies for extraction. Add a smaller `MaxExtractedTextBytes` for DB `ContentText`, chunk or blob large extracted text, and make `read_file`/`grep` stream bounded ranges instead of full strings.

#### Low

##### 🟡 risk: blob-backed documents become editable/searchable through non-authoritative extracted text

- **Location** — `internal/vfs/service/archive.go:676-700`, `internal/vfs/service/service.go:144-148`, `internal/vfs/service/service.go:688-724`, `internal/vfs/service/service.go:1032-1045`, `internal/vfs/service/service.go:1169-1177`
- **Problem** — Documents are stored as blob-backed nodes with `ContentText` populated from extractor output. `isBinaryNode` treats any blob-backed node with non-empty `ContentText` as non-binary, so `read_file`, `grep`, and `edit_file` operate on extracted text. `edit_file` mutates `ContentText` only and leaves the original blob unchanged.
- **Scope** — Extracted archive documents where text extraction succeeds.
- **Exploitability** — Low. Caller can import a document whose visible extracted text is benign or later edit only `ContentText`, while binary download still returns the original document bytes.
- **Impact** — Integrity/content-confusion risk for agents and users: `read_file`/`grep` can diverge from the downloadable file. Security review or automation that trusts `read_file` as canonical may miss active content, attachments, scripts, or malicious bytes in the original document.
- **False-positive notes** — This appears intentional for usability and does not expose backend secrets. The risk is semantic ambiguity, not direct code execution.
- **Remediation** — Store extracted document text in a distinct `extracted_text`/preview field with metadata (`source_blob_id`, extractor, timestamp). Keep `edit_file` blocked for blob-backed nodes, or make edits create a new text file and clear `BlobID`. Make `read_file` responses clearly label extracted preview text and expose metadata showing binary source remains authoritative.

##### 🟡 risk: extracted sidecar text bypasses UTF-8 and NUL validation before DB ingestion

- **Location** — `cmd/converter/main.go:579-604`, `cmd/converter/main.go:607-642`, `internal/converter/client.go:335-340`, `internal/vfs/service/archive.go:676-700`, `internal/vfs/service/archive.go:762-772`
- **Problem** — Regular text ZIP entries must pass `isTextContent` before `ContentText` persistence, but document-extracted text from `pdftotext`/`pandoc` is assigned with `string(resp.Data)` without rechecking UTF-8 validity or NUL bytes. If an extractor emits NUL or invalid UTF-8, Postgres text insertion can fail or API text responses can contain replacement/control characters.
- **Scope** — Extracted document formats with successful sidecar response and unusual extractor output.
- **Exploitability** — Low. Requires a crafted document that makes the extraction tool emit problematic bytes, or a faulty/compromised converter sidecar.
- **Impact** — Import failure for the document entry, inconsistent `read_file`/`grep` behavior, and possible control-character confusion in client output/logs. No SQL injection or shell injection found.
- **False-positive notes** — `pdftotext` and pandoc usually emit UTF-8 text, and failed persistence rolls back the VFS node creation path. This is a robustness/security-hardening gap in the new ingestion boundary.
- **Remediation** — Reuse `isTextContent(resp.Data)` before assigning `ContentText`; reject, sanitize, or drop extracted text that contains NUL or invalid UTF-8 while preserving the blob. Consider normalizing control characters and returning extraction status in metadata.

### New findings

Added two low findings for document text semantic confusion and missing extracted-text validation. The existing medium resource finding remains medium with expanded scope due to `pdftotext`/pandoc extraction buffers.

### New validation notes

Manual source/diff re-review only. Reviewed Dockerfile dependency addition, converter extract-text endpoint, pdftotext/pandoc invocation, API converter client, archive document persistence, `isBinaryNode`, `read_file`, `grep`, and targeted tests. No Docker, scanners, application network probes, or active tests were run. Retest with large-text PDFs near the 50 MiB sidecar body cap, PDFs whose extracted text exceeds 100 MiB, extractor output containing NUL/invalid UTF-8, blob-backed PDF edits, and grep/read_file over many extracted documents.

## Update: 2026-06-12 post-hardening re-review by security-review-specialist

### Prior residual finding status

- Document/archive memory and resource exhaustion (medium): partially mitigated; still open at medium — child stdout is now read through `io.LimitReader(maxExtractTextBytes+1)` and the extraction cap was lowered to 50 MiB at `cmd/converter/main.go:30-37`, `cmd/converter/main.go:601-617`, and `cmd/converter/main.go:653-671`. Residual risk remains from full-buffer entry extraction, blob upload, multipart request/response building, DB `ContentText`, and full-string `read_file`/`grep` handling at `internal/vfs/service/archive.go:426-459`, `internal/vfs/service/archive.go:651-708`, `internal/converter/client.go:308-362`, `internal/vfs/service/service.go:144-148`, and `internal/vfs/service/service.go:1035-1049`.
- Temp cleanup reliability (low): unchanged; still open at low — upload-extract temp cleanup remains best effort at `internal/vfs/service/archive.go:804-842` with no durable cleanup state.
- Blob-backed documents editable/searchable through non-authoritative extracted text (low): partially mitigated — `edit_file` now rejects blob-backed nodes at `internal/vfs/service/service.go:688-693`. `read_file` and `grep` still use extracted `ContentText` by design; docs disclose original bytes vs extracted text at `README.md:128-132` and `docs/api.md:736-744`, so the remaining search/read semantics are accepted behavior rather than an active vulnerability.
- Extracted sidecar text bypasses UTF-8 and NUL validation before DB ingestion (low): fixed — `internal/vfs/service/archive.go:684-693` now reuses `isTextContent` before assigning `ContentText`, and invalid extracted text is dropped while preserving the blob.
- Extension-first MIME assignment can make binary blobs look text-readable (low): fixed — `internal/vfs/service/service.go:1172-1180` treats blob-backed nodes with empty `ContentText` as binary regardless of MIME.
- Trailing dot-segment raw-name validation (low): fixed — raw segment validation remains at `internal/vfs/service/archive.go:482-501`.

### Current residual findings by severity

#### Medium

##### 🟡 risk: archive document ingestion still uses stacked full buffers and large DB text rows

- **Location** — `cmd/converter/main.go:283-304`, `cmd/converter/main.go:548-577`, `cmd/converter/main.go:601-617`, `cmd/converter/main.go:653-671`, `internal/converter/client.go:308-362`, `internal/vfs/service/archive.go:426-459`, `internal/vfs/service/archive.go:651-708`, `internal/vfs/service/service.go:144-148`, `internal/vfs/service/service.go:1035-1049`, `compose.yaml:181-192`, `compose.yaml:242-253`
- **Problem** — Hardening bounds child stdout memory and lowers extracted text output to 50 MiB, but one document entry can still be held as `entryData`, S3 temp-upload data, converter multipart body, converter `sourceData`, temp file, converter stdout result, API response body, and DB `ContentText`. `read_file` and `grep` later load/split full `ContentText`. Oversized child stdout is detected only after the process closes stdout; if the child keeps writing beyond the cap, the job can still wait until context timeout.
- **Scope** — Deployments with `ARCHIVE_JOBS_ENABLED=true`; document-text path also needs `CONVERTER_URL` configured. Affects `extract_zip` and upload-extract jobs containing `.pdf`, `.docx`, `.odt`, `.rtf`, or `.xlsx`, plus direct valid UTF-8 text entries.
- **Exploitability** — Moderate. Caller can upload/extract near-cap documents or many text-heavy documents through normal archive routes. No shell injection or host path traversal found in `pdftotext`/pandoc use.
- **Impact** — API/converter OOM or timeout, worker starvation, DB row bloat, slow `read_file`/`grep`, and partial extraction side effects. Severity remains medium because archive jobs are disabled by default, caps exist, and Compose keeps API loopback-only by default.
- **False-positive notes** — PDF path safety looks sound: source format is allowlisted, command uses argv not shell, temp dir is from `MkdirTemp`, converter runs non-root/read-only with `/tmp` tmpfs, and no host port is published.
- **Remediation** — Stream API-to-converter requests and responses. Stream archive entries to blob/converter instead of `io.ReadAll`. Enforce a lower DB text cap (for example 8-16 MiB) or store large extracted text as blob/chunks. Make `read_file`/`grep` range-aware over stored text. Kill child process immediately when stdout exceeds cap; cap or concurrently drain `pdftotext` stderr as well.

#### Low

##### 🟡 risk: upload-extract temp cleanup is still best-effort only

- **Location** — `internal/vfs/service/archive.go:800-842`, `cmd/api/main.go:733-736`, `migrations/00002_vfs_jobs.sql:6-17`
- **Problem** — Staging temp blobs are aborted with a best-effort background cleanup. If `AbortTemp` fails or the process exits before deferred cleanup runs, no durable state records cleanup debt and no sweeper retries it.
- **Scope** — Upload-extract jobs with `ARCHIVE_JOBS_ENABLED=true`.
- **Exploitability** — Low. Requires blob/backend failure, process kill, or repeated uploads that hit cleanup failure windows.
- **Impact** — Temp blob accumulation and storage pressure. No direct confidentiality or integrity impact found.
- **False-positive notes** — Successful extraction and many failure paths now call cleanup; expired running jobs can be reclaimed. Remaining risk is failed/skipped cleanup with no durable retry.
- **Remediation** — Add cleanup metadata or a cleanup table keyed by staging token. Track attempts and last failure. Run a sweeper with backoff. Add storage lifecycle expiration for temp keys.

### Fixed findings

- Extracted-text validation before DB persistence: fixed at `internal/vfs/service/archive.go:684-693`.
- Edit blocking on blob-backed nodes: fixed at `internal/vfs/service/service.go:688-693`.
- Binary detection for empty extracted text: fixed at `internal/vfs/service/service.go:1172-1180`.
- Non-OCR PDF path safety: no new path or shell-injection issue found in current code.

### New findings

No new independent vulnerability added in this re-review. Existing medium resource finding remains open with reduced blast radius.

### New validation notes

Manual source/diff re-review only. Reviewed `git status`, current diffs, `Dockerfile`, `cmd/converter/main.go`, `internal/converter/client.go`, `internal/vfs/service/archive.go`, `internal/vfs/service/service.go`, docs, and targeted tests. No Docker, scanners, application network probes, or active tests were run. Retest with large stdout PDFs, oversized extraction output, invalid UTF-8/NUL extractor output, blob-backed `edit_file`, and many extracted text documents under Compose memory limits.

## Update: 2026-06-13 600 MiB archive budget review by security-review-specialist

### Prior residual finding status

- Document/archive memory and resource exhaustion (medium): worsened and escalated to high — archive caps moved to 600 MiB at `internal/vfs/service/archive.go:23-28`, upload body and multipart memory limits moved to 600 MiB at `cmd/api/main.go:124-127` and `cmd/api/main.go:649-652`, and Compose now sets `ARCHIVE_JOBS_ENABLED: true` at `compose.yaml:217-222` while the API container still declares 256 MiB memory at `compose.yaml:242-253`.
- Temp cleanup reliability (low): unchanged; still open at low — cleanup remains best-effort at `internal/vfs/service/archive.go:800-842`.
- Blob-backed document edit blocking, extracted-text validation, empty-text binary classification, and dot-segment validation: unchanged; still fixed.

### Current findings by severity

#### High

##### 🔴 bug: 600 MiB archive budget can OOM the API before job enqueue

- **Location** — `cmd/api/main.go:124-127`, `cmd/api/main.go:454-458`, `cmd/api/main.go:649-652`, `cmd/api/main.go:692-700`, `internal/vfs/service/archive.go:23-28`, `internal/vfs/service/archive.go:787-798`, `internal/platform/blob/s3.go:139-160`, `compose.yaml:217-222`, `compose.yaml:242-253`
- **Problem** — Upload-extract accepts 600 MiB bodies and passes `600 << 20` to both `MaxBytesReader` and `ParseMultipartForm`. The handler then reads the uploaded zip into `zipData`, `StageUploadedZipBlob` passes that slice to blob temp upload, and S3 `TempUpload` reads the data into another full `buf` before uploading. This stacks multiple hundreds-of-MiB buffers in the API process. Compose now enables archive jobs by default (`ARCHIVE_JOBS_ENABLED: true`) while the API service still declares only 256 MiB memory and 64 MiB `/tmp`.
- **Scope** — Compose/runtime with current `compose.yaml`, plus any deployment enabling archive jobs without increasing memory and streaming. Route: `POST /v1/filesystem/archive/jobs/upload-extract`.
- **Exploitability** — High. A caller with access to the API can send one large multipart ZIP below the advertised 600 MiB limit and crash or wedge the API during parsing/staging, before the async worker boundary. No authentication exists in the app; Compose binds to loopback, but exposed deployments inherit the unauthenticated route.
- **Impact** — Single-request denial of service, failed readiness, dropped in-flight work, and possible host memory pressure if Compose memory limits are not enforced. The prior medium availability finding becomes high because the accepted payload now exceeds the declared API memory by more than 2x before counting duplicate buffers.
- **False-positive notes** — Zip path traversal, symlink, duplicate, and dot-segment controls remain in place. This finding is resource exhaustion, not archive path escape.
- **Remediation** — Revert archive upload/extraction caps to fit runtime memory, or raise API memory and `/tmp` with measured headroom. Keep `ARCHIVE_JOBS_ENABLED` disabled by default in Compose. Set `ParseMultipartForm` memory to a small value, stream upload directly to temp blob, and avoid `io.ReadAll`/duplicate S3 buffers. Enforce worker/request concurrency limits and reject requests when memory budget is unavailable.

#### Medium

##### 🟡 risk: 600 MiB archive caps conflict with 500 MiB VFS blob read cap

- **Location** — `internal/vfs/service/archive.go:23-28`, `internal/vfs/service/archive.go:129-138`, `internal/vfs/service/archive.go:165-179`, `internal/vfs/service/archive.go:269-280`, `internal/vfs/service/service.go:1714-1729`, `internal/vfs/service/service.go:1768-1770`, `README.md:64-65`, `docs/api.md:746-804`, `docs/openapi.yml:464-477`
- **Problem** — Archive docs and limits now advertise 600 MiB per-file/total processing. VFS blob reads still use `io.LimitReader(rc, maxSourceBlobBytes)` with `maxSourceBlobBytes = 500 << 20` and do not check overflow. `create_zip` can accept a blob-backed source with `SizeBytes <= 600 MiB` but write only the first 500 MiB into the ZIP. `extract_zip` can accept a blob-backed ZIP up to 600 MiB but read a truncated 500 MiB stream and fail as invalid ZIP.
- **Scope** — `create_zip` and VFS-sourced `extract_zip` jobs with blob-backed source files between 500 MiB and 600 MiB.
- **Exploitability** — Moderate. Caller can create or select a blob-backed file in that range and request archive operations; no special privileges beyond normal VFS access are needed.
- **Impact** — Integrity and availability risk: generated archives can silently lose data, while extraction fails despite the advertised cap. Operators and clients may trust backups or migrations that are truncated.
- **False-positive notes** — This mismatch existed less visibly before, but 64 MiB archive caps stayed below the 500 MiB source-read cap. Raising archives to 600 MiB makes the mismatch reachable.
- **Remediation** — Align caps: keep `MaxZipTotalSizeBytes <= maxSourceBlobBytes`, raise `maxSourceBlobBytes` with streaming and explicit overflow checks, or make `readNodeData` read `limit+1` and return a typed oversized error instead of silent truncation. Update docs to the smallest effective cap.

#### Low

##### 🟡 risk: documentation overstates safe 600 MiB capability and default-disabled state

- **Location** — `README.md:64-65`, `README.md:103-108`, `docs/api.md:684-690`, `docs/api.md:746-804`, `docs/openapi.yml:464-477`, `compose.yaml:217-222`, `compose.yaml:242-253`
- **Problem** — README, API docs, and OpenAPI present 600 MiB as a supported/safe body and extraction limit, and say archive jobs are disabled by default. Current Compose sets `ARCHIVE_JOBS_ENABLED: true`, and the declared API memory/tmpfs budget cannot practically process a 600 MiB upload with current full-buffer code.
- **Scope** — Operators and clients using repository docs or OpenAPI to size deployments or decide safe request sizes.
- **Exploitability** — Low direct exploitability, but it increases likelihood of unsafe deployment. Operators may expose archive routes believing they are disabled by default or safe at 600 MiB.
- **Impact** — Misconfiguration, avoidable DoS, failed uploads, and false confidence in archive limits.
- **False-positive notes** — Runtime enforces numeric 600 MiB checks; issue is mismatch between documentation/config and actual resource budget, not missing enforcement.
- **Remediation** — Update docs to state practical memory requirements and streaming limitations, or lower caps to match the default Compose budget. Make Compose use `ARCHIVE_JOBS_ENABLED: "${ARCHIVE_JOBS_ENABLED:-false}"` again unless all resource/concurrency controls are added.

### Existing low finding still open

- Upload-extract temp cleanup is still best-effort only. Severity remains low, but higher accepted upload size increases storage-pressure impact if cleanup fails. Evidence remains `internal/vfs/service/archive.go:800-842` and `migrations/00002_vfs_jobs.sql:6-17`.

### New validation notes

Manual focused source/diff review only. Reviewed current uncommitted diffs, current `archive.go`, `cmd/api/main.go`, docs, OpenAPI, Compose, prior review context, S3 temp upload buffering, and `readNodeData` cap. No Docker, scanners, application network probes, or active tests were run. Retest with 256 MiB API memory, 600 MiB multipart upload, 501-600 MiB blob-backed `create_zip` source, 501-600 MiB VFS ZIP extraction, and docs/OpenAPI generated examples.

## Update: 2026-06-13 600 MiB runtime-alignment re-review by security-review-specialist

### Prior 600 MiB finding status

- 600 MiB archive budget can OOM the API before job enqueue (high): partially mitigated and downgraded to medium — Compose now defaults archive jobs off at `compose.yaml:220-223`, and the API service now declares 2 GiB memory plus 1 GiB `/tmp` at `compose.yaml:242-254`. Residual risk remains because the upload and archive paths still stack full 600 MiB buffers at `cmd/api/main.go:127`, `cmd/api/main.go:652`, `cmd/api/main.go:692-700`, `internal/vfs/service/archive.go:787-798`, `internal/vfs/service/archive.go:821-830`, and `internal/platform/blob/s3.go:139-160`.
- 600 MiB archive caps conflict with 500 MiB VFS blob read cap (medium): fixed — `maxSourceBlobBytes` now matches 600 MiB at `internal/vfs/service/service.go:1768-1770`, aligning `readNodeData` with `MaxZipTotalSizeBytes` at `internal/vfs/service/archive.go:23-28`.
- Documentation overstates safe 600 MiB capability and default-disabled state (low): partially mitigated — default-disabled docs now match Compose default at `compose.yaml:220-223`, `README.md:103-108`, and `docs/api.md:684-690`. Docs still do not state that 600 MiB depends on the raised 2 GiB API memory budget and remains full-buffered; treat as documentation caveat, not standalone current vulnerability.
- Upload-extract temp cleanup reliability (low): unchanged; still open at low — cleanup remains best-effort at `internal/vfs/service/archive.go:800-842`.

### Current residual findings by severity

#### Medium

##### 🟡 risk: 600 MiB archive processing still relies on stacked full buffers

- **Location** — `cmd/api/main.go:127`, `cmd/api/main.go:652`, `cmd/api/main.go:692-700`, `internal/vfs/service/archive.go:129-191`, `internal/vfs/service/archive.go:426-459`, `internal/vfs/service/archive.go:787-798`, `internal/vfs/service/archive.go:821-830`, `internal/platform/blob/s3.go:139-160`, `compose.yaml:220-254`
- **Problem** — Runtime alignment removed the clear 256 MiB container mismatch, but processing remains full-buffered. Upload-extract can keep multipart data, `zipData`, and S3 `TempUpload` buffer copies in the API process. Worker extraction reads the staged ZIP and each decompressed entry into memory. `create_zip` builds the full output ZIP in `bytes.Buffer` and `TempUpload` duplicates it again. One near-limit job can consume most of the 2 GiB API limit; concurrent jobs or requests can still OOM.
- **Scope** — Deployments with `ARCHIVE_JOBS_ENABLED=true`; upload-extract, VFS `extract_zip`, and `create_zip` paths with near-600 MiB inputs/outputs.
- **Exploitability** — Moderate. Archive jobs are disabled by default now, lowering default exposure. If enabled, a caller with API access can submit near-limit archives through documented routes. No app auth exists, so externally exposed deployments remain sensitive.
- **Impact** — API memory exhaustion, worker starvation, failed readiness, and partial archive effects under large or concurrent archive jobs.
- **False-positive notes** — This no longer looks like a guaranteed single-request OOM under default Compose because memory and `/tmp` were raised and the feature defaults off. Risk remains from duplicate buffers and absent concurrency/backpressure, not from traversal or command injection.
- **Remediation** — Stream uploads directly to temp blob storage with a small multipart memory budget. Make S3 `TempUpload` streaming instead of `io.ReadAll`. Stream ZIP create/extract paths and enforce byte caps while streaming. Add worker/request concurrency limits and memory-aware admission control. Document required memory per enabled archive worker.

#### Low

##### 🟡 risk: upload-extract temp cleanup is still best-effort only

- **Location** — `internal/vfs/service/archive.go:800-842`, `cmd/api/main.go:733-736`, `migrations/00002_vfs_jobs.sql:6-17`
- **Problem** — Staged temp blobs are still cleaned with a best-effort abort. Failed `AbortTemp` or process exit before deferred cleanup leaves no durable cleanup record or sweeper retry.
- **Scope** — Upload-extract jobs with `ARCHIVE_JOBS_ENABLED=true`.
- **Exploitability** — Low. Requires backend/blob cleanup failure or process termination timing, but larger accepted uploads increase storage-pressure impact.
- **Impact** — Temp blob accumulation and storage pressure. No direct confidentiality or integrity impact found.
- **False-positive notes** — Main success and error paths invoke cleanup; expired running jobs can be reclaimed. Remaining issue is failed/skipped cleanup with no durable retry.
- **Remediation** — Add durable cleanup metadata or a cleanup queue keyed by staging token. Track attempts and last failure. Run a sweeper with backoff and enforce lifecycle expiration for temp blob keys.

### Fixed findings

- 500 MiB vs 600 MiB cap conflict: fixed by `maxSourceBlobBytes = 600 << 20` at `internal/vfs/service/service.go:1768-1770`.
- Hardcoded archive enablement in Compose: fixed by `ARCHIVE_JOBS_ENABLED: ${ARCHIVE_JOBS_ENABLED:-false}` at `compose.yaml:220-223`.
- API runtime mismatch with 600 MiB cap: partially fixed by `memory: 2G` and `/tmp:...size=1G` at `compose.yaml:242-254`; residual full-buffer risk remains medium.

### Documentation notes

README, API docs, and OpenAPI now consistently describe 600 MiB limits and default-disabled archive jobs. Add an operator note that 600 MiB archive support assumes the raised Compose memory budget, no concurrent large archive jobs, and current non-streaming implementation.

### New validation notes

Manual source/diff re-review only. Reviewed current `git status`, runtime diffs, Compose, `cmd/api/main.go`, `archive.go`, `service.go`, docs, OpenAPI, S3 temp upload buffering, and prior review context. No Docker, scanners, application network probes, or active tests were run. Retest with archive jobs disabled by default, one 600 MiB upload under 2 GiB API memory, concurrent near-limit uploads/jobs, 600 MiB blob-backed `create_zip`, and 600 MiB VFS ZIP extraction.

## Update: 2026-06-13 received-status and `__MACOSX` re-review by security-review-specialist

### Prior finding status

- 600 MiB archive processing still relies on stacked full buffers (medium): still open, scope expanded — upload-extract now returns before staging finishes and keeps `zipData` in a background goroutine at `cmd/api/main.go:722-770`, while the same full-buffer upload/staging paths remain at `cmd/api/main.go:654-700`, `internal/vfs/service/archive.go:787-798`, and `internal/platform/blob/s3.go:139-160`.
- Upload-extract temp cleanup is still best-effort only (low): still open, scope expanded — new received-state staging can orphan a temp blob if the pending update fails after successful `StageUploadedZipBlob` at `cmd/api/main.go:742-766`.
- 500 MiB vs 600 MiB cap conflict: unchanged; fixed.
- Default-disabled archive jobs and 2 GiB/1 GiB Compose runtime alignment: unchanged; fixed/partially mitigated as previously noted.

### Current findings by severity

#### Medium

##### 🟡 risk: `received` jobs can get stuck forever before worker visibility

- **Location** — `cmd/api/main.go:705-720`, `cmd/api/main.go:722-770`, `internal/vfs/repository/jobs_postgres.go:64-82`, `internal/vfs/service/archive_worker.go:73-80`, `migrations/00003_job_status_received.sql:1-6`
- **Problem** — Upload-extract creates a durable job with `status = received` and empty payload, responds 202, then stages the ZIP and updates the job to `pending` in a background goroutine. The worker only claims `pending` jobs and expired `running` jobs; it never claims stale `received` jobs. If the process exits after the 202, if the goroutine panics, if staging times out, or if the update to `pending` fails, the job can remain `received` forever. The migration only adds the enum value; no sweeper or timeout moves old `received` jobs to `failed`.
- **Scope** — Upload-extract jobs only, when `ARCHIVE_JOBS_ENABLED=true`.
- **Exploitability** — Moderate. A caller can create many `received` jobs by submitting uploads; infrastructure failures, process shutdown, or resource pressure during background staging can strand them. Since the uploaded ZIP is only in heap until staging finishes, a crash before staging also means accepted upload data is lost while polling still shows non-terminal state.
- **Impact** — Stuck jobs, client hangs/poll loops, lost accepted uploads, and job table growth. If staging succeeds but `UpdateJob` to `pending` fails, the temp blob can become orphaned with no job payload reference.
- **False-positive notes** — Normal successful staging transitions to `pending`; the bug is failure-window behavior before worker ownership, not every upload.
- **Remediation** — Make the pre-pending transition durable. Options: stage the temp blob before returning 202; store a durable staging token or upload record with `received`; add `received_at`/attempt fields and a sweeper that marks stale `received` jobs failed and aborts any known temp token; use a fresh context for failure updates after staging timeout; abort temp blob if `UpdateJob` to `pending` fails.

##### 🟡 risk: upload-extract immediate ack keeps near-limit uploads in post-response goroutines

- **Location** — `cmd/api/main.go:654-700`, `cmd/api/main.go:722-770`, `internal/vfs/service/archive.go:787-798`, `internal/platform/blob/s3.go:139-160`, `internal/platform/httpserver/server.go:33-35`
- **Problem** — The handler still parses and reads the full ZIP into `zipData` before responding. After response, the goroutine retains that slice while `StageUploadedZipBlob` causes another full read/buffer in S3 temp upload. There is no staging-goroutine concurrency limit. Large uploads can therefore accumulate memory after clients receive `202 received`. Separately, the HTTP server still has `ReadTimeout: 15s` and `WriteTimeout: 30s`, so advertised 600 MiB uploads must finish very quickly; slow but legitimate uploads are cut off before acknowledgement.
- **Scope** — Upload-extract route with archive jobs enabled.
- **Exploitability** — Moderate. A caller with API access can submit near-600 MiB uploads and immediately start more once each `202` returns, while background staging still consumes memory. Slow-client timeout is mainly correctness/operator risk, not attacker advantage.
- **Impact** — API OOM or degraded readiness under concurrent accepted uploads; failed large uploads in normal networks due server timeouts.
- **False-positive notes** — Request/body lifetime is safe for correctness because the goroutine uses `zipData`, not the multipart file, after `RemoveAll`. The issue is retained heap and missing backpressure.
- **Remediation** — Stream upload directly to temp blob before ack or add a bounded staging queue with semaphore/backpressure. Make `TempUpload` streaming. Tune `ReadTimeout`/`WriteTimeout` or document required upload throughput. Reject new staging work when memory/concurrency budget is exhausted.

#### Low

##### 🟡 risk: invalid upload-extract requests no longer clean multipart temp state

- **Location** — `cmd/api/main.go:651-703`, `cmd/api/main.go:729-732`
- **Problem** — `r.MultipartForm.RemoveAll()` now runs only on the success path after the 202 response. Validation/error paths after `ParseMultipartForm` return without cleanup, including missing destination, invalid destination, too many files, wrong extension, open/read failure, oversized upload, invalid ZIP, and create-job failure.
- **Scope** — Upload-extract route with archive jobs enabled; primarily malformed or rejected multipart requests.
- **Exploitability** — Low to moderate. Repeated invalid large multipart uploads can increase temporary storage or memory pressure, depending on how `ParseMultipartForm` stores parts under the 600 MiB memory budget.
- **Impact** — `/tmp` pressure and avoidable memory retention until GC/process exit. This compounds the larger full-buffer resource finding.
- **False-positive notes** — With `ParseMultipartForm(600 << 20)` many near-limit file parts may stay in memory rather than disk, but Go docs still require `RemoveAll` for parsed multipart temp files.
- **Remediation** — Restore a defer immediately after successful `ParseMultipartForm`: `defer r.MultipartForm.RemoveAll()`. If success path needs cleanup before goroutine start, still defer for early returns and call `RemoveAll` explicitly before staging.

### `__MACOSX` validation notes

No new security vulnerability found in `__MACOSX` handling. Raw name validation runs before skip at `internal/vfs/service/archive.go:319-335`, so traversal under `__MACOSX` is still rejected. Skipping metadata/resource fork entries is safer than extracting them into VFS. Minor correctness note: results mark these entries as `Status: "rejected"` with reason `"macosx resource"` at `internal/vfs/service/archive.go:330-335`, while docs say skipped/ignored at `docs/api.md:812-815`; align result wording if clients distinguish rejection from benign skip.

### Documentation notes

Docs accurately describe the new `received` lifecycle at `docs/api.md:694-700` and `docs/api.md:750-780`. Add operator caveats that `received` is not worker-owned, stale `received` jobs require cleanup, and 600 MiB uploads must fit current HTTP read/write timeout and memory/backpressure limits.

### New validation notes

Manual source/diff review only. Reviewed `git status`, focused diffs, `cmd/api/main.go`, `archive.go`, `archive_worker.go`, `jobs.go`, `jobs_postgres.go`, migration 00003, `httpserver/server.go`, docs, and targeted tests for `received`/`__MACOSX` behavior. No Docker, scanners, application network probes, or active tests were run. Retest with process kill after `202 received`, staging timeout, DB update failure after `StageUploadedZipBlob`, invalid large multipart requests, concurrent near-limit uploads, slow 600 MiB upload under `ReadTimeout`, and `__MACOSX` archives containing traversal-like and duplicate entries.

## Update: 2026-06-13 system-metadata ignore re-review by security-review-specialist

### Prior finding status

- `received` jobs can get stuck before worker visibility (medium): unchanged; still open. The system-metadata ignore change does not alter job lifecycle, staging, or worker claim behavior.
- Upload-extract immediate ack retains near-limit uploads in post-response goroutines (medium): unchanged; still open. The ignore change runs during extraction after staging and does not reduce full-buffer upload/staging memory.
- Invalid upload-extract requests do not clean multipart temp state (low): unchanged; still open.
- Prior `__MACOSX` wording mismatch: fixed. Code now marks ignored metadata as `Status: "skipped"` at `internal/vfs/service/archive.go:374-380`, and docs describe skipped metadata at `README.md:64`, `README.md:128`, `docs/api.md:814`, and `docs/openapi.yml:478-480`.

### Current focused findings by severity

#### Low

##### 🟡 risk: basename denylist can silently drop user-authored files

- **Location** — `internal/vfs/service/archive.go:40-46`, `internal/vfs/service/archive.go:59-69`, `internal/vfs/service/archive.go:374-380`, `README.md:64`, `README.md:128`, `docs/api.md:814`
- **Problem** — Metadata filtering skips any entry whose basename equals `.DS_Store`, `Thumbs.db`, or `desktop.ini`, and skips any basename beginning with `._`, anywhere in the archive tree. That is safe for normal OS-generated metadata, but also drops legitimate user-authored files with those exact names, such as test fixtures, malware-analysis samples, forensic datasets, or intentionally archived Windows/macOS config files. The job result marks them skipped, but the import succeeds and no VFS file is created.
- **Scope** — `extract_zip` and upload-extract jobs with archive jobs enabled.
- **Exploitability** — Low. A malicious archive author can hide content from extraction by naming it like metadata, or an operator can lose legitimate files from trusted archives. No path escape or code execution found.
- **Impact** — Data loss and audit/search blind spots. Security tooling using extracted VFS content could miss intentionally named files.
- **False-positive notes** — Useful dotfiles remain extractable: tests cover `.env`, `.gitignore`, `.editorconfig`, `.dockerignore`, `.gitattributes`, `.github/...`, and `.vscode/...` at `internal/vfs/service/archive_test.go:2452-2556`. The behavior is documented, so surprise risk is lower for operators who read docs.
- **Remediation** — Make metadata skipping configurable, or add a strict mode that reports metadata matches as rejected failures instead of successful skips. Consider path-context-aware rules: skip `__MACOSX/` and AppleDouble siblings by default, but require explicit opt-in for basename-only skips outside known OS metadata locations. Include skipped-entry count and names prominently in job summaries.

##### 🟡 risk: system-directory ignore rules are root-only while file rules are basename-wide

- **Location** — `internal/vfs/service/archive.go:31-38`, `internal/vfs/service/archive.go:52-56`, `internal/vfs/service/archive.go:59-69`, `docs/api.md:814`, `docs/openapi.yml:478-480`
- **Problem** — Directory metadata rules only match `name == prefix` or `strings.HasPrefix(name, prefix+"/")`, so `bundle/.Spotlight-V100/store.db`, `bundle/.Trashes/501/file`, and `bundle/.fseventsd/event` are extracted if the archive wraps content in a top-level folder. File metadata rules are basename-wide. This asymmetry can surprise operators who expect all listed OS metadata entries to be skipped.
- **Scope** — `extract_zip` and upload-extract jobs importing archives with a top-level wrapper directory.
- **Exploitability** — Low. An attacker can place metadata-looking directories below a wrapper to bypass the ignore rule. Impact depends on downstream trust in skipped-metadata semantics.
- **Impact** — Hidden metadata can still be imported, searched, and exposed through VFS if nested under a wrapper. This is correctness and potential data-exposure risk, not a traversal bypass.
- **False-positive notes** — Raw traversal validation runs before metadata checks at `internal/vfs/service/archive.go:363-372`, so nested names still cannot escape destination. Some nested `.Trashes` or `.Spotlight-V100` directories may be legitimate project data; root-only matching avoids over-skipping those.
- **Remediation** — Decide and document policy. If goal is to ignore OS metadata anywhere, match path segments for listed metadata directories. If goal is root-only, update docs to say only root-level `__MACOSX/`, `.Spotlight-V100/`, `.Trashes/`, and `.fseventsd/` directories are skipped, while basename-only files are skipped anywhere.

### Validation notes

No new high or medium vulnerability found from the metadata denylist itself. Prior medium upload/staging lifecycle and buffering findings remain unchanged. Manual source/diff review only; reviewed `archive.go`, unit tests, feature test, docs, OpenAPI, and prior review context. No Docker, scanners, application network probes, or active tests were run. Retest with archives containing legitimate `Thumbs.db`, `desktop.ini`, `.DS_Store`, `._example`, useful dotfiles, and nested `bundle/.Spotlight-V100/`, `bundle/.Trashes/`, and `bundle/.fseventsd/` paths.

## Update: 2026-06-13 nested metadata ignore re-review by security-review-specialist

### Prior metadata finding status

- System-directory ignore rules are root-only while file rules are basename-wide (low): fixed — `IsIgnoredArchiveSystemEntry` now splits cleaned paths and matches ignored directory names as exact path segments anywhere in the tree at `internal/vfs/service/archive.go:52-63`. Tests cover wrapped and deeply nested `__MACOSX`, `.Spotlight-V100`, `.Trashes`, and `.fseventsd` paths at `internal/vfs/service/archive_test.go:2371-2379` and `internal/vfs/service/archive_test.go:2515-2529`.
- Basename denylist can silently drop user-authored files (low): unchanged; still open as data-loss caveat — basename-wide matching remains for `.DS_Store`, `Thumbs.db`, `desktop.ini`, and `._*` at `internal/vfs/service/archive.go:65-75`.
- Useful dotfiles remain extractable: unchanged; verified by tests for `.env`, `.gitignore`, `.editorconfig`, `.dockerignore`, `.gitattributes`, `.github/...`, and `.vscode/...` at `internal/vfs/service/archive_test.go:2547-2555`.
- Broader archive findings (`received` lifecycle, post-response buffering, multipart cleanup): unchanged; no severity or scope change from metadata-ignore fix.

### Current metadata findings by severity

#### Low

##### 🟡 risk: basename denylist can still skip legitimate user files

- **Location** — `internal/vfs/service/archive.go:40-46`, `internal/vfs/service/archive.go:65-75`, `internal/vfs/service/archive.go:380-386`, `README.md:64`, `README.md:128`, `docs/api.md:814`, `docs/openapi.yml:478-482`
- **Problem** — The extraction policy still skips any basename equal to `.DS_Store`, `Thumbs.db`, or `desktop.ini`, plus any basename starting with `._`, anywhere in the archive tree. This is intended for OS metadata, but can skip legitimate user-authored files with those exact names. The archive job succeeds and reports skipped entries, but no VFS node is created.
- **Scope** — `extract_zip` and upload-extract jobs with archive jobs enabled.
- **Exploitability** — Low. Archive author can hide content from extraction by using metadata-like names; trusted archives can lose intended files during import.
- **Impact** — Data loss and audit/search blind spots for forensic datasets, fixtures, malware-analysis samples, or intentionally preserved platform files.
- **False-positive notes** — No traversal, symlink, or dot-segment bypass found. Useful dotfiles remain extractable. Directory metadata matching now works for nested path segments, so prior root-only bypass is fixed.
- **Remediation** — Keep skip policy documented, and consider making it configurable. Add strict mode that fails the job when metadata-named files are present, or a preserve-metadata mode for forensic/import use. Include skipped-entry count and names in job summary so clients do not miss dropped files.

### Validation notes

No new high or medium vulnerability found. Manual source/diff review only; reviewed `archive.go`, archive unit tests, feature test references, README, API docs, OpenAPI, and prior review context. No Docker, scanners, application network probes, or active tests were run. Retest with wrapped metadata directories (`bundle/.Spotlight-V100/...`, `a/b/c/__MACOSX/...`), useful dotfiles, and legitimate user files named `.DS_Store`, `Thumbs.db`, `desktop.ini`, and `._example`.

## Update: 2026-06-13 broader archive stale-finding refresh by security-review-specialist

### Prior broader finding status

- `received` jobs can get stuck before worker visibility (medium): partially mitigated and no longer a permanent stuck-job finding under an active worker — `ClaimNextPending` now reclaims stale `received` jobs older than 5 minutes at `internal/vfs/repository/jobs_postgres.go:75-83`, and staging failure/pending updates use fresh contexts at `cmd/api/main.go:756-780`. Residual low risk remains because the reclaimed job has empty payload and fails without a staging token; if staging succeeded but the pending update failed, the temp blob is not aborted and the worker cannot discover that token.
- Upload-extract immediate ack keeps near-limit uploads in memory after response (medium): still open at medium, partially mitigated — `internal/platform/httpserver/server.go:33-35` now uses 15-minute read/write timeouts, so the prior 15-second slow-upload correctness issue is fixed. Full-buffer post-response staging remains at `cmd/api/main.go:697-786`, `internal/vfs/service/archive.go:846-853`, and `internal/platform/blob/s3.go:139-160`.
- Invalid upload-extract requests lack multipart temp cleanup (low): fixed — parse failure calls `RemoveAll` when a partial form exists at `cmd/api/main.go:654-660`, and successful parse defers `RemoveAll` for every later return path at `cmd/api/main.go:662-666`.

### Current residual findings by severity

#### Medium

##### 🟡 risk: upload-extract still keeps near-limit uploads in stacked buffers after acknowledgement

- **Location** — `cmd/api/main.go:654-786`, `internal/vfs/service/archive.go:846-853`, `internal/platform/blob/s3.go:139-160`, `internal/platform/httpserver/server.go:33-35`
- **Problem** — The endpoint still parses the full multipart body, reads the ZIP into `zipData`, returns `202 received`, then keeps `zipData` alive in a staging goroutine. `StageUploadedZipBlob` passes that data to S3 temp upload, which reads it again into another full buffer. No semaphore/backpressure limits concurrent staging goroutines. The timeout fix gives large uploads enough time but also keeps large connections/resources open longer.
- **Scope** — Upload-extract route with `ARCHIVE_JOBS_ENABLED=true`.
- **Exploitability** — Moderate. A caller with API access can submit one or more near-600 MiB uploads through documented routes. Archive jobs default off lowers default exposure; externally exposed deployments remain sensitive because app has no auth.
- **Impact** — API heap pressure/OOM, worker starvation, degraded readiness, and partial job side effects under concurrent large uploads.
- **False-positive notes** — Request lifetime safety is fixed for correctness: the goroutine uses `zipData`, not request file handles after `RemoveAll`. Slow-upload timeout mismatch is fixed by 15-minute server timeouts. Remaining risk is duplicate buffers and missing concurrency/memory admission control.
- **Remediation** — Stream multipart upload directly to temp blob storage before acknowledgement, make `TempUpload` streaming instead of `io.ReadAll`, and add a bounded staging queue/semaphore plus memory-aware rejection.

#### Low

##### 🟡 risk: staging-token orphan remains when pending update fails after temp upload

- **Location** — `cmd/api/main.go:751-783`, `internal/vfs/repository/jobs_postgres.go:75-83`, `internal/vfs/service/archive_worker.go:148-156`
- **Problem** — If `StageUploadedZipBlob` succeeds but `UpdateJob` to `pending` fails, the code logs and returns without aborting the temp blob. Later stale-`received` reclaim moves the job to `running`, but the payload is still `{}`, so the worker cannot know the staging token to clean it. It eventually fails the job, but cleanup debt remains.
- **Scope** — Upload-extract jobs during DB outage/update failure after successful temp upload.
- **Exploitability** — Low. Needs a backend failure window or induced DB disruption. Larger uploads make storage impact worse.
- **Impact** — Orphan temp blobs and storage pressure. No confidentiality impact found.
- **False-positive notes** — Stale `received` jobs no longer remain non-terminal forever when worker and DB are healthy; this is leftover cleanup durability, not stuck polling.
- **Remediation** — Abort `stagingToken` if the pending update fails. Store staging token durably before/with received state, or add a cleanup table/sweeper keyed by temp token.

### Fixed findings

- Invalid multipart temp cleanup is fixed at `cmd/api/main.go:654-666`.
- Slow-upload server timeout mismatch is fixed at `internal/platform/httpserver/server.go:33-35`.
- Permanent stale-`received` job visibility is fixed under an active worker by `internal/vfs/repository/jobs_postgres.go:75-83`; residual failure becomes low cleanup/data-loss behavior above.

### Validation notes

Manual source/diff review only. Reviewed `cmd/api/main.go`, `internal/vfs/repository/jobs_postgres.go`, `internal/vfs/service/archive_worker.go`, `internal/platform/httpserver/server.go`, S3 temp upload buffering, and prior review context. No Docker, scanners, application network probes, or active tests were run. Retest with parse failures, all post-parse validation failures, process kill after `202 received`, DB update failure after successful `StageUploadedZipBlob`, stale `received` reclaim after 5 minutes, slow 600 MiB upload, and concurrent near-limit uploads.
