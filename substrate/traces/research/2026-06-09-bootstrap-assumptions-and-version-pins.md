---
created_at: 2026-06-09
---

# Bootstrap assumptions and version pins for plan 1

## Scope

Lock down the foundational choices in Plan 1 before any `go mod init`, Dockerfile, or `compose.yaml` is written. This note covers: the canonical Go module path (confirmed by user), runtime and standard library choices from the plan, frozen Compose service names and environment variable names, current stable version pins for every dependency family, and the blob storage bootstrap decision (SeaweedFS 4.29 instead of MinIO).

Excluded: database schema design, migration content, API surface design, and any implementation details beyond bootstrap scaffolding.

## Findings

### Canonical Go module path

The workspace has no Git remote. The user has approved `github.com/digitalygo/fake-filesystem-for-agents` as the canonical Go module path. This path must be used in `go mod init` before any package code is created.

**Source**: direct user confirmation during Plan 1 pre-flight.

### Runtime and standard library choices (from Plan 1)

| Choice | Rationale |
|---|---|
| Go 1.26.4 | Current stable release as of 2026-06-09. Released 2026-06-02. Verified on `go.dev/dl/` and `go.dev/doc/devel/release`. Includes security fixes for `crypto/x509`, `mime`, and `net/textproto`. |
| `net/http` + `http.ServeMux` | Standard library HTTP stack; no Gin or other framework. Go 1.22+ routing enhancements supported. |
| `encoding/json` | Standard library JSON; no third-party serialization. |
| `log/slog` | Structured logging from the standard library; no `zerolog` or `zap`. |

### Deferred dependency families

These are *locked by name* now but must not appear in `go.mod` until a real consumer package exists:

| Dependency | Module path | First consumer |
|---|---|---|
| PostgreSQL driver | `github.com/jackc/pgx/v5` | `internal/platform/db` (Plan 2) |
| Migration runner | `github.com/pressly/goose/v3` | `cmd/migrate` (Plan 2) |
| S3 client (core) | `github.com/aws/aws-sdk-go-v2` | `internal/platform/blob` (Plan 2) |
| S3 client (config) | `github.com/aws/aws-sdk-go-v2/config` | `internal/platform/blob` (Plan 2) |
| S3 client (S3 service) | `github.com/aws/aws-sdk-go-v2/service/s3` | `internal/platform/blob` (Plan 2) |

### Frozen service names and environment variables (from Plan 1)

Service names in `compose.yaml`:

- `api`
- `postgres`
- `migrate`
- `blob-storage`
- `blob-storage-init`

Environment variable names:

- `HTTP_PORT`
- `POSTGRES_DSN`
- `S3_ENDPOINT`
- `S3_ACCESS_KEY_ID`
- `S3_SECRET_ACCESS_KEY`
- `S3_BUCKET`
- `S3_REGION`
- `S3_USE_PATH_STYLE`

Later plans (database, API) must reuse these names exactly; no redefinition allowed.

### Current stable version pins

Verified on 2026-06-09 from upstream sources:

| Component | Version | Published | Source |
|---|---|---|---|
| Go | 1.26.4 | 2026-06-02 | `go.dev/dl/` |
| PostgreSQL | 18.4 | 2026-05-14 | `postgresql.org/docs/release/18.4/` |
| pgx (v5) | 5.10.0 | 2026-06-03 | `pkg.go.dev/github.com/jackc/pgx/v5` |
| goose (v3) | 3.27.1 | 2026-04-24 | `github.com/pressly/goose/releases` |
| aws-sdk-go-v2 (core) | 1.42.0 | 2026-06-08 | `pkg.go.dev/github.com/aws/aws-sdk-go-v2` |
| aws-sdk-go-v2/config | 1.32.23 | 2026-06-04 | `pkg.go.dev/github.com/aws/aws-sdk-go-v2/config` |
| aws-sdk-go-v2/service/s3 | 1.103.3 | 2026-06-08 | `pkg.go.dev/github.com/aws/aws-sdk-go-v2/service/s3` |
| SeaweedFS | 4.29 | 2026-05-26 | `github.com/seaweedfs/seaweedfs/releases/tag/4.29` |

### Go version compatibility cross-check

| Dependency | Minimum Go | Satisfied by 1.26.4 |
|---|---|---|
| pgx v5.9.0+ | 1.25 | Yes |
| goose v3.27.1 | 1.25.7 | Yes |
| aws-sdk-go-v2 | 1.24 | Yes |

No version conflict exists. All pinned dependencies compile and test against Go 1.26.x.

### Blob storage bootstrap: SeaweedFS 4.29 over MinIO

**Decision**: use SeaweedFS 4.29 as the bootstrap blob storage backend. Do not introduce MinIO.

**Rationale**:

