---
type: logic
priority: critical
area: testing
---

# Repository-wide automated testing and coverage gates

## Purpose & Context

Translate the repository quality expectation into an enforceable implementation policy for this Go-based virtual filesystem project. The repository must ship with automated unit tests, automated feature tests, and a hard repository-wide coverage gate of at least 90%, so refactors and feature work can proceed without relying on manual verification as the primary safety net.

## Actors and Roles

- **Developers and AI implementers**: Must add or update tests in the same change set as production code changes and must preserve the repository-wide coverage gate.
- **Feature test authors**: Must verify user-visible and agent-visible behavior through public interfaces, containerized dependencies, and end-to-end command flows.
- **CI runners**: Must execute the authoritative repository test and coverage commands, publish artifacts, and fail the pipeline when tests or coverage gates fail.
- **Reviewers and maintainers**: Must reject changes that lower the repository-wide quality bar, omit required test coverage, or bypass the shared coverage workflow.

## Implementation Requirements

### Test taxonomy

- Implement at least two mandatory automated test layers:
  - **Unit tests** for package-local logic, data transformations, error formatting, path normalization, coverage gate helpers, repository helpers, and command orchestration branches.
  - **Feature tests** for black-box or near-black-box verification of public behavior across HTTP endpoints, migrations, database interactions, blob storage interactions, and command-visible success or failure flows.
- Keep unit tests colocated with the package under test using standard `*_test.go` files.
- Place feature tests under a repository-owned top-level test area such as `tests/feature/` or another single documented location. Do not scatter full-stack behavior tests across unrelated directories without a shared convention.
- Treat the Docker Compose smoke test required by the virtual filesystem foundation directive as a minimal subset of the feature test suite, not as a replacement for that suite.

### Repository-wide coverage scope

- The 90% gate applies to **all first-party Go production code in the repository main module**. No package under `cmd/`, `internal/`, or any future first-party source directory may opt out of coverage accounting.
- Coverage collection must include packages beyond the immediate package under test by using repository-wide instrumentation, for example with `-coverpkg` patterns that include all first-party packages in the main module.
- Generated files may be excluded only when all of the following are true:
  - the file is reproducible from a checked-in generation source;
  - the file is clearly marked as generated;
  - the exclusion is implemented centrally in the coverage workflow, not ad hoc in individual commands.
- Vendored dependencies, tool caches, and third-party module code are out of scope for first-party repository coverage and must not be included in the denominator.
- Non-Go assets such as Markdown, SQL migrations, Dockerfiles, and Compose files do not contribute to Go statement coverage directly, but any change to them that affects runtime behavior must still be exercised by automated feature tests or migration execution in CI.

### Required behavior coverage

- Every public filesystem command must have automated tests for both success and failure behavior where the directive-defined contract requires distinguishable outcomes.
- At minimum, tests must cover:
  - absolute path validation and canonicalization;
  - `ltree` encoding and decoding edge cases;
  - `read_file` truncation, range selection, and non-text failure behavior;
  - `edit_file` no-match, ambiguous-match, and exact-single-match behavior;
  - destructive command safeguards such as overwrite, recursive, and parent-creation defaults;
  - health and readiness behavior, including dependency failure signaling;
  - binary retrieval and storage abstraction behavior.
- New packages and new exported or externally observable behaviors must not be introduced without accompanying tests in the appropriate layer.

### Coverage collection workflow

- Provide one repository-owned, version-controlled coverage entrypoint as the single source of truth, for example a script under `scripts/coverage/` or a Go helper binary under `cmd/`.
- The unit-test stage must:
  - execute `go test` across the repository packages;
  - use repository-wide coverage instrumentation rather than package-local-only defaults;
  - emit machine-readable artifacts suitable for later merging and reporting.
- The feature-test stage must:
  - build coverage-instrumented binaries with Go's integration coverage support;
  - run them with `GOCOVERDIR` configured to a persistent artifact directory;
  - execute feature tests against the same public interfaces and containerized dependencies used by the product.
