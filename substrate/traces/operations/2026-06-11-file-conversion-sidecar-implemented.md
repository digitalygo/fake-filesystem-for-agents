---
status: completed
created_at: 2026-06-11
files_edited:
  - .gitignore
  - Dockerfile
  - cmd/api/main.go
  - cmd/api/main_test.go
  - cmd/converter/main.go
  - cmd/converter/main_test.go
  - compose.yaml
  - internal/converter/client.go
  - internal/converter/client_test.go
  - internal/converter/format.go
  - internal/converter/format_test.go
  - internal/converter/xlsx.go
  - internal/converter/xlsx_test.go
  - internal/platform/blob/s3_error_test.go
  - internal/platform/config/config.go
  - internal/platform/config/config_test.go
  - internal/vfs/repository/postgres_repo_listing_test.go
  - internal/vfs/repository/postgres_tx_internal_test.go
  - internal/vfs/service/service.go
  - internal/vfs/service/service_internal_test.go
  - internal/vfs/service/service_test.go
  - tests/feature/api_test.go
  - tests/feature/run.sh
  - README.md
  - docs/api.md
  - docs/openapi.yml
  - substrate/traces/operations/2026-06-10-api-consumer-documentation-and-openapi.md
  - substrate/traces/operations/2026-06-11-file-conversion-sidecar-implemented.md
  - substrate/traces/plans/2026-06-11-file-conversion-sidecar.md
  - substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md
  - substrate/traces/reviews/2026-06-11-conversion-sidecar-security-review.md
  - substrate/traces/reviews/2026-06-11-convert-file-lock-order-deadlock-review.md
rationale: Add a controlled `convert_file` capability backed by an internal pandoc/ffmpeg/typst sidecar while preserving the existing VFS command surface, test gate, and Docker-first workflow.
supporting_docs:
  - substrate/traces/status/2026-06-11-file-conversion-endpoint-workspace-state.md
  - substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md
  - substrate/traces/plans/2026-06-11-file-conversion-sidecar.md
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md
  - substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md
  - substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md
  - substrate/expectations/virtual-filesystem/EXP-high-confidence-automated-test-coverage.md
  - substrate/traces/operations/2026-06-10-phase-3-api-command-surface-completed.md
  - substrate/traces/operations/2026-06-10-api-consumer-documentation-and-openapi.md
  - substrate/traces/reviews/2026-06-11-conversion-sidecar-security-review.md
  - substrate/traces/reviews/2026-06-11-convert-file-lock-order-deadlock-review.md
---

# File conversion sidecar implemented

## Summary of changes

Implemented a new `convert_file` command on the existing VFS HTTP surface, added an internal converter sidecar that runs pandoc, typst, and ffmpeg, wired the API/runtime/configuration to use it, expanded unit and feature coverage until the repository gate passed again, and updated the consumer-facing docs/OpenAPI to describe the actual supported conversion matrix.

## Technical reasoning

The existing repository already had the right high-level shape for a path-based conversion feature: public callers address VFS paths through a single command endpoint, the service layer already owns orchestration, and the repository/blob abstractions already separate text storage from binary storage. The implementation therefore kept the public contract consistent by adding only one new command, `convert_file`, rather than inventing a separate top-level API.

The conversion engines themselves were isolated into a new `cmd/converter` sidecar instead of being executed inside the public API process. That preserved the API's thin transport role, let the runtime keep pandoc/typst/ffmpeg dependencies off the main binary, and made it possible to harden the converter container separately. The final code also adopted the user-approved interpretation of the shell-execution directive: the system does not expose arbitrary shell access, only a tightly scoped, allowlisted conversion operation with explicit request fields.

Several implementation details were driven by verification and security follow-up work rather than the first draft alone:

- readiness now includes the converter dependency;
- the converter runs on a dedicated internal Compose network and no longer shares direct reachability with postgres/blob storage;
- conversion persistence revalidates destination state in a transaction after the sidecar call so stale destination IDs are not written back;
- converter request handling now uses body limits, multipart cleanup, output-size checks, and conversion timeouts;
- lock ordering for convert-file persistence was aligned with the repository's broader mutation ordering to avoid parent/child deadlocks.

## Impact assessment

- The repository now supports controlled document/media conversion through the same path-based interaction model already used for other file operations.
- Text conversion outputs remain readable through `read_file`, while binary outputs stay aligned with the existing blob-storage and binary-download flow.
- The Docker-first local stack now includes a converter service as a first-class dependency of the API.
- The repository-wide coverage gate still passes after the feature, with `make test` and `make smoke` both succeeding at verification time.
- Security hardening improved during implementation, but the latest review still records remaining caveats for untrusted production traffic: the current build is acceptable for trusted/local use, not yet for fully untrusted high-volume conversion workloads without further hardening.

## Validation steps

- Read all relevant directives, expectations, status records, plan/research traces, implementation files, and the updated docs/OpenAPI before and after each major subagent handoff.
- Verified the actual file contents of modified runtime, service, converter, test, and documentation files directly rather than relying on subagent completion messages.
- Ran Markdown lint workflow after the trace/doc updates:
  - synced `.markdownlint.json` and `.markdownlintignore`
  - ran `npx markdownlint-cli "**/*.md" --config .markdownlint.json --ignore-path .markdownlintignore --dot --fix`
- Ran repository verification commands directly from the orchestrator after remediation rounds:
  - `make lint`
  - `make test`
  - `make smoke`
- Final successful verification run showed:
  - unit-test coverage `90.3%`
  - merged coverage `91.1%`
  - feature/smoke flow green with `16/16` feature checks passing
- Ran `security-review-specialist` multiple times and read the resulting review files at:
  - `substrate/traces/reviews/2026-06-11-conversion-sidecar-security-review.md`
  - `substrate/traces/reviews/2026-06-11-convert-file-lock-order-deadlock-review.md`

## Security caveat

Do not treat this change set as production-safe for untrusted conversion traffic yet. The final security review still leaves one medium availability finding and one low residual finding open, centered on conversion resource-exhaustion scope and residual pandoc-side local/API fetch risk. The feature is acceptable for trusted or local use, but the remaining findings should be validated and, if necessary, further remediated with the primary security workflow before broader production exposure.
