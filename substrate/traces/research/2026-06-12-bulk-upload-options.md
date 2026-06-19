---
status: completed
created_at: 2026-06-12
---

# Bulk upload options for the virtual filesystem

## Scope

Assess how to add a bulk upload capability to the current virtual filesystem repository without breaking the existing command contract, storage abstraction, or safety expectations.

## Executive summary

The current implementation is optimized for single-file writes, not true bulk ingestion. The public API exposes one command endpoint, `POST /v1/filesystem/commands/{command}`, and the write path is `write_file` with `content_text` and `content_binary` carried in JSON (`cmd/api/main.go:79-88`, `cmd/api/main.go:169-205`, `cmd/api/main.go:251-252`). All command bodies are capped at 10 MiB by transport middleware (`cmd/api/main.go:88`, `cmd/api/main.go:397-402`), and binary content is base64-decoded in memory before blob persistence (`internal/vfs/service/service.go:820-825`). That makes a synchronous "many files in one request" design acceptable only for small batches. For real bulk upload, the highest-confidence design is an asynchronous ingestion job with per-file status, while keeping a smaller synchronous bulk command for low-volume agent workflows.

## What I reviewed

- Developer directives:
  - `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
  - `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
  - `substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md`
- Client expectations:
  - `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
  - `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
  - `substrate/expectations/virtual-filesystem/EXP-high-confidence-automated-test-coverage.md`
- Current implementation:
  - `cmd/api/main.go`
  - `internal/vfs/service/service.go`
  - `internal/platform/blob/blob.go`
  - `internal/platform/blob/s3.go`
  - `internal/platform/httpserver/server.go`
  - `compose.yaml`
- Existing traces:
  - `substrate/traces/plans/2026-06-09-api-and-command-surface.md`
  - `substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md`
- Cross-checking subagents:
  - `codebase-locator`
  - `codebase-analyzer`
  - `codebase-pattern-finder`
  - `traces-locator`
  - `traces-analyzer`
  - `web-researcher`
- Web sources:
  - RFC 9110, HTTP 202 Accepted: <https://www.rfc-editor.org/info/rfc9110/>
  - RFC 7578, `multipart/form-data`: <https://www.rfc-editor.org/info/rfc7578/>
  - tus resumable upload protocol: <https://tus.io/protocols/resumable-upload.html>

## Findings

### Verified repository constraints

1. The public command surface is intentionally centralized.
   - The directive fixes `POST /v1/filesystem/commands/{command}` as the command entrypoint and requires `response` to remain the canonical agent-facing field (`substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md:24-29`).
   - The current API implementation follows that design exactly (`cmd/api/main.go:79-88`, `cmd/api/main.go:207-291`).

2. The current upload path is single-file oriented.
   - `write_file` accepts one `path` plus `content_text` and/or `content_binary` (`substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md:121-127`, `cmd/api/main.go:170-205`, `cmd/api/main.go:251-252`).
   - The service validates the parent path, checks overwrite rules, decodes base64 for binary payloads, uploads one blob, and creates or updates one node (`internal/vfs/service/service.go:779-891`).

3. Transport limits make synchronous bulk upload small by default.
   - Request bodies are capped at 10 MiB (`cmd/api/main.go:88`, `cmd/api/main.go:397-402`).
   - The HTTP server also uses a 15 second read timeout and a 30 second write timeout (`internal/platform/httpserver/server.go:27-37`).
   - The API container is capped at 256 MiB memory in Compose (`compose.yaml:202-250`).

4. The blob abstraction already exposes the right primitives for a safer bulk design.
   - The `Store` interface supports `TempUpload`, `CommitTemp`, and `AbortTemp` (`internal/platform/blob/blob.go:16-31`).
   - The S3 implementation already has that lifecycle, but it currently reads the input into memory during temp upload (`internal/platform/blob/s3.go:139-225`).
   - `Put` is only a convenience wrapper around temp-upload plus commit (`internal/platform/blob/s3.go:265-276`).

5. Expectations require predictable failures and safe overwrite behavior.
   - Callers must work entirely with absolute paths and receive stable, shell-like feedback (`substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md:17-26`).
   - Bulk writes cannot silently overwrite content or produce ambiguous outcomes (`substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md:17-27`).

6. Any bulk feature must ship with automated coverage, not manual-only validation.
   - The repository directive requires unit tests, feature tests, and a repository-wide 90% coverage gate (`substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md:24-69`).

### Design options

#### Option 1: synchronous `bulk_write` command for small batches

Add a new command on the existing route, for example `POST /v1/filesystem/commands/bulk_write`, with a JSON body such as:

