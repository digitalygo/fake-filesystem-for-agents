---
status: completed
created_at: 2026-06-09
files_edited:
  - .dockerignore
  - .github/workflows/ci.yml
  - .gitignore
  - Dockerfile
  - Makefile
  - compose.yaml
  - go.mod
  - s3-config.json
  - cmd/api/main.go
  - cmd/migrate/main.go
  - internal/platform/blob/blob.go
  - internal/platform/config/config.go
  - internal/platform/db/db.go
  - internal/platform/httpserver/server.go
  - internal/platform/path/path.go
  - internal/vfs/domain/domain.go
  - internal/vfs/repository/repository.go
  - internal/vfs/service/service.go
  - scripts/coverage/run.sh
  - tests/feature/run.sh
  - substrate/traces/research/2026-06-09-bootstrap-assumptions-and-version-pins.md
  - substrate/traces/status/2026-06-09-plan-1-bootstrap-workspace-state.md
  - substrate/traces/reviews/2026-06-09-plan-1-bootstrap-security-review.md
rationale: Project bootstrap from greenfield to a Docker-first Go foundation with pinned infrastructure dependencies, explicit auth boundaries, and a 96.2% coverage gate enforced through a container-only test workflow.
supporting_docs:
  - substrate/traces/plans/2026-06-09-project-bootstrap-docker-go-foundation.md
  - substrate/traces/research/2026-06-09-bootstrap-assumptions-and-version-pins.md
  - substrate/traces/status/2026-06-09-plan-1-bootstrap-workspace-state.md
  - substrate/traces/reviews/2026-06-09-plan-1-bootstrap-security-review.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/directives/testing/DRC-repository-wide-automated-testing-and-coverage-gates.md
---

# Plan 1 bootstrap completed

## Summary of changes

Initialized the project from a documentation-only greenfield workspace to a fully operational Docker-first Go foundation. Created the Go module at `github.com/digitalygo/fake-filesystem-for-agents` with Go 1.26.4, established a multi-stage Dockerfile and Compose skeleton with pinned service images, wired PostgreSQL 18.4 and SeaweedFS 4.29 with explicit S3 auth and no default host port exposure, delivered a container-only test and coverage workflow that achieves 96.2% coverage with 11/11 feature assertions passing, and closed every security finding the review raised against Plan 1 scope.

## Technical reasoning

The bootstrap had to satisfy multiple hard constraints simultaneously: a Docker-first runtime with no host-installed Go required, an internal-only network bridge for infrastructure services, explicit S3 client/server authentication, path validation that rejects `.` and `..` segments per the VFS directive, and a coverage gate at or above 90% enforced through a single repository-owned script entrypoint.

**Module path**: confirmed with the user as `github.com/digitalygo/fake-filesystem-for-agents` before `go mod init`. The workspace had no Git remote, so the path was chosen deliberately rather than inferred.

**Blob storage**: selected SeaweedFS 4.29 over MinIO. SeaweedFS ships as a single binary with built-in S3 endpoint, natively supports path-style addressing (required by `S3_USE_PATH_STYLE=true`), carries an Apache 2.0 license with no dual-licensing complexity, and has a lighter Docker footprint. MinIO's recent AGPLv3 licensing and deprecated path-style support created unnecessary risk for a greenfield project.

**Security posture**: the security review found four severity categories across Docker, config, path validation, and HTTP server defaults. All medium and low findings were resolved in follow-up fixes. The single high finding (default host port exposure for data services with static dev credentials) was resolved by removing port publication from the default Compose configuration and adding a documented override pattern for local development. Two residual findings (tracked placeholder credentials, mutable Docker image tags) were also resolved before closure: `s3-config.json` was split into admin and API identities with `.dockerignore` exclusion from build context, and all Docker image references were upgraded to include `@sha256:` digests.

**Path validation hardening**: implemented segment-based canonicalization that first collapses repeated slashes and trims trailing slashes (except root), then splits on `/` and rejects any segment equal to `.` or `..`. This covers the original gap where `/.` and `/home/.` were accepted, and the VFS directive's requirement to reject these segments before storage access.

**Config loading**: replaced default credential values with pure environment-variable loading using the frozen bootstrap env names. `Validate()` now requires all database and S3 fields to be non-empty, failing closed when secrets are missing.

