---
status: completed
created_at: 2026-06-09
updated_at: 2026-06-09
reviewer: security-review-specialist
target: Plan 1 bootstrap Docker, Compose, CI, Go runtime scaffolding, config, path validation, and test tooling
scope: Untracked Plan 1 bootstrap files in fake-filesystem; manual source and configuration review only
supporting_docs:
  - git status --short showed Plan 1 files as untracked
  - git diff --stat produced no tracked diff because repository has no commits
  - substrate/traces/plans/2026-06-09-project-bootstrap-docker-go-foundation.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
---

# Plan 1 bootstrap security review

## Summary

Found 1 high, 2 medium, and 2 low security findings. Main risk: Compose exposes stateful data services with static dev credentials and no configured blob-storage auth. Do not run this stack on shared hosts or untrusted networks until exposure and credential handling are fixed.

## Scope and methodology

Reviewed `git status`, tracked diff state, target runtime/config files, related tests, generated coverage output, and substrate directives. Traced Docker and Compose trust boundaries, credential handling, host port exposure, image pinning, HTTP server defaults, shell scripts, CI permissions, and path validation logic. No Docker containers, scanners, network fetches, or active exploit tests were run.

## Findings by severity

### High

#### 🔴 bug: default Compose starts host-exposed data services with static dev credentials

- **Location** — `compose.yaml:24-37`, `compose.yaml:86-100`, `compose.yaml:129-140`, `compose.yaml:160-177`, `compose.yaml:206-214`
- **Evidence** — Postgres publishes `5432` to the host and uses in-file default credentials. SeaweedFS publishes `8333` to the host, binds S3 to `0.0.0.0`, and has no server-side auth configuration in the `blob-storage` service. Init and app services carry static S3 credential environment variables, but those do not configure the S3 server itself. API and migrate DSNs embed the same default database credential.
- **Impact** — Anyone who can reach the Docker host can attempt direct database or S3 access using known dev values or unauthenticated blob access, depending on SeaweedFS defaults. Future VFS file content, metadata, and blobs can be read, changed, or deleted outside the API authorization path.
- **False-positive notes** — `vfs-net` is `internal: true` at `compose.yaml:9-12`, but host `ports:` still publish services outside that bridge. `api` and `migrate` are behind the `app` profile, but `postgres` and `blob-storage` start by default.
- **Remediation** — Remove host `ports:` from default `compose.yaml`; use internal-only `expose:`. If local host access is needed, put `127.0.0.1:5432:5432` and `127.0.0.1:8333:8333` in a dev-only override file. Configure SeaweedFS S3 authentication explicitly. Move credentials to `.env` or Docker secrets, provide only `.env.example`, and fail startup when non-dev runs use default values.

### Medium

#### 🟡 risk: application config fails open to known development credentials

- **Location** — `internal/platform/config/config.go:19-30`, `internal/platform/config/config.go:33-41`, `compose.yaml:167-177`, `compose.yaml:213-214`
- **Evidence** — `config.New()` returns default database and S3 credential values. `Validate()` checks only `HTTPPort` and `PostgresDSN`; it does not require S3 endpoint, bucket, access key, or secret key. Compose supplies matching static values to app services.
- **Impact** — Future API code can start with missing or misconfigured secret environment and silently use known development credentials. This creates accidental production exposure and makes credential rotation harder.
- **False-positive notes** — Real environment loading is documented as deferred, and Plan 1 binaries are placeholders. Risk becomes exploitable when later plans wire real API, database, and blob access into this config.
- **Remediation** — Load config from environment now or before first real data access. Remove credential defaults from code. Require all database and S3 fields in `Validate()`. Allow dev defaults only behind an explicit local-only opt-in flag, and reject them when `APP_ENV` or equivalent is non-local.

#### 🟡 risk: path validator accepts trailing `.` segments and can create non-canonical aliases

- **Location** — `internal/platform/path/path.go:21-26`, `internal/platform/path/path.go:29-48`, `internal/platform/path/path_test.go:47-83`
- **Evidence** — Validation rejects `strings.Contains(p, "/./")`, but not `/.` or `/dir/.`. `Canonical()` collapses slashes and trims trailing slashes only; it does not remove or reject dot segments. Existing tests cover `/home/./user` but not `/.` or `/home/.`.
- **Impact** — If this function guards repository lookups or authorization later, callers can address the same logical directory through accepted non-canonical aliases. This can bypass exact-path checks, uniqueness assumptions, subtree checks, or future `ltree` mapping.
- **False-positive notes** — No public API calls this validator in Plan 1. Finding is latent but plausible because package comments describe this as core path validation, and directives require rejecting `.` and `..` segments before storage access.
- **Remediation** — Canonicalize by splitting path segments after slash collapse. Reject any segment equal to `.` or `..`; allow names like `...` only if project policy permits. Add tests for `/.`, `/a/.`, `/a/..`, `/a/...`, repeated slashes, trailing slash, and root.

### Low

#### 🟡 risk: HTTP server has partial timeout hardening and all-interface bind default

