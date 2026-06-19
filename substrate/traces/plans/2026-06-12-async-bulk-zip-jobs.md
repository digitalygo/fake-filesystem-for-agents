---
status: draft
created_at: 2026-06-12
---

# Plan for async bulk upload jobs and zip archive support

## Problem statement

The virtual filesystem needs a bulk-ingestion mechanism that does not depend on one synchronous request completing all work inline. The requested scope now includes three related capabilities:

1. asynchronous bulk upload processing;
2. zip archive creation from virtual filesystem content and later download through the existing binary endpoint;
3. zip archive upload and extraction through a dedicated endpoint that is disabled by default and enabled only through environment configuration.

The current API is synchronous, JSON-command oriented, capped at 10 MiB request bodies, and resource-constrained in ways that make direct archive extraction on the inline command path a bad fit.

## Decision summary

- Implement a **PostgreSQL-backed async job subsystem** inside the API process for the first milestone; do not add Redis, external queues, or a second worker service yet.
- Scope the first bulk-ingestion milestone to **zip-driven bulk upload**, not a generic many-file multipart manifest.
- Add two **path-based async commands** on the existing command surface:
  - `create_zip` — package an existing file or subtree into a zip file written back into the VFS;
  - `extract_zip` — extract an existing zip file already stored in the VFS into a destination directory.
- Add one **env-gated multipart endpoint** for raw archive upload:
  - `POST /v1/filesystem/archive/jobs/upload-extract`
  - accepts exactly one uploaded `.zip` file plus destination metadata, creates an async job, and extracts into the VFS.
- Add one **env-gated polling endpoint**:
  - `GET /v1/filesystem/archive/jobs/{job_id}`
- Use a single boolean feature flag, default `false`, to gate the archive-job subsystem. A suggested name is `ARCHIVE_JOBS_ENABLED`.
- Keep the first archive format to **zip only**. Do not add tar, gzip, or nested archive recursion in this milestone.
- Use Go stdlib archive support plus traversal-resistant extraction with `os.Root` where possible, backed by strict entry-count, size, and compression-ratio limits.
- Start with a **single worker concurrency** inside the API process to minimize memory pressure and lock-order complexity under the current 256 MiB API container limit.

## Target state

After implementation, the repository should provide:

- an optional archive-job subsystem that is **off by default**;
- when enabled:
  - `POST /v1/filesystem/commands/create_zip`
  - `POST /v1/filesystem/commands/extract_zip`
  - `POST /v1/filesystem/archive/jobs/upload-extract`
  - `GET /v1/filesystem/archive/jobs/{job_id}`
- a persisted job model with status transitions such as `pending`, `running`, `succeeded`, and `failed`;
- per-job and per-entry result reporting suitable for agent reasoning;
- zip creation that writes a `.zip` file into the VFS so callers can reuse the existing `GET /v1/filesystem/binary?path=...` endpoint for download;
- zip extraction that rejects traversal, symlink, duplicate-entry, and oversized-content conditions deterministically;
- automated unit, handler, repository, and feature coverage that preserves the repository-wide 90% gate.

## Step-by-step procedure

1. **Extend configuration and feature gating first**
   - Add `ARCHIVE_JOBS_ENABLED` as an optional boolean env flag in `internal/platform/config/config.go`.
   - Keep the default as `false` when the env var is unset.
   - Wire route registration in `cmd/api/main.go` so archive-job HTTP routes are registered only when enabled.
   - Gate `create_zip` and `extract_zip` inside the command dispatcher so disabled mode behaves as unavailable, not partially active.
   - Expected assignment: `go-dev`.

2. **Add a persisted job model before archive behavior**
   - Create a migration for a `vfs_jobs` table with at minimum:
     - job ID;
     - job kind;
     - status;
     - request payload snapshot;
     - summary/result payload;
     - error text;
     - timestamps.
   - Extend the repository interface and Postgres implementation with create, fetch, claim, update, and list-by-status methods needed by the worker.
   - Keep the first implementation simple: one process claims one pending job at a time using transactional status transitions.
   - Expected assignment: `go-dev`.

3. **Build the in-process worker loop**
   - Start a background worker from `cmd/api/main.go` only when the feature flag is enabled.
   - Use the application context for shutdown and stop cleanly with the API process.
   - Keep concurrency at `1` in the first milestone.
   - Add readiness behavior that fails when archive jobs are enabled but the worker cannot initialize its required dependencies.
   - Expected assignment: `go-dev`.

4. **Add the archive HTTP and command contracts**
   - Add command request/response structs for `create_zip` and `extract_zip` on the existing command route.
   - Add multipart request handling for `POST /v1/filesystem/archive/jobs/upload-extract`.
   - Require exactly one uploaded file and reject non-zip uploads with stable command-style text.
   - Return immediate async acknowledgement including `response`, `job_id`, and `status`.
   - Add `GET /v1/filesystem/archive/jobs/{job_id}` for polling current state and per-entry outcomes.
   - Expected assignment: `go-dev`.

