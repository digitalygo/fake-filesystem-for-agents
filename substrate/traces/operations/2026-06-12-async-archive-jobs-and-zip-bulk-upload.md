---
status: completed
created_at: 2026-06-12
updated_at: 2026-06-13
files_edited:
  - Dockerfile
  - README.md
  - cmd/api/main.go
  - cmd/api/main_test.go
  - cmd/api/archive_internal_test.go
  - cmd/api/run_internal_test.go
  - cmd/converter/main.go
  - cmd/converter/main_test.go
  - compose.yaml
  - docs/api.md
  - docs/openapi.yml
  - internal/converter/client.go
  - internal/converter/client_test.go
  - internal/platform/httpserver/server.go
  - internal/platform/config/config.go
  - internal/platform/config/config_test.go
  - internal/platform/db/db.go
  - internal/vfs/domain/jobs.go
  - internal/vfs/domain/domain_test.go
  - internal/vfs/repository/jobs.go
  - internal/vfs/repository/jobs_postgres.go
  - internal/vfs/repository/jobs_postgres_internal_test.go
  - internal/vfs/service/archive.go
  - internal/vfs/service/archive_internal_test.go
  - internal/vfs/service/archive_test.go
  - internal/vfs/service/archive_worker.go
  - internal/vfs/service/service.go
  - internal/vfs/service/service_internal_test.go
  - internal/vfs/service/service_test.go
  - migrations/00002_vfs_jobs.sql
  - migrations/00003_job_status_received.sql
  - scripts/coverage/run.sh
  - tests/feature/api_test.go
  - tests/feature/archive_test.go
  - tests/feature/run.sh
  - substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md
  - substrate/traces/status/2026-06-13-upload-extract-timeout-workspace-state.md
rationale:
  - Deliver an async bulk-upload path based on zip archives without violating the default command-surface safety model.
  - Keep archive ingestion disabled by default and activatable through environment configuration.
  - Add enough automated verification to keep the repository-wide 90% coverage gate passing.
supporting_docs:
  - substrate/traces/status/2026-06-12-bulk-upload-workspace-state.md
  - substrate/traces/research/2026-06-12-archive-document-text-ingestion.md
  - substrate/traces/research/2026-06-12-bulk-upload-options.md
  - substrate/traces/research/2026-06-12-async-bulk-zip-constraints.md
  - substrate/traces/plans/2026-06-12-archive-document-text-ingestion.md
  - substrate/traces/plans/2026-06-12-async-bulk-zip-jobs.md
  - substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md
  - substrate/traces/operations/2026-06-10-phase-3-api-command-surface-completed.md
  - substrate/traces/operations/2026-06-10-api-consumer-documentation-and-openapi.md
---

# Async archive jobs and zip bulk upload completed

## Summary of changes

Implemented an env-gated async archive-job subsystem that adds zip-based bulk upload, `create_zip`, `extract_zip`, polling, PostgreSQL-backed job persistence, and the required tests and documentation. The feature is disabled by default via `ARCHIVE_JOBS_ENABLED` and now passes the repository coverage workflow at 91%+.

## Technical reasoning

The existing API contract is synchronous and path-based, but bulk upload through large inline JSON payloads conflicted with the repository's command semantics and runtime limits. The chosen design kept path-based archive actions on the existing command route (`create_zip`, `extract_zip`) while introducing a separate multipart upload route only for the raw zip-ingest case. This preserved the directive-aligned `response` envelope and reused the repository/blob abstractions instead of introducing external queue infrastructure.

The implementation adds a persisted `vfs_jobs` table and a single in-process worker that claims pending or expired-running jobs, executes them with a per-job timeout, and stores client-safe results. Zip extraction now rejects traversal, symlink, duplicate-entry, and dot-segment patterns before cleaning, while archive generation avoids emitting an absolute root entry. Memory-heavy paths remain bounded with reduced archive caps, even though the implementation still uses full-buffer zip/blob operations rather than streaming.

To keep the repository quality gate intact, the work also expanded unit, internal, handler, repository, and feature coverage, and updated the coverage merge script so the authoritative workflow remains deterministic after the new async job code paths.

## Impact assessment

