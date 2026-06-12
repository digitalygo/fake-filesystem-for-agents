---
status: completed
created_at: 2026-06-10
files_edited:
  - README.md
  - docs/api.md
  - docs/openapi.yml
  - substrate/traces/operations/2026-06-10-api-consumer-documentation-and-openapi.md
rationale: Publish consumer-facing API documentation and a machine-readable OpenAPI contract so downstream teams can build client libraries against the current HTTP surface with fewer implicit assumptions.
supporting_docs:
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md
  - substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md
  - substrate/traces/plans/2026-06-09-api-and-command-surface.md
  - substrate/traces/operations/2026-06-10-phase-3-api-command-surface-completed.md
---

# API consumer documentation and OpenAPI completed

## Summary of changes

Added a root `README.md`, a detailed `docs/api.md` reference, and a machine-readable `docs/openapi.yml` contract for the virtual filesystem API. The new documentation explains the Docker-first local entrypoint, the shared command endpoint, per-command request fields, binary download behavior, and the command-level error model that downstream libraries must preserve.

## Technical reasoning

The repository already had an implemented HTTP surface but no consumer-facing documentation or OpenAPI artifact. That gap made client-library work unnecessarily dependent on reading Go handlers, service code, and feature tests. The new documentation packages the verified behavior into two layers: human-readable onboarding and reference material in Markdown, plus an OpenAPI 3.0.3 document for tooling, code generation experiments, and SDK wrapper planning.

The documentation deliberately reflects the current implementation rather than the aspirational directive wording when those differ. In particular, it documents the effective `glob` limit of 200 results caused by the current shared `limit` clamping sequence in `cmd/api/main.go`, and it keeps the transport semantics explicit: command-level failures remain HTTP 200 with error text in `response`, while binary success and binary command errors share the same endpoint and must be distinguished by content type.

## Impact assessment

- Downstream software teams now have a stable starting point for API integrations without reverse-engineering the repository.
- Future SDK authors can rely on `docs/openapi.yml` for contract exploration while still using `docs/api.md` for implementation quirks that are awkward to encode in OpenAPI alone.
- The repository now exposes a clearer distinction between documented contract, actual runtime behavior, and known implementation quirks, which should reduce accidental client assumptions.

## Validation steps

- Read and verified the relevant contract and implementation sources directly: `cmd/api/main.go`, `internal/vfs/service/service.go`, `internal/platform/path/path.go`, `tests/feature/api_test.go`, `compose.yaml`, and `internal/platform/config/config.go`.
- Read the relevant directives, expectations, plan, and prior API operation record before delegating documentation work.
- Reviewed the actual contents of `README.md`, `docs/api.md`, and `docs/openapi.yml` after subagent handoff and sent follow-up correction tasks where the first drafts overstated or misstated runtime behavior.
- Confirmed the working tree contains only the intended documentation additions.
- Skipped the mandatory security review gate because this change set is documentation-only and non-executable, including the OpenAPI YAML contract.

---

## Update 2026-06-11: `convert_file` documentation added

### Reasoning

The `convert_file` command was implemented in a later deliverable but lacked consumer-facing documentation. The original operation covered the command surface as it existed on 2026-06-10. This update extends the documentation without rewriting the original record.

### Files changed

- `README.md`: added converter sidecar to architecture section, updated readiness check description, added convert_file quick-start examples
- `docs/api.md`: added `convert_file` command section with full parameters table, supported format matrix, explicit limitations, template behavior, output persistence rules, and error model; added convert_file-specific fields to the common request fields table; added quirk #11 about text vs binary output routing
- `docs/openapi.yml`: added `convert_file` to the command enum; added 4 example request bodies (document, template, media, image); added 2 response examples (success, error); added 14 new properties to the CommandRequest schema (`template_path`, `video_codec`, `audio_codec`, `video_bitrate`, `audio_bitrate`, `width`, `height`, `frame_rate`, `sample_rate`, `channels`, `preset`, `crf`, `start_time`, `duration`); updated `source`, `destination`, and `overwrite` used-by lists; added format matrix and limitations to the command endpoint description

### Implementation limitations documented

- PDF input is not supported
- xlsx, csv, tsv are source-only (not valid document targets)
- Support is pair-based, not all-to-all
- Media support is by common extension allowlist, not arbitrary ffmpeg passthrough
- Template behavior: `--reference-doc` for docx/odt targets, `--template` otherwise
- Converted text outputs (md, txt, html, csv, tsv) are stored as ContentText; binary outputs (pdf, docx, odt, rtf, media) are stored in blob storage
- Conversion validation failures return HTTP 200 (command-style errors); 500 only for infrastructure failures
- Converter sidecar must be running and reachable (via `CONVERTER_URL` env var)

### Validation

- Read the actual implementation sources: `cmd/api/main.go`, `internal/vfs/service/service.go`, `internal/converter/format.go`, `cmd/converter/main.go`, `internal/platform/config/config.go`, `compose.yaml`
- All format lists, limitations, and behaviors are verified against the code, not against aspirational directives