5. **Implement job execution for `create_zip`**
   - Enumerate the source node or subtree through repository traversal primitives.
   - Stream each file into a zip writer without loading the full archive into memory.
   - Persist the generated zip as a VFS file using blob temp-upload/commit semantics.
   - Revalidate destination state transactionally before publishing the resulting node.
   - Expected assignment: `go-dev`.

6. **Implement job execution for `extract_zip` and upload-extract**
   - For `extract_zip`, read the source zip from the VFS.
   - For upload-extract, stage the uploaded zip blob first, then enqueue the job.
   - Extract through an archive helper that enforces:
     - no absolute paths;
     - no `..` traversal;
     - no symlinks or hardlinks;
     - no duplicate entry names;
     - max entry count;
     - max per-file uncompressed bytes;
     - max total uncompressed bytes;
     - max compression ratio;
     - no recursive nested extraction in this milestone.
   - Write extracted files into staging/pending persistence and publish only after job success.
   - Surface deterministic per-entry reason codes for blocked entries or whole-job failure.
   - Expected assignment: `go-dev`.

7. **Document and expose disabled-by-default behavior**
   - Update `README.md`, `docs/api.md`, and `docs/openapi.yml`.
   - Document that archive jobs are off unless `ARCHIVE_JOBS_ENABLED=true`.
   - Document archive safety limits, accepted media type, and polling flow.
   - Expected assignment: `documentation-writer`.

8. **Add automated verification at all required layers**
   - Unit tests:
     - config flag parsing;
     - job state transitions;
     - zip path validation and duplicate-entry rejection;
     - size and ratio limit enforcement;
     - disabled-mode behavior.
   - Handler tests:
     - route unavailable when disabled;
     - multipart upload validation;
     - async acknowledgement payloads.
   - Feature tests:
     - enable the feature flag explicitly;
     - upload one zip and extract it;
     - create one zip from a VFS subtree and download it with the existing binary endpoint;
     - extract an existing zip from VFS into a destination directory;
     - verify blocked traversal and blocked symlink cases.
   - Expected assignment: `go-dev` plus `documentation-writer` for any test-facing docs updates.

9. **Run repository verification and security review before completion**
   - Run repository-owned test and coverage commands.
   - Inspect the final diff for unintended files.
   - Run `security-review-specialist` against all modified code, configs, tests, and docs.
   - Read any generated review under `substrate/traces/reviews/` and feed findings back into a follow-up implementation task if needed.
   - Expected assignment: orchestrator plus `security-review-specialist`.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Inline archive logic exceeds request or response timeouts | High | Move all heavy work into async jobs and keep request handlers acknowledgement-only |
| Zip extraction allows traversal or symlink escape | Critical | Use `os.Root`-based confined extraction plus explicit entry-name validation and default symlink rejection |
| Archive operations exceed API memory budget | High | Single worker, streaming zip creation, staged blob writes, no full-archive buffering |
| Job state becomes inconsistent on crash | High | Persist every state transition in PostgreSQL and use recoverable `pending`/`running` claim semantics |
| Feature accidentally ships enabled by default | High | Default false in config, disabled route registration, explicit tests for disabled mode |
| Diffuse scope turns generic bulk upload into a large platform rewrite | Medium | Scope v1 to zip-based bulk ingestion and two archive job types only |
| Security review flags hardcoded unsafe archive limits | Medium | Define explicit limit constants up front and document them; if practical during implementation, make them optional config overrides |

## Success criteria

- [ ] Archive-job functionality is disabled by default and only becomes available when the env flag is enabled.
- [ ] `create_zip` creates a zip file in the VFS that can be downloaded through the existing binary endpoint.
- [ ] `extract_zip` can unpack a VFS zip file into a destination directory through an async job.
- [ ] The multipart upload-extract endpoint accepts exactly one zip file, creates a job, and extracts it into the VFS.
- [ ] Polling returns deterministic job states and useful per-entry or per-job outcomes.
- [ ] Zip traversal, symlink, duplicate-entry, and oversized-content cases are blocked with stable readable results.
- [ ] Unit, handler, repository, and feature tests cover enabled and disabled modes and keep repository-wide coverage at or above 90%.
- [ ] Security review has been run on the final implementation before the task is called complete.

## Research references

- `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
- `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
- `substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md`
- `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
- `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
- `substrate/expectations/virtual-filesystem/EXP-high-confidence-automated-test-coverage.md`
- `substrate/traces/research/2026-06-12-bulk-upload-options.md`
- `substrate/traces/research/2026-06-12-async-bulk-zip-constraints.md`
- `substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md`
- `substrate/traces/plans/2026-06-09-api-and-command-surface.md`
- <https://go.dev/blog/osroot>
- <https://www.rfc-editor.org/info/rfc9110/>
- <https://www.rfc-editor.org/info/rfc7578/>
- <https://security.snyk.io/research/zip-slip-vulnerability>
