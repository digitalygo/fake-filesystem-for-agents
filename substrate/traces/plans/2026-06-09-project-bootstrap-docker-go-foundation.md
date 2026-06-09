---
status: draft
created_at: 2026-06-09
---

# Plan for project bootstrap with Docker, Go, and shared development tooling

## Problem statement

The workspace is currently greenfield: it contains only analysis, directives, and expectations under `substrate/`, with no Go module, no Docker assets, no migrations, and no executable code. The first implementation plan must create a project skeleton that is compatible with the Docker-from-day-0 directive, keeps future database and API work decoupled, and avoids introducing unnecessary framework or dependency weight.

## Decision summary

- Use `net/http` and `http.ServeMux`; do not introduce Gin.
- Use Go `1.26.x` as the runtime baseline. Verified current stable release on 2026-06-09 is `1.26.4` from the official Go release pages.
- Keep the HTTP, JSON, and logging stack in the standard library: `net/http`, `encoding/json`, and `log/slog`.
- Lock the dependency families now, but add them to `go.mod` only when the first consumer package is created:
  - PostgreSQL driver and pool: `github.com/jackc/pgx/v5`
  - SQL migration runner: `github.com/pressly/goose/v3`
  - S3-compatible object storage client: `github.com/aws/aws-sdk-go-v2` packages for config and S3
- The shared dependency catalog has no curated entries for Go, PostgreSQL, MinIO, `pgx`, `goose`, or the AWS SDK for Go v2. During execution, the orchestrator must pin current stable upstream versions explicitly in `go.mod`, Dockerfiles, and Compose.
- Use separate binaries and build targets for `api` and `migrate` so container responsibilities stay clear.
- Treat Docker Compose as the primary runtime from the first executable milestone. This plan owns the Compose skeleton and shared runtime conventions; the later database and API plans complete the real `migrate` and `api` service wiring.
- Freeze shared service names and environment variable names early. Recommended names:
  - services: `api`, `postgres`, `migrate`, `blob-storage`, `blob-storage-init`
  - env vars: `HTTP_PORT`, `POSTGRES_DSN`, `S3_ENDPOINT`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`, `S3_BUCKET`, `S3_REGION`, `S3_USE_PATH_STYLE`

## Target state

After execution of this plan, the repository should have a stable project layout and container baseline ready for later implementation work, similar to this shape:

```text
.
├── .dockerignore
├── .gitignore
├── Dockerfile
├── compose.yaml
├── Makefile
├── go.mod
├── go.sum
├── cmd/
│   ├── api/
│   └── migrate/
├── internal/
│   ├── platform/
│   │   ├── blob/
│   │   ├── config/
│   │   ├── db/
│   │   ├── httpserver/
│   │   └── path/
│   └── vfs/
│       ├── domain/
│       ├── repository/
│       └── service/
├── migrations/
├── scripts/
└── substrate/
    ├── analysis/
    ├── directives/
    ├── expectations/
    └── traces/
        └── plans/