- Clients can now enqueue async zip archive work instead of forcing all bulk-like behavior through synchronous `write_file` calls.
- Operators must explicitly opt in with `ARCHIVE_JOBS_ENABLED=true`; default local and repository behavior stays off.
- API documentation and OpenAPI now describe the archive routes, job polling, safety limits, and default-off behavior.
- The repository again passes the authoritative `scripts/coverage/run.sh` workflow with the new feature in place.
- Security hardening improved materially, but the latest re-review still records residual risk: one **medium** memory-exhaustion finding around full-buffer archive paths and one **low** temp-cleanup durability finding remain open in `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

## Validation steps

- Read and verified the final code, migration, config, docs, and review artifacts directly after the implementation subagent handoffs.
- Ran the shared Markdown lint workflow after documentation changes:
  - `curl -fsSL https://raw.githubusercontent.com/one-ring-ai/dotfiles/refs/heads/main/.markdownlint.json -o ./.markdownlint.json && curl -fsSL https://raw.githubusercontent.com/one-ring-ai/dotfiles/refs/heads/main/.markdownlintignore -o ./.markdownlintignore && npx markdownlint-cli "**/*.md" --config .markdownlint.json --ignore-path .markdownlintignore --dot --fix`
- Ran the authoritative repository verification workflow multiple times; final orchestrator reruns passed with:
  - `bash scripts/coverage/run.sh`
  - unit-test coverage `90.7%`
  - merged repository coverage `91.3%`
  - feature tests `16/16` passing
- Ran `security-review-specialist` twice after implementation and once after security remediations, then read the updated review file at `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

---

## Update 2026-06-12: extracted text ingestion and Postman docs

### Summary of new work

Adjusted zip extraction so extracted text files are stored as VFS text content in the database instead of always being persisted as blob-backed binary files. Also extended the API documentation with explicit Postman steps for zip upload and extraction.

### Technical reasoning

The original archive extraction path wrote every extracted file through blob storage with `application/octet-stream`, which meant text files extracted from a zip were not readable through normal `read_file` and `grep` flows. The update introduced a conservative text/binary heuristic so valid UTF-8, NUL-free payloads are stored as `ContentText`, while non-text payloads remain blob-backed. This restores the normal virtual-filesystem semantics for common extracted text artifacts such as `.txt`, `.md`, `.json`, and similar files.

The Postman update was added because the archive upload route is multipart and async, and the human workflow is easier to get wrong than the JSON command routes. The docs now show the exact `form-data` field types, the `ARCHIVE_JOBS_ENABLED=true` prerequisite, the 64 MiB cap, and the polling flow after the initial upload.

### Impact assessment

- Extracted text files now behave like first-class text files in the VFS and can be read and searched without an extra conversion step.
- Binary files extracted from zips still use blob storage.
- The consumer docs now cover both curl and Postman usage for zip upload.
- Security review still reports residual archive hardening findings, including one medium memory/resource finding and low residual cleanup/MIME-classification findings. The feature should still be validated with the primary security agent before it is considered production-safe.

### Validation steps

- Re-read the final extraction helpers in `internal/vfs/service/archive.go` and the archive upload section in `docs/api.md`.
- Re-ran the authoritative repository workflow: `bash scripts/coverage/run.sh`.
- Final rerun passed with merged repository coverage `91.1%` and feature tests `16/16` green.
- Re-ran `security-review-specialist` for the text-ingestion change and read the updated review file at `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

---

## Update 2026-06-12: non-OCR document text extraction in archive ingestion

### Summary of new work

Extended archive ingestion so supported non-OCR document formats now persist searchable text in the database while keeping the original binary document bytes available through blob storage. The converter sidecar now exposes a dedicated text-extraction endpoint, PDF extraction is handled through `pdftotext`, and the archive pipeline stores validated extracted text for supported imported document types.

### Technical reasoning

The earlier archive implementation only distinguished raw UTF-8 text from "everything else," which left PDFs, DOCX files, ODT files, RTF files, and XLSX files searchable only as opaque blobs after import. The new implementation keeps the first pass scoped to archive ingestion — the async `extract_zip` and `upload-extract` flows — so the heavier extraction path does not leak into synchronous `write_file` behavior. The sidecar now routes PDF input through `pdftotext` and other supported office/document formats through pandoc plain-text extraction, while archive persistence keeps original bytes in blob storage and writes extracted text into `ContentText` when validation passes.

Hardening follow-up work tightened `isBinaryNode`, blocked `edit_file` on blob-backed nodes to preserve blob authority, validated extracted sidecar text before DB persistence, and reduced the extraction output cap while switching child stdout reads to bounded pipe-based reads. This closed the MIME-classification and invalid-text persistence findings, but it did not eliminate the broader memory/buffering architecture risk.

### Impact assessment

- Imported text-layer PDFs are now readable/searchable after archive ingestion without OCR.
- Imported `docx`, `odt`, `rtf`, and `xlsx` files gain the same archive-only searchable-text behavior in this first pass.
- Original document bytes remain downloadable through `GET /v1/filesystem/binary`.
- The feature remains disabled by default behind `ARCHIVE_JOBS_ENABLED=true`.
- The latest security review still records residual findings: one **medium** availability/resource-risk finding around stacked buffering and one **low** temp-cleanup durability finding remain open. The text-extraction path should still be validated with the primary security agent before production use.

