---
status: completed
created_at: 2026-10-17
updated_at: 2026-10-18
files_edited:
  - cmd/api/main.go
  - cmd/api/readiness.go
  - cmd/api/readiness_fakes_test.go
  - cmd/api/readiness_http_test.go
  - cmd/api/readiness_internal_test.go
  - cmd/api/readiness_timeout_test.go
  - cmd/api/run_internal_test.go
  - internal/platform/config/config.go
  - internal/platform/config/config_test.go
  - internal/platform/config/readiness_test.go
  - internal/platform/blob/blob.go
  - internal/platform/blob/s3.go
  - internal/platform/blob/s3_ping_diagnostics_test.go
  - internal/platform/blob/s3_ping_response_test.go
  - internal/platform/blob/s3_ping_transport_test.go
  - compose.yaml
  - README.md
  - docs/api.md
  - docs/readiness-release.md
  - go.mod
  - go.sum
  - scripts/coverage/run.sh
  - tests/feature/run.sh
  - tests/feature/compose.coverage.yaml
  - tests/feature/coverage.Dockerfile
  - tests/feature/coveragesupport/converter_coverage_flush.go
  - .github/scripts/tests/test_coverage_harness.py
rationale:
  - Prevent false dependency failures caused by sequential checks exhausting a shared five-second readiness budget.
  - Preserve fail-closed readiness and sanitize S3 diagnostics without changing storage permissions.
  - Collect fresh coverage from all three instrumented application binaries and close the unchanged global coverage gate.
supporting_docs:
  - ../../directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md
  - ../../directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - ../../directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - ../../expectations/virtual-filesystem/EXP-high-confidence-automated-test-coverage.md
  - ../../../docs/readiness-release.md
---

# Readiness budget and diagnostics patch

## Summary of changes

Prepared an uncommitted local patch with validated `READINESS_TIMEOUT`, defaulting to `15s`, concurrent dependency checks under one request-derived total budget, sanitized S3 error categories, and a `20s` local API healthcheck timeout. The matching Swarm API settings were changed in the sibling repository.

The initial unit-only phase was blocked by missing feature-suite and global coverage evidence. The update below closes that blocker after explicit approval for disposable local integration testing: the full gate passed at 91.9%, and quality and security reviews passed. Production operations and image publication remain unauthorized.

## Technical reasoning

The original `/readyz` called PostgreSQL, root persistence, S3, and converter sequentially under one five-second context. A late converter error could therefore reflect an exhausted budget rather than a converter failure. There was no evidence establishing S3 permission failure.

The patch starts independent database, blob, and optional converter groups concurrently. PostgreSQL ping and root persistence remain sequential within the database group; root is skipped after ping failure or context exhaustion. A bounded, buffered result channel preserves available real failures without canceling siblings on first failure. Timeout and cancellation produce aggregate diagnostics instead of falsely reporting pending dependencies as unreachable. Real failures still return HTTP 503, and the healthy response remains exactly `{"status":"ready"}`.

S3 probe errors retain only safe categories or standard context causes, never raw AWS or transport errors. HTTP 401/403 means the request was rejected, not a proven IAM root cause. The zero-byte, prefix-scoped Put/Delete probe remains enabled with one SDK attempt per operation; data-operation retries are unchanged. Cleanup remains best effort within the same total budget, so a deadline after a successful write can leave a non-addressable zero-byte object. No bucket-level probe or permission change was introduced.

Independent inspection corrected three attribution defects before final verification: context errors from the root query were initially labeled as ltree failure, cleanup markers initially hid wrapped context causes, and network timeouts with a still-live parent were initially mapped to storage unavailability. Deterministic regression tests now cover all three, preserving actual HTTP response precedence over a later or wrapped timeout. The new S3 tests were split by lifecycle, HTTP response, and transport behavior without removing assertions.

## Impact assessment

- `git pull --ff-only` ran before changes. FFS advanced from `d446afa` to `688a99b722fe8825968fc0472293b602dc8a3f6f` on the default branch `alpha`; the initial worktree was clean.
- The baseline equals tag `v1.1.0-alpha.3`. This patch adds no migration relative to that tag; deployed database state was not inspected.
- Swarm stayed on its default branch `main` at `0452ec5e620f60c99534e3304365bc30da748633` after pull. Image pins, other healthchecks, secrets, S3 configuration, networks, and permissions remain unchanged.
- See the [release checklist](../../../docs/readiness-release.md) for consent-gated integration checks, coherent scanned image publication, digest updates, deployment, verification, and rollback. Current image pins do not contain this uncommitted fix.
- No live dependency probe, publication, deployment, restart, migration, or retry of the 60 documents occurred. No ephemeral service was started. A detached baseline-verification worktree was removed after use.

