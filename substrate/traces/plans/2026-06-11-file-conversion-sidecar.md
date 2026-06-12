---
status: draft
created_at: 2026-06-11
---

# Plan for file conversion through an internal sidecar

## Problem statement

The repository needs a new file-conversion capability that can transform VFS-managed documents with pandoc and audio/video files with ffmpeg, while preserving the existing absolute-path API model, stable command-style responses, Docker-first runtime, and repository-wide testing/security gates. The main design challenge is to add controlled conversion without turning the API process into a general shell executor or weakening the current runtime hardening.

## Decision summary

- Expose the feature as a new command on the existing public surface: `POST /v1/filesystem/commands/convert_file`.
- Keep the public request path-based: callers provide VFS source and destination paths, not raw uploads.
- Implement pandoc and ffmpeg execution in a new internal `converter` sidecar service on the Compose network, not inside the public API process.
- Keep the API process responsible for request validation, VFS/blob reads, converter orchestration, output persistence, and command-style responses.
- Treat the user clarification as the governing interpretation of the shell-execution directive for this task: a closed, allowlisted conversion operation is acceptable, but arbitrary shell execution remains forbidden.
- Support document conversions only for a verified first-pass matrix that pandoc can actually handle in this stack:
  - source formats: `md`, `docx`, `odt`, `txt`, `rtf`, `html`, `csv`, `tsv`, `xlsx`
  - target formats: `md`, `docx`, `odt`, `txt`, `rtf`, `html`, `pdf`
  - explicitly reject unsupported pairs such as PDF input and spreadsheet/table outputs that pandoc does not provide directly.
- Support common media formats through ffmpeg with a closed allowlist of options and formats, not arbitrary passthrough flags.
- Use pandoc templates when provided:
  - `--reference-doc` for `docx` and `odt` targets
  - `--template` for other pandoc targets when supported by pandoc
- Produce PDFs through pandoc with `--pdf-engine=typst` inside the sidecar to avoid introducing a larger TeX toolchain.

## Target state

After implementation, the repository should provide:

- a new `convert_file` command on the existing API surface;
- a new internal conversion client package used by the API/service layer;
- a new `cmd/converter` sidecar binary and Compose service;
- sidecar runtime images with `pandoc`, `ffmpeg`, and `typst` installed;
- strict per-format and per-option validation for conversion requests;
- readiness checks that include the converter dependency;
- persistence of converted outputs back into the VFS with correct text/blob handling and MIME types;
- updated docs and OpenAPI for the new command and its supported parameters;
- unit tests, handler tests, feature tests, and a final security review for the new executable surface.

## Step-by-step procedure

1. **Freeze the conversion contract before coding**
   - Define the request schema additions in `cmd/api/main.go` and `docs/openapi.yml` terms before implementation.
   - Expected request fields:
     - `source`
     - `destination`
     - `overwrite`
     - `template_path`
     - media options allowlist such as `video_codec`, `audio_codec`, `video_bitrate`, `audio_bitrate`, `width`, `height`, `frame_rate`, `sample_rate`, `channels`, `preset`, `crf`, `start_time`, `duration`
   - Define stable shell-style error strings for unsupported pairs, unsupported template usage, output collisions, and converter failures.
   - Expected assignment: `go-dev` plus `documentation-writer` for contract wording follow-up.

2. **Add converter configuration and dependency wiring**
   - Extend `internal/platform/config/config.go` with converter URL and timeout settings.
   - Construct the converter HTTP client in `cmd/api/main.go` and inject it into the service layer.
   - Update readiness so the API reports not ready when the converter sidecar is unavailable.
   - Expected assignment: `go-dev`.

3. **Add a converter client abstraction in the API codebase**
   - Create an internal converter client package with:
     - `Ping(ctx)`
     - document conversion request/response types
     - media conversion request/response types
   - The client should use internal HTTP only, stream source/template payloads, and never expose sidecar internals to callers.
   - Expected assignment: `go-dev`.

4. **Build the converter sidecar service**
   - Add a new `cmd/converter` binary with:
     - `GET /healthz`
     - `POST /document/convert`
     - `POST /media/convert`
   - Document path-independent temp-file handling per request.
   - Use `exec.CommandContext` with explicit argument arrays, no shell, no user-provided arbitrary flags.
   - Use pandoc for document flows and ffmpeg for media flows.
   - Use `--pdf-engine=typst` for PDF targets.
   - Expected assignment: `go-dev`.

5. **Add sidecar container/runtime support**
   - Extend `Dockerfile` with a `converter` target that includes `pandoc-cli`, `ffmpeg`, `typst`, and the converter binary.
   - Extend `compose.yaml` with a new internal-only `converter` service and healthcheck.
   - Keep hardening aligned with repo posture: non-root, no host port, `read_only`, `tmpfs`, `cap_drop`, `no-new-privileges`.
   - Increase or otherwise revisit API write-timeout behavior only as much as needed for synchronous conversions.
   - Expected assignment: `docker-specialist` plus `go-dev` if `httpserver` timeout tuning is required.