- **Location** — `internal/platform/httpserver/server.go:20-26`
- **Evidence** — Server address is built as `:<port>`, binding all interfaces. Only `ReadHeaderTimeout` is configured; `ReadTimeout`, `WriteTimeout`, and `IdleTimeout` are unset.
- **Impact** — When real handlers land, slow request bodies or idle connections can hold resources longer than intended. All-interface binding widens exposure when the API is port-published.
- **False-positive notes** — Compose currently uses `expose`, not host `ports`, for `api`, and Plan 1 `cmd/api` does not start this server. Risk becomes relevant when API runtime is wired.
- **Remediation** — Add configurable listen host, default to container-internal exposure through Compose, and set `ReadTimeout`, `WriteTimeout`, and `IdleTimeout`. Add request body limits in HTTP handlers.

#### 🟡 risk: runtime and test images use mutable tags instead of digest pins

- **Location** — `Dockerfile:4-7`, `Dockerfile:14-21`, `compose.yaml:24-25`, `compose.yaml:86-87`, `compose.yaml:129-130`, `Makefile:3`, `scripts/coverage/run.sh:18`
- **Evidence** — Dockerfile notes digest pinning is recommended but uses tags. Compose and test tooling also reference version tags without immutable digests.
- **Impact** — Registry tag mutation or compromised upstream publishing can change CI and runtime contents without a source diff. This weakens build reproducibility and supply-chain auditability.
- **False-positive notes** — Tags are exact version tags rather than `latest`, and GitHub Actions are pinned by commit. Risk is lower than floating major tags but still material for runtime images.
- **Remediation** — Pin every Docker image to `name:tag@sha256:<digest>`. Track digest refresh through an automated dependency update flow and review release notes before bumping.

## Remediation timeline

1. Fix host port exposure, SeaweedFS auth, and secret handling before any shared-host use or Plan 2 data work.
2. Replace config credential defaults with fail-closed environment loading before wiring real DB/S3 clients.
3. Fix path segment validation before any API handler or repository method calls it on user input.
4. Add HTTP timeout defaults before exposing the API beyond container-internal traffic.
5. Digest-pin Docker images before treating CI/build outputs as reproducible.

## Validation notes

- Run `docker compose config` and confirm default services have no host `ports:` for Postgres or blob storage.
- Start the stack only after auth changes and confirm S3 bucket operations fail without configured credentials.
- Run unit tests that prove `/.`, `/a/.`, and `/a/..` are rejected and `/a/...` behavior matches policy.
- Run `go test ./...`, `make test`, and feature tests after fixes.
- Re-review `config.New()` and `Validate()` to confirm missing secrets fail closed.

## Update: 2026-06-09 by security-review-specialist

### Prior finding status

- Default Compose starts host-exposed data services with static dev credentials (high): partially resolved and downscoped — `compose.yaml:21-40` and `compose.yaml:72-107` no longer publish host ports for Postgres or blob storage. Residual risk remains because blob storage still has no visible server-side S3 auth configuration and Compose still uses static dev credentials inside the internal bridge.
- Application config fails open to known development credentials (medium): resolved — `internal/platform/config/config.go:29-34` returns zero values, `internal/platform/config/config.go:36-50` loads frozen env names, and `internal/platform/config/config.go:52-72` validates DB and S3 required fields.
- Path validator accepts trailing `.` segments (medium): resolved — `internal/platform/path/path.go:23-38` canonicalizes then rejects exact `.` and `..` segments, including trailing segments. Tests cover `/.`, `/..`, `/home/.`, and `/home/..` at `internal/platform/path/path_test.go:63-93`.
- HTTP server partial timeout hardening and all-interface bind default (low): resolved — `internal/platform/httpserver/server.go:24-38` requires explicit host and sets read, header, write, and idle timeouts.
- Runtime and test images use mutable tags instead of digest pins (low): unresolved — Dockerfile, Compose, Makefile, and coverage script still use tag-only image references.

### New findings

#### 🟡 risk: blob storage auth remains implicit and dev credentials remain static inside Compose

- **Location** — `compose.yaml:93-105`, `compose.yaml:134-146`, `compose.yaml:172-181`
- **Evidence** — `blob-storage` starts SeaweedFS S3 with `server -s3` and no visible auth config. `blob-storage-init` and `api` carry static dev S3 credentials, but those client env vars do not prove server-side credential enforcement.
- **Impact** — Any process on `vfs-net` can likely reach the S3 endpoint and may be able to create, read, or delete blobs outside API control if SeaweedFS accepts default or arbitrary credentials. Host exposure is fixed, so risk is now limited to internal network peers or compromised containers.
- **False-positive notes** — No Docker runtime validation was run. Finding is based on Compose source only. If SeaweedFS enforces hidden image defaults, document and test that explicitly.
- **Remediation** — Add explicit SeaweedFS S3 identity configuration, store credentials outside tracked Compose, and add a feature test that unauthenticated or wrong-credential S3 operations fail.

#### 🟡 risk: Docker image references remain mutable tags