### Validation steps

- Re-read the final extraction route and archive persistence helpers in `cmd/converter/main.go`, `internal/converter/client.go`, `internal/vfs/service/archive.go`, and `internal/vfs/service/service.go`.
- Re-ran `bash scripts/coverage/run.sh` after the final hardening pass; the authoritative rerun passed with merged repository coverage `90.8%`.
- Re-ran `security-review-specialist` after the hardening pass and read the updated final section in `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

---

## Update 2026-06-12: archive upload budget raised to 600 MiB

### Summary of new work

Raised the archive upload and extraction budget from 64 MiB to 600 MiB across the archive subsystem, updated the API and consumer documentation to match, and aligned the local Compose runtime and blob-read cap so the new budget is at least internally consistent.

### Technical reasoning

The archive upload route had been failing at the transport boundary with `invalid multipart form: http: request body too large` because the route body limit, multipart parse limit, and archive size caps were all still set to 64 MiB. The change updated the route middleware and multipart parsing in `cmd/api/main.go`, raised `MaxZipEntrySizeBytes` and `MaxZipTotalSizeBytes` in `internal/vfs/service/archive.go`, and aligned `maxSourceBlobBytes` in `internal/vfs/service/service.go` so 500–600 MiB blob-backed files no longer sit in a contradictory gap.

Security review surfaced two follow-up issues during verification: the Compose file had accidentally drifted to default-on archive jobs, and the API runtime budget no longer matched the new 600 MiB archive budget. The final pass restored env-overridable default-off archive jobs in Compose and raised the API memory/tmpfs budgets to reduce immediate local-runtime mismatch. This does not eliminate the underlying full-buffer architecture risk, but it removes the most obvious configuration contradiction.

### Impact assessment

- `POST /v1/filesystem/archive/jobs/upload-extract` now accepts uploads up to 600 MiB at the transport layer.
- `create_zip`, `extract_zip`, and upload-extract now share the same 600 MiB archive budget instead of disagreeing across layers.
- Consumer docs now describe the 600 MiB limit instead of the stale 64 MiB limit.
- The latest security review escalated the archive resource finding to **high** for the 600 MiB path because the implementation still uses stacked full buffers. A **medium** cap-alignment issue was fixed, but the high buffering risk and a low temp-cleanup durability finding remain open.

### Validation steps

- Re-read the final archive limit changes in `cmd/api/main.go`, `internal/vfs/service/archive.go`, `internal/vfs/service/service.go`, `compose.yaml`, `README.md`, `docs/api.md`, and `docs/openapi.yml`.
- Re-ran the authoritative repository workflow after the final Compose override fix: `bash scripts/coverage/run.sh`.
- Final rerun passed with unit-test coverage `90.0%`, merged repository coverage `90.6%`, and feature tests `16/16` green.
- Re-ran `security-review-specialist` on the 600 MiB limit change and read the updated findings in `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

---

## Update 2026-06-13: upload-extract acknowledgement and `__MACOSX` handling

### Summary of new work

Adjusted `upload-extract` so the client receives the archive job acknowledgement reliably, added a `received` archive-job state for accepted uploads that still need background staging, and ensured macOS metadata entries under `__MACOSX/` are skipped instead of being extracted into the VFS.

### Technical reasoning

The prior `upload-extract` flow created the job only after synchronous staging work in the request handler, which was enough to let large uploads time out at the client even though the job later completed successfully. The revised handler now creates the job immediately in a `received` state, returns `job_id` and status to the caller, then performs staging in a background goroutine that transitions the job to `pending` for worker pickup. The HTTP server timeouts were also aligned with the 600 MiB upload budget, and multipart temp cleanup was restored for rejected uploads.

For macOS archives, metadata entries under `__MACOSX/` were useless to callers and created junk nodes. The extraction validation phase now marks them as skipped and leaves them out of VFS persistence while keeping the per-entry result model explicit.

### Impact assessment

- `upload-extract` now acknowledges accepted uploads with `status: "received"`, then transitions through `pending` and `running` asynchronously.
- `create_zip` and `extract_zip` acknowledgements remain unchanged with `status: "pending"`.
- macOS archive metadata entries are ignored during extraction and are no longer imported as junk files.
- The latest security re-review downgraded the previous high OOM finding to **medium** after runtime alignment, but two residual findings remain open: one **medium** full-buffer archive processing risk and one **low** temp-cleanup durability risk.

### Validation steps