**HTTP server**: changed from all-interface bind with only `ReadHeaderTimeout` to a constructor requiring explicit listen host, adding `ReadTimeout`, `WriteTimeout`, and `IdleTimeout`.

**Test and coverage workflow**: built a single `scripts/coverage/run.sh` entrypoint that runs `go test` inside a Docker container with `-coverpkg` spanning the entire module, computes total coverage, then executes feature tests via `tests/feature/run.sh`. No host Go is required at any stage. The 11 feature assertions cover: Compose file existence, service startup, health checks for both Postgres and blob-storage, `pg_isready` connectivity, `ltree` extension availability, blob-storage TCP reachability, wrong-credential S3 rejection, bucket creation via `blob-storage-init`, correct-credential S3 listing, and Postgres non-root runtime user verification. The CI workflow (`.github/workflows/ci.yml`) runs `make lint`, `docker compose config`, `docker compose --profile app config`, `make test`, and both Docker build targets.

**Package boundaries**: created compile-safe stubs across `cmd/` (`api`, `migrate`) and `internal/` (`platform/{blob,config,db,httpserver,path}`, `vfs/{domain,repository,service}`) without adding business logic or dependencies beyond `go 1.26.4` in `go.mod`. The deferred dependency families (`pgx/v5`, `goose/v3`, `aws-sdk-go-v2`) are locked by name in the research note but will not appear in `go.mod` until Plan 2 introduces their first consumer packages.

## Impact assessment

This bootstrap defines the foundation contract that every subsequent plan must honor. Downstream effects include:

- **Service names and env vars are frozen**: `api`, `postgres`, `migrate`, `blob-storage`, `blob-storage-init` for services; `HTTP_PORT`, `POSTGRES_DSN`, `S3_ENDPOINT`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`, `S3_BUCKET`, `S3_REGION`, `S3_USE_PATH_STYLE` for environment. Plan 2 (database) and Plan 3 (API) must reuse these exactly.
- **No Gin, no framework**: the project is committed to `net/http` and `http.ServeMux`. Any future plan proposing a web framework would contradict this bootstrap.
- **Coverage gate is active**: the 90% repository-wide threshold is enforced through the shared script. New packages count toward the denominator; opt-outs are forbidden without a new directive.
- **Docker-first constraint persists**: the `DOCKER_GO_RUN` pattern in the Makefile and the container-only coverage script mean later plans cannot introduce host-Go-only workflows.
- **Internal network boundary**: `vfs-net` is `internal: true` with no default host port publication. Host access requires an explicit compose override file, which is documented but not provided.
- **Blob adapter must target AWS SDK v2 S3 interfaces**, not SeaweedFS-specific APIs, preserving backend-swap optionality.

## Validation steps

All validation was performed through the actual tooling, not simulated:

- **`make lint`**: ran `go vet ./...` inside Docker against all production packages. Passed with zero errors.
- **`make test`**: executed `scripts/coverage/run.sh`, which ran unit tests with repository-wide coverage and the feature test suite. Result: 96.2% coverage, all 11 feature assertions passing, zero test failures.
- **`docker compose config`**: validated the merged Compose configuration with default services. Confirmed no host ports for Postgres or blob-storage.
- **`docker compose --profile app config`**: validated the app profile configuration. Confirmed `api` and `migrate` services are correctly wired behind the `app` profile.
- **`docker build --target api .`**: built the Go API binary through the multi-stage Dockerfile. Succeeded without errors.
- **`docker build --target migrate .`**: built the migrate binary through the same Dockerfile. Succeeded without errors.
- **YAML validation for `.github/workflows/ci.yml`**: verified valid YAML structure, correct action references (commit-pinned), and all steps referencing existing targets and paths.
- **Security review**: three rounds of review by `security-review-specialist`. Initial round found 1 high, 2 medium, 2 low findings. Follow-up fixes resolved all medium findings (config, path validation, HTTP timeouts) and the high finding (host port exposure). Re-review then resolved two additional findings (blob storage auth, mutable image tags). Final follow-up resolved the last finding (tracked credentials and broad S3 identity). No unresolved finding remained for Plan 1 bootstrap scope.