## Validation steps

The orchestrator independently ran the following with native Go `1.26.9`, matching the pinned repository version. `POSTGRES_DSN`, `FFS_TEST_DSN`, and `READINESS_TIMEOUT` were removed from the verification environment so ambient credentials could not activate managed database integration tests. Existing no-DSN integration skips were not altered.

```bash
env -u POSTGRES_DSN -u FFS_TEST_DSN -u READINESS_TIMEOUT GOTOOLCHAIN=go1.26.9 \
  go test -p=1 -count=1 -coverpkg=./... -coverprofile=/tmp/ffs-readiness-final.cover ./...
env -u POSTGRES_DSN -u FFS_TEST_DSN -u READINESS_TIMEOUT GOTOOLCHAIN=go1.26.9 \
  go test -race -count=1 ./...
env -u POSTGRES_DSN -u FFS_TEST_DSN -u READINESS_TIMEOUT GOTOOLCHAIN=go1.26.9 \
  go test -race -count=25 -shuffle=on \
  -run 'TestReadyz|TestReadiness|TestBlobReadiness|TestCollectReadiness|TestRunReadiness|TestPing|TestClassifyPingError' \
  ./cmd/api ./internal/platform/config ./internal/platform/blob
GOTOOLCHAIN=go1.26.9 go vet ./...
GOTOOLCHAIN=go1.26.9 go build ./cmd/api ./cmd/migrate ./cmd/converter
GOTOOLCHAIN=go1.26.9 go mod verify
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s .github/scripts/tests -v
podman compose -f compose.yaml config --quiet
podman compose -f compose.yaml --profile app config --quiet
git diff --check
```

All listed tests, build, vet, module integrity, Compose rendering, and whitespace checks passed. Python CI tests: 123 passed. New timing tests use `testing/synctest`, in-memory transports, and synchronization rather than real dependencies. Go formatting was checked without rewriting files. Optional `staticcheck` and `govulncheck` binaries were unavailable and were not run.

| Evidence | Result |
| --- | --- |
| Baseline global unit coverage, Go 1.26.9 | 80.1% |
| Patch global unit coverage, Go 1.26.9 | 80.9% |
| Executable diff coverage | 200/202 statements, 99.0% |
| New readiness implementation | 123/123 statements, 100% |
| Config executable diff | 12/12 statements, 100% |
| S3 executable diff | 57/59 statements, 96.6% |
| Main wiring executable diff | 8/8 statements, 100% |
| Focused security review | PASS |
| Initial quality judgment | FAIL, integration and global coverage gate pending at the unit-only phase |

Diff coverage counts instrumented blocks intersecting added or modified production lines, including the whole new readiness implementation. It supplements rather than replaces the authoritative global gate. The initial 82.3% baseline used host Go 1.27.1; it was superseded by a fresh baseline run with Go 1.26.9 and is not comparable to the final pinned-toolchain result.

PyYAML comparison against HEAD confirmed exactly two semantic changes in each Compose file: API `READINESS_TIMEOUT=15s` and API healthcheck timeout `20s`. Swarm validation did not read secret payloads or render env files.

### Initial blocking finding

The testing directive requires feature-layer verification and merged repository-wide coverage of at least 90.0%. The authoritative `scripts/coverage/run.sh` / `make test` gate was not run because its feature phase starts services and performs real S3 probes, which the user prohibited without consent. Unit-only coverage is below 90.0%, as it already was on the pinned baseline. The quality reviewer found no code defect, test weakening, or unexpected configuration drift, but returned `FAIL` solely for this unmet evidence requirement.

At this initial stage, the quality cursor remained at the baseline and no full gate pass was claimed. The user subsequently authorized disposable local PostgreSQL/S3 integration testing and direct Git commit/push to both default branches. The following update records closure without authorizing image publication, deployment, production probes or restarts, or the 60-document retry.

## Update: 2026-10-18, full verification and publication preparation

### Summary of new work

Completed the full unit, feature, managed-database, and application-binary coverage gate using disposable local PostgreSQL 18.4 and SeaweedFS. Updated the coverage harness to instrument `api`, `migrate`, and `converter`, collect `GOCOVERDIR` counters before teardown, reject missing or stale artifacts, and normalize overlapping blocks consistently. The 90.0% threshold and all production runtime controls remain unchanged.