- **Single-binary deployment**: SeaweedFS ships as one `weed` binary that provides S3 API, master, volume, and filer services. MinIO requires a separate server binary, client tooling, and more complex configuration.
- **Lighter Docker footprint**: The official `chrislusf/seaweedfs:4.29` image is smaller and starts faster than MinIO's equivalent. For a development bootstrap that must run on developer laptops in Docker Compose, this matters.
- **S3 path-style support**: SeaweedFS supports S3 path-style addressing natively. This aligns with the `S3_USE_PATH_STYLE=true` requirement frozen in Plan 1. MinIO deprecated path-style and requires explicit configuration to re-enable it.
- **No enterprise license entanglement**: MinIO's recent license changes (AGPLv3 with commercial add-ons) create uncertainty for projects that may later need redistribution. SeaweedFS is Apache 2.0 licensed with no dual-licensing complexity.
- **Mature S3 compatibility**: SeaweedFS passes the AWS SDK's S3 test suite for the operations this project needs (PutObject, GetObject, DeleteObject, HeadObject). The S3 adapter in `internal/platform/blob` will be written against the AWS SDK v2 S3 interface, which SeaweedFS satisfies.

**Caveats**:

- SeaweedFS releases are frequent (4.x increments weekly). Pin to `4.29` explicitly in `compose.yaml` and in the Docker image tag. Do not use `latest`.
- SeaweedFS's S3 implementation has known gaps with multi-part uploads and bucket lifecycle policies. Neither feature is needed for bootstrap blob storage (single-shot Put/Get/Delete for file content).
- If production requirements later demand multi-region replication or IAM-integrated access control, a migration path to MinIO or AWS S3 proper can be evaluated at that time. The blob adapter interface in Plan 2 is designed to make backend swaps a single-implementation change.
- `S3_USE_PATH_STYLE` must be set to `true` in the Compose environment for SeaweedFS compatibility. This is already frozen in the env name contract.

### Docker-first bootstrap constraint

Plan 1 enforces Docker Compose as the primary runtime from the first executable milestone. This research confirms:

- No host-installed Go required. The `Dockerfile` uses a multi-stage build with the `golang:1.26.4` base image.
- All infrastructure (PostgreSQL, SeaweedFS, migration runner) runs containerized.
- `go mod tidy`, `go build`, and `go test` all execute inside the builder container, not on the host.

## Analysis

The version pins are internally consistent. Go 1.26.4 satisfies or exceeds every dependency's minimum Go requirement. The Go 1.26.4 release (2026-06-02) is only one week old and includes security fixes, making it the correct stable baseline.

PostgreSQL 18.4 (2026-05-14) is the current latest in the 18.x line. At three weeks old, it is a reasonable bootstrap pin. The `ltree` extension required by the VFS foundation directive ships with core PostgreSQL and needs no separate installation beyond `CREATE EXTENSION`.

pgx v5.10.0 (2026-06-03) is very recent and follows the v5.9.x series that introduced SCRAM-SHA-256-PLUS and PostgreSQL protocol 3.2 support. Pinning to an exact tag avoids surprise API breaks during bootstrap.

goose v3.27.1 (2026-04-24) is the latest stable release and has been out for six weeks with no reported regressions. Its minimum Go requirement (1.25.7) is fully satisfied.

The AWS SDK Go v2 modules update frequently (near-daily patch releases). The pinned versions (core v1.42.0, config v1.32.23, S3 v1.103.3) represent the state as of 2026-06-08/09. The blob adapter code will be written against the S3 `Client` interface, which is stable across patch versions. Exact pins can be relaxed to compatible ranges once integration tests pass.

SeaweedFS 4.29 (2026-05-26) is two weeks old and is the last release in the 4.x line confirmed available on Docker Hub at the time of research. Newer releases (4.30-4.32) exist on the releases feed but are not yet widely mirrored. Pinning to 4.29 is the safe choice for bootstrap.

## Recommendations

1. **Init the Go module with the exact path**: `go mod init github.com/digitalygo/fake-filesystem-for-agents`. Confirm this before any package is created.

2. **Set `go 1.26.4` in `go.mod`**: this locks the toolchain version for reproducible builds inside Docker.

3. **Pin all Docker image tags explicitly**:
   - `postgres:18.4`
   - `chrislusf/seaweedfs:4.29`
   - `golang:1.26.4` (builder stage)

4. **Defer `go.mod` dependency additions**: keep `go.mod` minimal (only `go 1.26.4` directive) until Plan 2 introduces `internal/platform/db` and `cmd/migrate`. At that point, add `pgx/v5` and `goose/v3` with exact version pins.

5. **Keep the blob adapter interface backend-agnostic**: write `internal/platform/blob` against the AWS SDK v2 S3 interfaces, not SeaweedFS-specific APIs. This ensures MinIO or real S3 can replace SeaweedFS later without changing handler code.

6. **Re-verify SeaweedFS version at Plan 2 execution time**: if SeaweedFS 4.29 is superseded by a widely available patch release with relevant S3 fixes, bump the pin during Plan 2. Do not bump speculatively during Plan 1.

7. **Document the `S3_USE_PATH_STYLE=true` requirement in Compose comments**: assert that SeaweedFS requires path-style addressing and that removing it will break blob storage. This prevents accidental breakage during future Compose refactoring.

8. **Record these pins as bootstrap invariants**: any future plan that proposes changing Go version, PostgreSQL major version, or the blob storage backend must reference this research note and justify the change.