- Re-read the final archive acknowledgement flow in `cmd/api/main.go`, the worker claim logic in `internal/vfs/repository/jobs_postgres.go`, the HTTP timeout wrapper in `internal/platform/httpserver/server.go`, and the `__MACOSX/` filter in `internal/vfs/service/archive.go`.
- Re-ran the authoritative verification workflow: `bash scripts/coverage/run.sh`.
- Final rerun passed with unit-test coverage `90.0%`, merged repository coverage `90.6%`, and feature tests `16/16` green.
- Re-ran `security-review-specialist` after the latest upload-ack and timeout fixes, then read the final re-review section in `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

---

## Update 2026-06-13: explicit system-metadata ignore rules in zip extraction

### Summary of new work

Extended zip extraction so explicit OS metadata files and directories are skipped during import: `__MACOSX/`, `.DS_Store`, `Thumbs.db`, `desktop.ini`, AppleDouble `._*` files, `.Spotlight-V100/`, `.Trashes/`, and `.fseventsd/`. The ignore logic now also matches the listed metadata directories when they appear under wrapper folders inside the archive.

### Technical reasoning

The earlier extraction filter only skipped `__MACOSX/`, which still allowed a lot of common archive noise to enter the VFS and trigger unnecessary extraction work. The new implementation keeps the policy explicit instead of broadening to generic dotfiles, so useful files such as `.env`, `.gitignore`, and `.editorconfig` still import normally. Metadata-like basenames are skipped anywhere in the archive tree, while the named metadata directories are now matched by exact path segment anywhere in the cleaned entry path.

This keeps the extraction pipeline predictable: system metadata is never extracted or analyzed, but legitimate user dotfiles remain available for normal `read_file` and `grep` flows.

### Impact assessment

- Archive imports now avoid junk nodes for common macOS and Windows metadata files.
- Wrapped archives like `bundle/.Spotlight-V100/...` and `bundle/__MACOSX/...` are handled consistently with root-level metadata paths.
- Useful dotfiles remain extractable because the filter is explicit denylist only.
- The latest security re-review fixed the prior root-only directory-ignore finding but left one **low** residual caveat: basename-wide skips for `.DS_Store`, `Thumbs.db`, `desktop.ini`, and `._*` can still drop intentionally archived user files with those exact names.

### Validation steps

- Re-read the final ignore helper and phase-1 extraction logic in `internal/vfs/service/archive.go`, the archive unit tests in `internal/vfs/service/archive_test.go`, the feature test in `tests/feature/archive_test.go`, and the updated consumer docs in `README.md`, `docs/api.md`, and `docs/openapi.yml`.
- Re-ran the authoritative repository workflow after the final nested-directory ignore fix: `bash scripts/coverage/run.sh`.
- Final rerun passed with unit-test coverage `90.1%`, merged repository coverage `90.6%`, and feature tests `16/16` green.
- Re-ran `security-review-specialist` after the metadata-ignore changes and read the latest review updates in `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`.

---

## Update 2026-06-13: conversion and zip endpoint documentation refresh

### Summary of new work

Expanded the consumer documentation and OpenAPI contract so they now describe both the public zip/archive endpoints and the internal converter-sidecar endpoints used for document conversion, media conversion, and text extraction.

### Technical reasoning

The repository had grown beyond the original single command endpoint contract: archive work now includes async upload/extract routes, and the converter sidecar exposes its own internal HTTP surface (`/document/convert`, `/document/extract-text`, `/media/convert`, plus health/readiness). The existing docs described `convert_file` behavior from the public API perspective, but they did not document the sidecar endpoints directly. The update closes that gap by documenting the public zip lifecycle, the internal converter endpoints, their multipart request shapes, body limits, supported formats, and their place in the overall architecture.

The OpenAPI file was extended in the same pass so the machine-readable contract stays aligned with the human docs. Converter routes are explicitly marked as internal-only and use the converter service URL rather than the public API server.

### Impact assessment

- README now includes a concise converter-sidecar endpoint map and clearer archive feature coverage.
- `docs/api.md` now documents both public archive endpoints and internal converter endpoints in one reference.
- `docs/openapi.yml` now includes the converter-sidecar paths and supporting schemas in addition to the public archive contract.
- This pass is documentation-only; it does not change runtime behavior.

### Validation steps

- Re-read the updated `README.md`, `docs/api.md`, and `docs/openapi.yml` directly after the documentation-writer handoff.
- Cross-checked the documented converter-sidecar endpoints against `cmd/converter/main.go` and `internal/converter/client.go` already read in full earlier in this session.
- Confirmed Markdown lint passed after the doc update.
- Security gate skipped for this subtask because the new work is documentation-only/OpenAPI-only and introduces no executable behavior changes.