```json
{
  "items": [
    {"path": "/imports/a.txt", "content_text": "...", "overwrite": false},
    {"path": "/imports/b.txt", "content_binary": "<base64>", "overwrite": true}
  ],
  "atomic": false,
  "idempotency_key": "optional-client-key"
}
```

Best fit:

- dozens of small text files;
- small agent-generated artifacts;
- total payload comfortably below the existing 10 MiB cap.

Pros:

- aligns with the current directive-defined command surface;
- fastest implementation path;
- easiest feature to expose to agents already using the command API.

Cons:

- not suitable for true bulk binary ingestion because of the 10 MiB cap and base64 overhead;
- still vulnerable to long request duration and memory pressure on larger batches.

Minimum response shape:

```json
{
  "response": "bulk_write: 18 succeeded, 2 failed",
  "summary": {"total": 20, "succeeded": 18, "failed": 2},
  "results": [
    {"path": "/imports/a.txt", "status": "created"},
    {"path": "/imports/b.txt", "status": "failed", "response": "write_file: cannot create '/imports/b.txt': File exists"}
  ]
}
```

Recommended guards:

- reject duplicate paths inside the same batch;
- server-side caps for `max_items` and `max_total_bytes`;
- explicit `overwrite` per item or batch default;
- optional `atomic=true` only when the implementation can enforce all-or-nothing metadata persistence.

#### Option 2: archive upload with server-side extraction

Accept one `.zip` or `.tar.gz` file and expand it into the virtual filesystem.

Pros:

- simplest client experience;
- preserves nested structure naturally.

Cons:

- poor fit for the current JSON command transport;
- adds archive traversal, decompression-bomb, and partial-failure complexity;
- still collides with request-size and timeout limits if done synchronously.

Recommendation for this option:

- do not make this the first implementation;
- if added, map it onto the same asynchronous backend as option 3.

#### Option 3: asynchronous bulk ingestion job

Create a job resource for real bulk upload, with separate status polling and per-file outcomes. This matches the standard HTTP 202 Accepted pattern described in RFC 9110 and avoids holding one request open for large transfers.

Suggested flow:

1. Create the job.
2. Upload file data or an archive to the job.
3. Process it in the background.
4. Poll for status until completion.

Best fit:

- many files;
- large binaries;
- long-running validation, extraction, or conversion;
- workflows that need retryability and auditability.

Pros:

- scales past the current sync request limits;
- supports partial failure reporting cleanly;
- works well with future conversion or virus-scanning steps;
- gives a durable audit trail for imports.

Cons:

- larger implementation scope;
- likely needs new transport resources beyond the current single command endpoint.

Recommended model:

- keep command creation compatible with the current contract if desired, but store job state separately;
- return a stable `response` plus `job_id` and status fields;
- persist per-file results so agents can retry only failed items.

#### Option 4: resumable uploads for very large files

For very large binaries, pair the async job model with a resumable protocol such as tus.

Pros:

- best reliability for interrupted uploads;
- avoids restarting multi-hundred-megabyte transfers;
- fits long-running private ingestion workflows.

Cons:

- unnecessary complexity for the first milestone if the immediate need is only "many small files".

## Analysis

There are really two different problems hiding behind "bulk upload":

1. **Batching many small files**.
2. **Ingesting large or numerous binary files reliably**.

The current repository can support the first problem with a new synchronous command and careful server-side caps. It is not well-shaped for the second problem without changing the transport model, because the verified implementation currently uses a 10 MiB command-body limit, JSON payloads, base64 binary content, and in-memory blob staging (`cmd/api/main.go:88`, `cmd/api/main.go:397-402`, `internal/vfs/service/service.go:820-825`, `internal/platform/blob/s3.go:139-140`).

## Recommendations

1. **If the immediate need is many small files, implement `bulk_write` first**.
   - Keep it on `POST /v1/filesystem/commands/{command}`.
   - Restrict the first version to small batches, explicit overwrite semantics, and per-item results.

2. **If the real need is folder or archive ingestion, skip directly to an async job design**.
   - Use a background worker and per-file status tracking.
   - Optionally allow archive upload as a convenience front-end, but only if it feeds the same async pipeline.

3. **Do not make synchronous archive extraction the primary first release**.
   - It is the worst fit with the current request limits and the hardest to make safe.

4. **Plan a second step for streaming/resumable uploads if files are large**.
   - tus is the best fit when reliability over unstable connections matters.

5. **Add non-negotiable safeguards regardless of option**.
   - duplicate-path detection;
   - overwrite policy;
   - batch size and byte-size caps;
   - idempotency key support;
   - automated unit and feature coverage under the existing 90% gate.

## Recommendation summary

- **Fastest delivery:** synchronous `bulk_write` for small batches.
- **Best long-term design:** asynchronous ingestion job with per-file status.
- **Best large-file reliability:** async job plus resumable upload.
