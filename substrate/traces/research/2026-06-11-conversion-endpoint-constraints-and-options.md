---
status: completed
created_at: 2026-06-11
---

# Conversion endpoint constraints and options

## Scope

Assess the feasibility of adding a file-conversion endpoint for document formats via pandoc and audio/video formats via ffmpeg inside the current virtual-filesystem API, including directive compliance, repository architecture fit, runtime implications, and secure implementation options.

## Executive summary

The requested feature is technically feasible, but the current repository rules create a verified blocker for a direct in-process pandoc/ffmpeg implementation. The critical directive at `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md:187` says “Do not execute shell commands on behalf of callers,” while the user request explicitly requires pandoc and ffmpeg. The highest-confidence path is an isolated conversion sidecar service that the Go API calls over HTTP, but that still requires an explicit human decision to approve or amend the current directive scope before implementation starts.

## What I reviewed

- Repository directives and expectations:
  - `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
  - `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
  - `substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md`
  - `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
  - `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
  - `substrate/expectations/virtual-filesystem/EXP-high-confidence-automated-test-coverage.md`
- Current implementation and runtime files:
  - `cmd/api/main.go`
  - `cmd/api/main_test.go`
  - `internal/vfs/service/service.go`
  - `internal/vfs/service/service_test.go`
  - `internal/platform/config/config.go`
  - `internal/platform/httpserver/server.go`
  - `internal/platform/blob/blob.go`
  - `internal/platform/path/path.go`
  - `internal/vfs/repository/repository.go`
  - `Dockerfile`
  - `compose.yaml`
  - `tests/feature/api_test.go`
  - `tests/feature/run.sh`
  - `scripts/coverage/run.sh`
  - `README.md`, `docs/api.md`, `docs/openapi.yml`
- Existing trace records:
  - `substrate/traces/operations/2026-06-10-phase-3-api-command-surface-completed.md`
  - `substrate/traces/operations/2026-06-10-api-consumer-documentation-and-openapi.md`
  - `substrate/traces/reviews/2026-06-10-phase-3-vfs-api-security-review.md`
- Web research anchored on `date` run at `2026-06-11`, including pandoc manual/server docs, pandoc security advisories, ffmpeg documentation, and OWASP file-upload guidance.

## Findings

### Directive blocker

- Verified blocker: `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md:187` forbids executing shell commands on behalf of callers.
- The same directive also fixes the current API contract around `POST /v1/filesystem/commands/{command}` and requires stable `response`-based command outcomes (`...responses.md:24-29`).
- The foundation directive expects a single stateless Go API process and Docker-first execution (`substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md:25-43`).

### Current codebase fit

- The API already centralizes command routing in `cmd/api/main.go:181-246`, so a conversion feature could fit as a new command if policy allowed it.
- Service orchestration is concentrated in `internal/vfs/service/service.go`, with clean repository/blob abstractions suitable for path-based input and output files.
- The current API container is intentionally hardened: non-root user in `Dockerfile:12-16`, `cap_drop: ALL`, `read_only: true`, and `/tmp` mounted `noexec` in `compose.yaml:194-200`.
- The current request-body limit is 10 MiB (`cmd/api/main.go:82`, `README.md:55`), which is acceptable for document conversions but too restrictive for many media conversions if the API were to accept raw uploads inline.

### Testing and documentation obligations

- Any new externally visible behavior must add unit and feature tests and preserve the 90% repository-wide coverage gate (`substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md:24-44`, `:55-79`).
- The existing docs pattern requires updating `README.md`, `docs/api.md`, and `docs/openapi.yml` to reflect actual implementation behavior.

### Pandoc and ffmpeg implementation options

- Pandoc supports reference templates for `docx`, `odt`, and `pptx` via `--reference-doc`, but only style and document-property information is reused; document body content in the template is ignored. Source: <https://pandoc.org/MANUAL.html#option--reference-doc>
- Pandoc supports structural templates via `--template` for formats such as HTML and LaTeX/PDF workflows. Source: <https://pandoc.org/MANUAL.html>
- `pandoc-server` avoids local shelling from the Go API and exposes a JSON API, but it does not support PDF generation because it runs in `PandocPure`. Source: <https://pandoc.org/pandoc-server.html>
- ffmpeg is normally driven through CLI execution; safe exposure requires strict allowlisting of formats/flags, resource limits, temp-file isolation, and no-shell argument passing. Sources: <https://www.ffmpeg.org/documentation.html>, <https://cheatsheetseries.owasp.org/cheatsheets/File_Upload_Cheat_Sheet.html>

### Feasible architectures

1. **Direct exec inside the Go API**
   - Best technical fit with the existing command router.
   - Not compliant with the verified directive blocker.

2. **New top-level endpoint inside the same Go API that still execs pandoc/ffmpeg**
   - Same policy problem as option 1.

3. **In-process library-only approach**
   - Not realistic for the requested scope because pandoc is not available as a pure Go replacement and ffmpeg-class transcoding still pulls in native runtime complexity.

4. **Isolated conversion sidecar service on the internal Compose network**
   - Highest-confidence option.
   - Keeps the main Go API free from local shell execution while still allowing pandoc/ffmpeg in a dedicated container with its own limits.
   - Fits the existing repository pattern of internal service dependencies such as Postgres and blob storage.

5. **External managed conversion service**
   - Also avoids local exec in the API.
   - Adds operational and trust complexity beyond the current local-stack model.

## Analysis

The blocker is not technical uncertainty; it is a verified governance conflict between the user requirement and a critical repository directive. The cleanest path that preserves the current Go API shape, existing storage abstractions, and most of the hardening posture is to keep the virtual-filesystem API responsible for validation, path lookup, blob/text retrieval, and persistence, while delegating actual format conversion to a separate internal service. That approach still changes product scope and still needs explicit approval because it introduces shell-driven conversion somewhere in the delivered system, even if not inside the API process itself.

## Recommendations

1. **Get an explicit human decision first**
   - Approve a directive amendment or scoped exception for conversion work, because `...responses.md:187` is a hard blocker as written.

2. **If approved, implement an internal converter sidecar**
   - Add a dedicated container with pandoc and ffmpeg.
   - Keep the public API path-based and reuse the current JSON command envelope.
   - Store outputs back into the VFS instead of returning large payloads inline.

3. **Constrain the first version aggressively**
   - Documents: explicit allowlist of input/output pairs, optional template/reference-doc path where the target format supports it.
   - Media: explicit allowlist for the most common ffmpeg flags only.
   - Enforce timeouts, file-size limits, and strict temp-file cleanup.

4. **Preserve repository quality gates**
   - Add service tests, handler tests, feature tests, docs updates, and a final security review before calling the work complete.