### Technical reasoning

The old feature runner only instrumented its Go test process, not the HTTP servers it exercised, and could conditionally reuse an old feature profile. The test-only Dockerfile and Compose overlay now instrument all three binaries without changing production builds. A checked-in, build-tagged converter fixture flushes counters on test-container termination; its injected generated filename alone is filtered centrally from the production coverage denominator.

A real run exposed duplicate raw unit-profile blocks, which made a naive unit diagnostic undercount coverage. Unit reporting and final merging now share the same block-identity/max-count normalizer, with regression tests for duplicates and inconsistent statement counts. Go module tidy promoted the already-selected `smithy-go v1.27.1` to a direct dependency and removed obsolete checksums only; the selected 104-module graph stayed byte-identical.

### Impact assessment

- The user explicitly authorized local disposable dependency probes and normal Git pushes directly to FFS `alpha` and Swarm `main` after passing gates.
- Remote ruleset `13725978` permits the configured `repo-admin` team to bypass its pull-request requirement. The authenticated actor `lucanori` was verified as a member of that existing team; no rule or permission was changed, and no force push is authorized.
- Each publication commit carries `[skip release]`, which semantic-release excludes from release analysis, while CI remains enabled. Both original HEADs equal their latest release tags, so no other unreleased commit can trigger an incidental image release in this push.
- S3 permissions, production endpoints, image pins, and database schema are unchanged. Local test migrations and local zero-byte S3 probes ran only against disposable fixtures. Production deployment, image publication, production restarts/probes, and retrying the 60 documents remain unauthorized.
- All test containers, volumes, project networks, and the private Podman API service/socket were removed. Task-specific coverage image tags are removed during final cleanup; coverage artifacts and logs remain available for inspection.

### Validation steps

The orchestrator executed the unchanged authoritative runner from a source-verified disposable copy through a private local rootless Podman adapter. The adapter only adapted runtime plumbing: local socket, host-user mapping, and SELinux labels on scratch mounts. It scrubbed ambient credentials and never changed application source, healthchecks, users, capabilities, resource limits, or test cases.

Successful run: `20261017T115454Z-1990020`.

- Command: `/tmp/ffs-full-verification-20261017/adapter/controller.sh`, which ran the copied `./scripts/coverage/run.sh` unmodified.
- Full suite: all Go unit, feature, and managed PostgreSQL integration tests passed; the feature runner reported 18 checks passed and zero failed.
- Coverage: unit-only 80.9%; merged unit + feature + instrumented-binary coverage 91.9%, independently confirmed with Go 1.26.9 `go tool cover`.
- Artifacts: fresh `unit.out`, `feature.out`, `binary.out`, and `cover.out`, matching run markers, and metadata plus flushed counters for every application binary.
- Logs: `/tmp/ffs-full-verification-20261017/logs/run-20261017T115454Z-1990020.log`.
- Coverage snapshot: `/tmp/ffs-full-verification-20261017/artifacts/coverage-20261017T115454Z-1990020/`.
- Outer controller: exit 0; original/copy source hashes matched before and after, and cleanup verification passed. An earlier outer-controller failure was isolated to generated Go telemetry files, not changed source or failed tests; the final adapter redirects Go home/config storage to ephemeral container paths.
- Final native checks: complete `go test -race -count=1 ./...`, `go vet ./...`, tagged coverage-helper vet, all three command builds, `go mod tidy -diff`, and `go mod verify` passed.
- Python CI/harness tests: 143 passed, including 20 coverage-harness regressions. Both shell runners passed Bash syntax checks and ShellCheck. Only two narrowly scoped comments suppress verified ShellCheck false positives, with no runtime change.
- After metadata tidy and lint comments, independently compared 122 executable/configuration/test files to the successful snapshot: identical except those two comments. Selected module lists matched exactly, SHA-256 `bfc01edd3da3c233305641f0c384466e96d985746c72c5d99814735620794df3`.
- Quality judgment: PASS, replacing the initial integration/coverage FAIL. Focused security review: PASS, with no blocking findings. Existing readiness executable-diff coverage remains 99.0%, with the readiness implementation at 100%.

No test was removed, weakened, or newly skipped. The quality cursor advances to this verified worktree slice. Git publication is authorized; release/deployment approval is not implied by these passing local gates.