6. **Implement `convert_file` orchestration in the service layer**
   - Add a new `ConvertFile` service method that:
     - validates source, destination, and optional template path;
     - loads the source node and template node from VFS/blob storage;
     - classifies document vs media conversion from extensions/MIME allowlists;
     - sends the conversion request to the sidecar;
     - persists the result back into VFS using text storage for textual outputs and blob storage for binary outputs;
     - preserves overwrite safety and deterministic error text.
   - Add internal helpers for:
     - opening VFS file content as a stream;
     - storing streamed binary results with specific MIME types;
     - storing textual conversion results so `read_file` and similar commands keep working.
   - Expected assignment: `go-dev`.

7. **Extend handler validation and transport tests**
   - Update `CommandRequest`, `validateRequestFields`, and command dispatch in `cmd/api/main.go`.
   - Add handler tests for:
     - missing required fields;
     - invalid absolute paths;
     - command success path;
     - infrastructure error sanitization;
     - readiness with converter unavailable.
   - Expected assignment: `go-dev`.

8. **Add service-unit coverage for supported and rejected flows**
   - Cover at minimum:
     - document conversion success with text output;
     - document conversion success with binary output;
     - media conversion success;
     - unsupported source/target pair rejection;
     - missing source/template rejection;
     - destination exists without overwrite;
     - converter timeout/failure sanitization;
     - text-output persistence vs blob-output persistence.
   - Expected assignment: `go-dev`.

9. **Add feature tests against the Docker stack**
   - Extend `tests/feature/api_test.go` and, if needed, `tests/feature/run.sh` to cover:
     - markdown → docx with template;
     - markdown → pdf;
     - docx → markdown;
     - small media conversion with allowlisted options;
     - failure behavior for unsupported conversion pairs.
   - Keep fixtures deterministic and small enough for CI.
   - Expected assignment: `go-dev` plus `docker-specialist` if stack orchestration needs adjustment.

10. **Update documentation and OpenAPI**
    - Update `README.md`, `docs/api.md`, and `docs/openapi.yml` to reflect actual supported inputs, outputs, template behavior, media options, and known limitations.
    - Be explicit that support is pair-based, not “all-to-all.”
    - Expected assignment: `documentation-writer`.

11. **Run repository verification and security review**
    - Run `make fmt`, `make lint`, `make test`, and `make smoke`.
    - Run `security-review-specialist` against all modified executable/runtime-affecting files.
    - Read any generated review under `substrate/traces/reviews/` and remediate via subagents if needed.
    - Expected assignment: orchestrator verification plus `security-review-specialist` and follow-up `go-dev`/`docker-specialist` tasks if findings appear.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Pandoc cannot support every listed format in both directions | High | Publish and enforce a verified supported-pairs matrix; reject unsupported pairs with stable command text |
| PDF generation introduces heavy runtime/toolchain requirements | Medium | Use `typst` as the PDF engine in the sidecar instead of a full LaTeX stack |
| Long-running conversions exceed current HTTP timeouts | High | Revisit API write timeout deliberately and bound converter timeouts explicitly |
| Media parameter surface becomes an injection vector | High | Use a fixed allowlist of fields and build ffmpeg args internally with no raw passthrough |
| Text outputs become unreadable through existing VFS commands | High | Persist textual outputs into `content_text`, not only blob storage |
| Converter availability is invisible to readiness | Medium | Include converter ping in readiness and Compose health wiring |
| Temp files leak or persist after failure | Medium | Use per-request temp dirs, `defer` cleanup, and security review of failure paths |
| Tests become flaky due to heavyweight fixtures | Medium | Use tiny deterministic fixture files and keep media conversion scenarios minimal in CI |

## Success criteria

- [ ] `POST /v1/filesystem/commands/convert_file` exists on the public API surface.
- [ ] The feature uses a dedicated internal sidecar instead of direct pandoc/ffmpeg execution inside the main API process.
- [ ] Document template support works when a target format supports it, with VFS-provided template files.
- [ ] Media conversion exposes only a bounded allowlist of common parameters.
- [ ] Unsupported conversion pairs fail with stable command-style messages rather than 500s.
- [ ] API readiness fails when the converter dependency is unavailable.
- [ ] Repository-wide tests and the 90% coverage gate still pass.
- [ ] Docs and OpenAPI describe the implemented behavior and limitations accurately.
- [ ] A final security review has covered the new sidecar, API command, runtime config, and container changes.

## Research references

- `substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md`
- `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
- `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
- `substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md`
- `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
- `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
- `substrate/expectations/virtual-filesystem/EXP-high-confidence-automated-test-coverage.md`
- `substrate/traces/operations/2026-06-10-phase-3-api-command-surface-completed.md`
- `substrate/traces/operations/2026-06-10-api-consumer-documentation-and-openapi.md`
- `substrate/traces/reviews/2026-06-10-phase-3-vfs-api-security-review.md`
- <https://pandoc.org/MANUAL.html>
- <https://pandoc.org/pandoc-server.html>
- <https://pkgs.alpinelinux.org/package/v3.22/community/x86_64/pandoc-cli>
- <https://pkgs.alpinelinux.org/package/v3.22/community/x86_64/typst>
- <https://pkgs.alpinelinux.org/package/v3.22/community/x86/ffmpeg>
- <https://www.ffmpeg.org/documentation.html>
- <https://cheatsheetseries.owasp.org/cheatsheets/File_Upload_Cheat_Sheet.html>