- **Location** — `Dockerfile:4-7`, `Dockerfile:14-21`, `compose.yaml:30-31`, `compose.yaml:93-95`, `compose.yaml:134-135`, `Makefile:3`, `scripts/coverage/run.sh:18`
- **Evidence** — Runtime, infra, and test images still use tag-only references such as `golang:1.26.4-alpine3.22`, `alpine:3.22`, `postgres:18.4-alpine`, `chrislusf/seaweedfs:4.29`, and `amazon/aws-cli:2.27.5`.
- **Impact** — Registry tag mutation can change build/test/runtime contents without source changes.
- **False-positive notes** — Tags are exact version tags and GitHub Actions remain commit-pinned, so this is supply-chain hardening, not immediate exposure.
- **Remediation** — Pin all Docker images to `name:tag@sha256:<digest>` and refresh digests through reviewed dependency updates.

### New validation notes

- Run `docker compose config` and confirm Postgres and blob-storage have no default `ports:` entries.
- Start the stack after adding explicit S3 auth and confirm wrong credentials fail.
- Run `go test ./...`, `make test`, and feature tests after fixes.
- Re-review Docker image references after digest pinning.

## Update: 2026-06-09 final by security-review-specialist

### Prior finding status

- Default Compose starts host-exposed data services with static dev credentials (high): resolved — `compose.yaml:21-40` and `compose.yaml:72-109` keep Postgres and blob storage internal-only by default; `compose.yaml:97-109` now mounts explicit SeaweedFS S3 auth config.
- Application config fails open to known development credentials (medium): resolved — unchanged from prior update; `internal/platform/config/config.go:29-72` has no embedded defaults and validates all required DB/S3 env fields.
- Path validator accepts trailing `.` segments (medium): resolved — unchanged from prior update; `internal/platform/path/path.go:23-38` rejects exact `.` and `..` segments.
- HTTP server partial timeout hardening and all-interface bind default (low): resolved — unchanged from prior update; `internal/platform/httpserver/server.go:24-38` requires host input and sets explicit timeouts.
- Blob storage auth remains implicit (medium): resolved by source review — `compose.yaml:97-109` passes `-s3.config=/etc/seaweedfs/s3.json` and mounts `s3-config.json` read-only; `tests/feature/run.sh:128-160` asserts wrong credentials fail and configured credentials succeed.
- Docker image references remain mutable tags (low): resolved by source review — `Dockerfile:5`, `Dockerfile:12`, `Dockerfile:19`, `compose.yaml:31`, `compose.yaml:94`, `compose.yaml:137`, `Makefile:3`, and `scripts/coverage/run.sh:18` all include `@sha256:` digests.

### New findings

#### 🟡 risk: tracked local credentials and broad S3 identity remain in build context

- **Location** — `s3-config.json:5-11`, `compose.yaml:35-38`, `compose.yaml:145-180`, `compose.yaml:220-221`, `Dockerfile:7`, `.dockerignore:20-51`
- **Evidence** — S3 identity credentials are committed in `s3-config.json`; Compose also carries matching local DB/S3 credential env vars. Same S3 identity grants admin plus read/write/list/tagging actions. `Dockerfile` copies the whole build context, and `.dockerignore` excludes `.env` files but not the S3 config file.
- **Impact** — Current values are local dev placeholders, so immediate exposure is low. If this pattern is reused with non-placeholder credentials, secrets can enter Git history, Docker build context, and builder layers. A compromised API container would also have admin-level S3 privileges instead of least-privilege object access.
- **False-positive notes** — Host ports are not published by default, `vfs-net` is internal, and feature tests now assert S3 auth behavior. This is secret-hygiene and least-privilege risk, not an active remote exposure in Plan 1.
- **Remediation** — Keep tracked file as `s3-config.example.json` only, generate local `s3-config.json` from ignored `.env`/secrets for real runs, add local S3 config files to `.gitignore` and `.dockerignore`, and split S3 identities into bucket-init admin and API read/write-only before non-local use.

### New validation notes

- No Docker, scanner, network, or active tests were run in this final re-review.
- Run `make test` to execute the added S3 wrong-credential and correct-credential assertions.
- Run `docker compose config` to confirm no default host port publication and digest-pinned images.
- If replacing tracked S3 config with ignored local config, rerun feature tests and verify the mounted file is present at runtime.

## Update: 2026-06-09 follow-up by security-review-specialist

### Prior finding status

- Tracked local credentials and broad S3 identity remain in build context (low): resolved for Plan 1 bootstrap — `.dockerignore:53-54` excludes `s3-config.json` from Docker build context; `s3-config.json:2-22` splits admin and API identities; `compose.yaml:145-180` gives admin credentials only to `blob-storage-init` and API credentials to `api`.

### New findings

None.

### New validation notes

- No Docker, scanner, network, or active tests were run in this follow-up review.
- Run `make test` to verify the feature assertions for wrong and correct S3 credentials.
- Before non-local deployment, replace tracked placeholder credentials with generated secrets or environment-specific secret mounts.