- The reporting stage must:
  - merge unit-test coverage artifacts and feature-test coverage artifacts into one repository-wide result;
  - publish both a machine-readable artifact and a human-readable summary;
  - fail with a non-zero exit code when total coverage drops below 90.0%.
- Do not duplicate coverage math in multiple CI workflows. CI and local development commands must call the same authoritative repository entrypoint.

### CI and merge gates

- Pull requests and protected-branch merges must fail when:
  - any required unit test fails;
  - any required feature test fails;
  - coverage artifacts are missing or unreadable;
  - merged repository-wide coverage is below 90.0%.
- The repository must publish coverage as a build artifact for every protected-branch pipeline and for pull requests where coverage is evaluated.
- A change that modifies runtime behavior is incomplete until the relevant unit and feature tests are present in the same change set.
- Temporary threshold reductions, package-level exemptions, or skip-by-default feature tests are forbidden unless authorized by a new directive that explicitly documents the exception and its expiry conditions.

### Test isolation and determinism

- Unit tests must run without external network access and must prefer in-memory or local deterministic fixtures.
- Feature tests must use isolated containerized dependencies and must not rely on shared developer-local databases, buckets, or manually seeded state.
- Feature tests must synchronize on explicit readiness signals, health endpoints, or deterministic setup completion. Do not rely on fixed sleep intervals as the primary orchestration mechanism.
- Test fixtures, helper builders, and golden data must remain version-controlled and deterministic so failures are reproducible in CI and locally.

## Inputs & Outputs

- **Inputs**:
  - first-party Go source packages in the repository;
  - unit test files and feature test suites;
  - coverage-instrumented binaries and test commands;
  - containerized dependencies required for feature verification.
- **Outputs**:
  - unit test results;
  - feature test results;
  - merged repository-wide coverage artifacts and summaries;
  - CI pass or fail status tied directly to the 90% coverage gate and required test suites.

## Edge / Failure Cases

- If a feature-test run crashes a coverage-instrumented binary before normal process exit, resulting coverage artifacts may be incomplete. The pipeline must treat missing or incomplete coverage output as a failure, not as an ignorable condition.
- If a package contains first-party production Go code but no tests, it still counts toward the repository-wide denominator and must not be excluded simply to preserve the headline percentage.
- If feature tests exercise behavior through a public interface but coverage instrumentation is missing from the corresponding binary, the run is invalid and must fail the gate rather than silently undercounting exercised code.
- If a change only edits migrations, Docker assets, or other non-Go runtime-affecting files, the author must still run and maintain the relevant feature tests that prove the behavior remains correct.
- If a package is generated and excluded from coverage, the generation path must itself remain tested or verifiable through higher-level automated checks.

## Acceptance Criteria

- [ ] The repository defines one authoritative automated command or script that runs unit tests, runs feature tests, calculates merged repository-wide coverage, and fails below 90.0%.
- [ ] Coverage accounting includes every first-party Go production package in the main module and does not allow silent opt-outs for `cmd/`, `internal/`, or future first-party source trees.
- [ ] The repository contains both unit tests and feature tests, and the feature suite exercises public virtual filesystem behavior through real runtime boundaries.
- [ ] CI fails when tests fail, when coverage artifacts are missing, or when merged repository-wide coverage is below 90.0%.
- [ ] Changes to critical behaviors such as path handling, content editing, destructive operations, readiness, and command-visible error semantics are protected by automated regression tests.
- [ ] The Docker Compose smoke flow required by the virtual filesystem foundation directive remains automated and is maintained as part of the broader feature verification strategy.

## Constraints / Non-goals

- Do not treat manual exploratory QA as a substitute for the required automated unit and feature test gates.
- Do not satisfy the 90% target by excluding ordinary first-party packages from coverage instrumentation.
- Do not maintain separate, inconsistent local and CI coverage calculations.
- Do not introduce a policy that allows repository-wide threshold waivers without a new explicit directive.
