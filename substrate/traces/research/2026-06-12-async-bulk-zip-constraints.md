---
status: completed
created_at: 2026-06-12
---

# Async bulk upload and zip endpoint constraints

## Scope

Assess the repository fit for an asynchronous bulk-upload capability that can also create and extract zip archives, with the endpoint disabled by default and enabled through environment configuration.

## Executive summary

The repository has a strong foundation for safe file persistence, but it does not yet have any job system, polling resource, or background worker. The existing command surface is synchronous (`cmd/api/main.go:232-278`), request bodies are capped at 10 MiB (`cmd/api/main.go:88`, `cmd/api/main.go:397-402`), and the API container is limited to 256 MiB RAM (`compose.yaml:239-250`). That makes true archive upload, extraction, and large bulk ingestion a poor fit for the current synchronous path. The safest architecture is to add an env-gated async job feature, persist job state in PostgreSQL, and execute zip creation/extraction inside that job pipeline with strict archive safety limits.

## What I reviewed

- Developer directives and expectations already loaded for the virtual filesystem and testing areas
- Current implementation:
  - `cmd/api/main.go`
  - `internal/platform/config/config.go`
  - `internal/platform/blob/blob.go`
  - `internal/platform/blob/s3.go`
  - `internal/platform/httpserver/server.go`
  - `internal/vfs/service/service.go`
  - `compose.yaml`
- Existing traces:
  - `substrate/traces/plans/2026-06-09-api-and-command-surface.md`
  - `substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md`
  - `substrate/traces/research/2026-06-12-bulk-upload-options.md`
- Subagent outputs:
  - `codebase-locator`
  - `codebase-analyzer`
  - `codebase-pattern-finder`
  - `web-researcher`
- Web sources:
  - Go traversal-resistant file APIs: <https://go.dev/blog/osroot>
  - RFC 9110: <https://www.rfc-editor.org/info/rfc9110/>
  - RFC 7578: <https://www.rfc-editor.org/info/rfc7578/>
  - tus protocol: <https://tus.io/protocols/resumable-upload.html>
  - Snyk zip slip research: <https://security.snyk.io/research/zip-slip-vulnerability>
  - Android zip path traversal guidance: <https://developer.android.com/privacy-and-security/risks/zip-path-traversal>

## Findings

### Architectural fit

1. The repository has no async job framework yet.
   - All commands are executed inline through a single handler switch (`cmd/api/main.go:207-291`).
   - There is no queue, no job table, and no status endpoint in the current codebase.

2. The blob layer already supports staged persistence.
   - `TempUpload`, `CommitTemp`, and `AbortTemp` exist in the blob abstraction (`internal/platform/blob/blob.go:16-31`).
   - The S3 implementation provides the full temp-token lifecycle (`internal/platform/blob/s3.go:139-225`).
   - This is a strong match for async archive creation and extraction, where outputs should not become visible until the job step succeeds.

3. The service layer already contains a reusable "long work, then transactional persist" pattern.
   - `ConvertFile` performs expensive work before revalidating destination state and persisting via transaction (`internal/vfs/service/service.go:1306-1710`).
   - The same pattern fits zip extraction and zip creation job stages.

4. Optional feature wiring already exists as a repository pattern.
   - `CONVERTER_URL` is optional in config (`internal/platform/config/config.go:51`, `internal/platform/config/config.go:55-75`).
   - The API only wires the converter when configured (`cmd/api/main.go:65-69`).
   - This is the cleanest precedent for an env-gated bulk endpoint.

### Verified constraints

1. Current synchronous transport limits are too tight for real archive operations.
   - 10 MiB command body limit (`cmd/api/main.go:88`, `cmd/api/main.go:397-402`).
   - 15 second read timeout and 30 second write timeout (`internal/platform/httpserver/server.go:27-37`).
   - 256 MiB API memory limit and 64 MiB `/tmp` tmpfs (`compose.yaml:239-250`).

2. Binary writes are still memory-heavy.
   - `write_file` base64-decodes binary payloads fully in memory before upload (`internal/vfs/service/service.go:820-825`).
   - `TempUpload` itself currently does `io.ReadAll` (`internal/platform/blob/s3.go:139-140`).

3. Zip create/extract should not be exposed as a default-on path.
   - Archive extraction adds zip slip, zip bomb, duplicate-entry, symlink, and nested-archive risks.
   - Web research confirms safe defaults should reject traversal, symlinks, encrypted archives, recursive nesting, and unsafe size/count ratios.

### Security implications for zip support

Recommended baseline policy from web research:

- reject absolute or traversal entry names;
- reject symlinks and hardlinks by default;
- enforce max file count, max total extracted size, max per-file size, max nesting depth, and compression-ratio limits;
- extract into staging first and only publish on success;
- return machine-readable per-entry failure reasons.

Go 1.24 `os.Root` style traversal-resistant APIs are now the preferred approach for archive extraction when available, with a canonical-path fallback if needed.

## Analysis

The requested feature is coherent if treated as one bounded subsystem:

1. **Env-gated endpoint** controls exposure.
2. **Async job layer** handles duration, progress, and partial failure.
3. **Zip create/extract job types** run inside that layer with strict safety budgets.

Trying to implement zip upload/extraction directly on the current synchronous command path would fight every verified runtime limit already present in the repository.

## Recommendations

1. Add a new env flag, default `false`, and register the bulk/archive routes only when enabled.
2. Introduce a PostgreSQL-backed job model before adding zip create/extract behavior.
3. Keep the first archive format to **zip only**.
4. Use staging plus transactional publish semantics for extraction outputs.
5. Add repository, service, handler, feature, and security tests in the same change set to preserve the 90% coverage gate.