```

The tree above is a contract for future work, not a requirement that every package contain business logic immediately. Empty packages and compile-safe stubs are acceptable at this stage.

## Step-by-step procedure

1. **Freeze bootstrap assumptions before writing files**
   - Confirm the canonical Go module path to use for `go mod init`. The workspace is not a Git repository and has no visible remote, so the module path must be chosen deliberately before coding starts.
   - Record the approved runtime choices from this plan in a short bootstrap note for the orchestrator: Go `1.26.x`, `net/http`, `pgx/v5`, `goose/v3`, AWS SDK v2 S3 packages, Docker Compose baseline.
   - Expected assignment: orchestrator.

2. **Create the root project scaffold**
   - Add `go.mod` and the root directories shown in the target state.
   - Create empty but compile-safe stubs for `cmd/api` and `cmd/migrate`.
   - Add `.gitignore` and `.dockerignore` that cover Go build artifacts, temporary data, local volumes, and editor files without hiding `substrate/`.
   - Expected assignment: implementation agent.

3. **Create the shared package layout without business logic**
   - Add the package directories that later plans depend on: `internal/platform/{config,db,blob,httpserver,path}` and `internal/vfs/{domain,repository,service}`.
   - Do not implement database or API behavior here; create only the package boundaries and minimal compilation structure.
   - Keep transport, platform, and VFS domain concerns physically separated from day 0.
   - Expected assignment: implementation agent.

4. **Add the Docker build baseline**
   - Create a multi-stage `Dockerfile` with separate targets for `api` and `migrate`.
   - Use a builder stage and minimal runtime stages.
   - Run the service containers as non-root where feasible, and keep the runtime images focused on the produced binaries plus required certificates and timezone data.
   - Expected assignment: implementation agent, then `security-review-specialist` for image and secret handling review.

5. **Add the Compose skeleton**
   - Create `compose.yaml` with the baseline services and shared volumes/networks.
   - Plan ownership split:
     - this plan owns the initial Compose file, `postgres`, `blob-storage`, `blob-storage-init`, shared env, and named volumes;
     - the database plan will complete the real `migrate` service;
     - the API plan will complete the real `api` service, readiness wiring, and final health checks.
   - If necessary, keep unfinished `api` and `migrate` entries behind profiles or documented placeholders so the bootstrap state stays truthful and runnable.
   - Expected assignment: implementation agent.

6. **Add local developer commands**
   - Add a small `Makefile` or equivalent script surface for the future orchestrator workflow, for example: `fmt`, `test`, `up`, `down`, `logs`, `lint`, `smoke`.
   - Do not hide Docker Compose behind opaque scripts; commands should remain inspectable and easy to debug.
   - Expected assignment: implementation agent.

7. **Establish the bootstrap verification checkpoint**
   - Verify that the empty Go module compiles and tests successfully with standard Go commands.
   - Verify that `postgres`, `blob-storage`, and `blob-storage-init` can be started through Compose with the agreed env contract.
   - Verify that nothing in the bootstrap step prevents the later plans from adding real migrations or API binaries without changing the root layout.
   - Expected assignment: orchestrator.

8. **Run the bootstrap security checkpoint**
   - Ask `security-review-specialist` to review:
     - container user and filesystem permissions;
     - secrets handling in Compose;
     - default port exposure;
     - whether logs or env defaults could leak storage or credential data.
   - Fix issues before starting the database plan.
   - Expected assignment: `security-review-specialist` plus implementation agent.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| The module path is chosen incorrectly in a non-Git workspace | Medium | Make the module path an explicit precondition before `go mod init`; do not guess silently |
| Plan 1 is treated as complete only because some containers start | High | Keep final `api` and `migrate` readiness ownership in later plans and document that clearly |
| Too many dependencies are added during bootstrap | Medium | Add only the dependency families that have a real consumer package; prefer standard library first |
| Compose service names drift across plans | High | Freeze the shared service and env naming contract in this plan and make later plans reference it |
| The bootstrap skeleton bakes in Gin-era assumptions | Medium | Keep the HTTP surface stdlib-only and do not add framework-specific directories or middleware conventions |
| Container security is deferred until after core coding starts | High | Run a `security-review-specialist` checkpoint before the database plan begins |

## Success criteria

- [ ] The repository has a stable Go-first folder layout that future database and API work can use without renaming major directories.
- [ ] A Go module exists and compile-safe stubs for `cmd/api` and `cmd/migrate` are in place.
- [ ] A multi-stage Docker build baseline exists for separate `api` and `migrate` binaries.
- [ ] A Compose skeleton exists with agreed service names, environment variable names, volumes, and networks.
- [ ] The project explicitly standardizes on `net/http` and does not introduce Gin.
- [ ] The bootstrap state can start containerized infrastructure services truthfully without pretending that unfinished migrations or API behavior already exist.
- [ ] A security review has been scheduled or completed for Docker, secrets, and runtime hardening before Plan 2 starts.

## Research references

- `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
- `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
- `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
- `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
- `substrate/analysis/Specifiche dei comandi del filesystem virtuale per agenti.md`
- <https://go.dev/dl/>
- <https://go.dev/doc/devel/release>
- <https://go.dev/blog/routing-enhancements>
- <https://pkg.go.dev/net/http>
