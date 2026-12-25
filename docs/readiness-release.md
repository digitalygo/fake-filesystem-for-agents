# Readiness probe behavior and release procedure

This guide covers the bounded concurrent `/readyz` implementation, the distinction between local patch verification and authorized release operations, and the rollout checklist for `compose.yaml` and `swarm/stacks/envai-aaas-alpha/docker-compose.yml`.

## Implemented readiness behavior

### `READINESS_TIMEOUT` configuration

`READINESS_TIMEOUT` sets the total time budget for `GET /readyz` (`internal/platform/config/config.go`):

- When `READINESS_TIMEOUT` is absent or empty, it defaults to `15s` (`config.DefaultReadinessTimeout`).
- When non-empty, it must parse via `time.ParseDuration` as a strictly positive Go duration (`d > 0`).
- Malformed, zero, negative, or overflowing values fail startup validation with a sanitized error (`invalid config: READINESS_TIMEOUT: must be a positive Go duration`) without echoing the raw input value.

### Concurrent dependency checks

`GET /readyz` (`cmd/api/readiness.go`) derives one shared timeout context from the incoming request context and `READINESS_TIMEOUT`, then runs up to three dependency checks in parallel:

- PostgreSQL check: runs `repo.Ping(ctx)` followed by `repo.Root(ctx)`. `Root` is skipped when `Ping` fails or when the shared context is already exhausted.
- S3 blob storage check: runs `blob.Ping(ctx)`.
- Converter sidecar check: runs `converter.Ping(ctx)` only when `CONVERTER_URL` is configured.

A failure in one dependency check does not cancel sibling checks. Results that complete before the shared deadline are preserved even if another dependency times out or ignores cancellation.

### Sanitized `503` response categories

When all checks succeed within the shared budget, `/readyz` returns HTTP `200` with `{"status":"ready"}`. When any check fails or the shared context expires, `/readyz` returns HTTP `503` with the unchanged `{"status":"not ready","errors":[...]}` envelope and fixed category strings:

- `postgres unreachable` when database `Ping` fails before context expiry.
- `ltree persistence not ready` when database `Ping` succeeds, the shared context is still live, and `Root` fails with a non-context error or returns `nil`.
- `blob storage access denied` when S3 returns HTTP `401` or `403` during the probe write or delete.
- `blob storage unreachable` when S3 fails with `blob.ErrUnavailable` (HTTP `408`, `429`, `5xx`, service throttling codes, or non-timeout transport errors), `blob.ErrNotFound` (HTTP `404` such as a missing bucket, kept generic), or any unclassified non-context error.
- `blob storage probe cleanup failed` when the probe `PutObject` succeeds, `DeleteObject` fails, and that cleanup result is observed before `/readyz` writes the response. When observed before the response, a classified S3 cleanup error emits both categories (for example `blob storage access denied` and `blob storage probe cleanup failed`), and a cleanup context failure emits `blob storage probe cleanup failed` with the aggregate timeout or cancellation marker. Because `collectReadinessResults` returns as soon as the shared readiness deadline fires, `/readyz` may return the aggregate timeout or cancellation marker before an in-flight `DeleteObject` result is available.
- `converter unreachable` when the configured converter `Ping` fails before context expiry.
- `readiness check timed out` or `readiness check canceled` appended once as an aggregate marker when any check, network operation, or the shared context times out or is canceled. Dependencies that did not finish before the deadline are not falsely reported as unreachable.

No raw SDK, SQL, network, bucket, prefix, key, request ID, or credential data is included in readiness responses.

### Prefix-scoped S3 probe and cleanup semantics

`s3Store.Ping` (`internal/platform/blob/s3.go`) runs object-level write and delete operations under `S3_KEY_PREFIX` without bucket-level S3 requests:

- Writes a zero-byte object to `<S3_KEY_PREFIX>/ping/<random-16-byte-hex>` with `PutObject` and `RetryMaxAttempts = 1`.
- Deletes the same key with `DeleteObject` and `RetryMaxAttempts = 1` using the same caller context.
- Because `ping/<random-hex>` is outside the store's valid logical key grammar (`tmp/<64-hex>/<hex>` or bare 64-character lowercase hex), callers can never open, download, or delete probe objects through VFS commands or `/v1/filesystem/binary`.
- Cleanup is best effort within the shared readiness budget and never detaches to `context.Background()`. If the shared deadline expires after `PutObject` succeeds, a zero-byte object can remain under `<S3_KEY_PREFIX>/ping/`.

### Healthcheck and S3 configuration alignment

Both local `compose.yaml` and the sibling Swarm stack `swarm/stacks/envai-aaas-alpha/docker-compose.yml` set:

- `READINESS_TIMEOUT: 15s` on the API service (`api` in local Compose, `fake-filesystem` in Swarm).
- API container `healthcheck.timeout: 20s` so `/readyz` finishes and returns its `503` diagnostic payload before Docker declares the healthcheck command timed out.
- Converter container healthchecks remain unchanged (`timeout: 5s` in local `compose.yaml`, `timeout: 10s` in Swarm).
- Existing S3 credentials, bucket, and `S3_KEY_PREFIX` (`vfs/local` in local Compose, `vfs/alpha` in Swarm) remain unchanged. No S3 IAM or ACL policy changes were made, external S3 ACL scope was not independently verified, and IAM permissions were not proven to be the root cause of prior readiness timeouts.

See [README.md](../README.md#configuration) and [docs/api.md](api.md#operational-endpoints) for the configuration table and endpoint reference.

## Verification boundaries and current authorization state

### Authorization timeline

Local verification and release operations have separate authorization boundaries across two task phases:

- In the initial patch phase, no live or external operations were authorized, and only unit-level verification was run.
- In the current authorized phase, the user approved full local integration and coverage testing against disposable local fixtures only, plus committing and pushing to `alpha` and `main` after passing final review gates.
- No production data or endpoints were accessed, no live S3 IAM or ACL policy changes were made, no container images were published, no database migrations were executed against shared or production databases, no Swarm stack deployments or service restarts were performed, and the batch of 60 documents was not retried. Retrying the 60 documents requires separate explicit user consent.
- The earlier quality `FAIL` for missing integration and global coverage evidence is closed. The final quality judgment and focused security review both returned `PASS` after the verification below.

### Verified local test and coverage evidence

The authoritative test and coverage entrypoint (`./scripts/coverage/run.sh`, invoked by `make test`) passed end to end on run `20261017T115454Z-1990020` (recorded in [substrate/traces/operations/2026-10-17-readiness-budget-and-diagnostics.md](../substrate/traces/operations/2026-10-17-readiness-budget-and-diagnostics.md)):

- The unmodified repository worktree was copied and run through a private local rootless Podman adapter with a scrubbed environment, using only disposable local PostgreSQL `18.4` and SeaweedFS fixtures. The source tree hash before and after the run was identical, and all temporary containers, volumes, project networks, and the private API socket were cleaned up on exit.
- `scripts/coverage/run.sh` fails closed and requires fresh, non-empty `coverage/unit.out`, `coverage/feature.out`, `coverage/binary.out`, and `coverage/cover.out` profiles, matching `coverage/run-id` and `coverage/feature.run-id` provenance markers, and non-empty `covmeta.*` and flushed `covcounters.*` files under `coverage/covdata/{api,migrate,converter}`.
- `tests/feature/compose.coverage.yaml` and `tests/feature/coverage.Dockerfile` build `api`, `migrate`, and `converter` with `-cover -covermode=atomic -coverpkg=github.com/digitalygo/fake-filesystem-for-agents/...`. The converter coverage target includes a build-tagged test-only signal helper (`tests/feature/coveragesupport/converter_coverage_flush.go`, enabled with `-tags coverageflush` and `COVERAGE_FLUSH_ON_TERM=1`) so `SIGTERM` flushes `GOCOVERDIR` counters before container teardown; `scripts/coverage/run.sh` strips `coverage_flush_testonly.go` when generating `coverage/binary.out`. The production `Dockerfile`, `compose.yaml`, and runtime binary behavior remain unchanged beyond the readiness configuration.
- `scripts/coverage/run.sh` shares one block-identity normalizer (`normalize_coverage`) between `coverage_total` and `merge_coverage_profiles`, fixing duplicate-block counting in raw `-coverpkg` unit profiles so each statement block is counted once with its maximum execution count.
- Verified full-run and accompanying check results:
  - `143` Python CI and harness gate tests passed (including `20` regression tests covering the coverage harness).
  - Unit statement coverage reached `80.9%` with this patch (`80.1%` on the `688a99b722fe8825968fc0472293b602dc8a3f6f` / `v1.1.0-alpha.3` baseline), verified with the native Go `1.26.9` toolchain.
  - `18` feature runner checks passed with `0` failures, and all Go feature and managed-database integration tests (`./tests/feature/` and `./internal/vfs/managed/`) passed with flushed `GOCOVERDIR` counters for `api`, `migrate`, and `converter`.
  - Merged repository-wide statement coverage (`coverage/cover.out`) reached `91.9%` against the `>= 90.0%` gate, independently confirmed with `go tool cover` on Go `1.26.9`.
- `COVERAGE_ONLY=1 ./scripts/coverage/run.sh` is an explicit unit-only diagnostic mode. It does not run the feature layer and never satisfies or claims the `>= 90.0%` repository coverage gate.

### Historical commit and branch push boundary during the semantic-release era (`[skip release]`)

At the time of the readiness release, the user authorized committing and pushing to `alpha` and `main` after the passing reviews, without publishing new container images. That authorization and its procedure are historical and describe the semantic-release pipeline active at that time:

- Because pushes to protected `alpha` and `main` triggered `.github/workflows/release.yml` (`cycjimmy/semantic-release-action` / `semantic-release`), each commit planned for that push included `[skip release]` so `semantic-release` skipped tag and GitHub release creation, which in turn prevented `.github/workflows/docker-publish.yml` from building and publishing new GHCR images.
- `[skip ci]` was not used so `.github/workflows/ci.yml` remained enabled on the pushed commits.

Current release automation no longer uses semantic-release; the live release and `[skip release]` behavior is documented in [`.github/ci-spec.md`](../.github/ci-spec.md) and `.github/workflows/release.yml`.

## Baseline and migration inventory (`v1.1.0-alpha.3` / `688a99b722fe8825968fc0472293b602dc8a3f6f`)

Inspecting the repository tags against the sibling Swarm stack confirms that the source baseline and `v1.1.0-alpha.3` point to the exact same commit:

- `git rev-parse v1.1.0-alpha.3^{commit}` resolves to `688a99b722fe8825968fc0472293b602dc8a3f6f`, matching the current `alpha` source baseline (`migrations/00001_initial_vfs_schema.sql` through `migrations/00004_managed_documents.sql` are already part of `v1.1.0-alpha.3`).
- `swarm/stacks/envai-aaas-alpha/docker-compose.yml` is currently pinned to `1.1.0-alpha.3`:
  - `ghcr.io/digitalygo/fake-filesystem-for-agents-api:1.1.0-alpha.3@sha256:c11141ec21a9013b88bd416f417585686674be88665fb9686ffd475ea405eb89`
  - `ghcr.io/digitalygo/fake-filesystem-for-agents-migrate:1.1.0-alpha.3@sha256:995b12d0e4b0a78f603959655d84b347d970a2be72f381663ed10d5a69ec747b`
  - `ghcr.io/digitalygo/fake-filesystem-for-agents-converter:1.1.0-alpha.3@sha256:8c5945570fa11df13c91eeb84684f04e30c243d6e711991191c39d9069217d7e`
- This readiness patch adds no SQL migrations relative to `v1.1.0-alpha.3`.
- The live deployed database schema state was not probed during this task and remains unknown. Inventorying the actual deployed schema version is a standard rollout prerequisite, but deploying this readiness fix does not require any new migration or reapplying `00004_managed_documents.sql`. Never require an unneeded migration to deploy this fix.
- Do not invent a new version tag or digest ahead of release publication, and do not modify the pinned `1.1.0-alpha.3` digests until the release pipeline has published and scanned the new image set.

## Future release and rollout checklist (requires explicit consent)

Execute the steps below only when each stage has explicit operator approval:

1. When rerunning the authoritative full test and coverage gate (`./scripts/coverage/run.sh` or `make test`), always use an isolated disposable checkout and container environment with no active local `vfs-*` containers or `postgres_data` / `seaweedfs_data` volumes that must be preserved. `tests/feature/run.sh` runs `docker compose -f compose.yaml -f tests/feature/compose.coverage.yaml down --volumes --remove-orphans` on startup and on exit using fixed container names (`vfs-postgres`, `vfs-blob-storage`, `vfs-blob-storage-init`, `vfs-converter`, `vfs-api`, `vfs-migrate`) and the default Compose project volumes. After confirming there is no collision with a shared local stack, run:

   ```bash
   ./scripts/coverage/run.sh
   ```

   Confirm that unit tests, containerized feature tests, flushed `GOCOVERDIR` binary counters, and merged repository-wide statement coverage pass the `>= 90.0%` gate (`COVERAGE_ONLY=1` is unit-only diagnostic mode and does not evaluate the gate). Because `tests/feature/run.sh` tears down its stack and volumes in its `EXIT` trap, do not run an extra `make down` against a shared local stack afterward.
2. Inventory the actual deployed database migration state (`goose_db_version`) as a normal pre-deploy check when live database inspection is approved. Because this readiness patch adds no migrations beyond `v1.1.0-alpha.3` (`688a99b722fe8825968fc0472293b602dc8a3f6f`), do not require an unneeded migration run or prescribe reapplying `00004_managed_documents.sql` to roll out this fix.
3. When image publication is explicitly authorized, run or manually trigger a release through the repository pipeline (`.github/workflows/ci.yml`, `.github/workflows/release.yml`, `.github/workflows/trigger-build.yml` when an empty trigger commit is needed, and `.github/workflows/docker-publish.yml`) so `api`, `migrate`, and `converter` are built, scanned with Trivy, and published as one coherent tag and digest set. Current release markers and manual trigger behavior are documented in `.github/ci-spec.md`.
4. Update `x-ffs-api-image`, `x-ffs-migrate-image`, and `x-ffs-converter-image` in `swarm/stacks/envai-aaas-alpha/docker-compose.yml` only after all three published tags and `@sha256:...` digests exist in GHCR. Verify that:
   - `READINESS_TIMEOUT` (`15s`) is strictly less than the API `healthcheck.timeout` (`20s`). If `READINESS_TIMEOUT` is increased for a specific environment, increase the API container `healthcheck.timeout` above the new value so the container runtime never kills `/readyz` before the `503` response is written.
   - Converter healthchecks remain unchanged.
   - All S3 secrets (`envai-aaas-fake-filesystem-s3.secret`), `S3_KEY_PREFIX: vfs/alpha`, and bucket configuration remain unchanged (no S3 permission or ACL changes are part of this rollout).
5. With separate approval for live Swarm operations, deploy the stack (`docker stack deploy --with-registry-auth --detach=false -c docker-compose.yml envai-aaas-alpha`) and verify service health and `/readyz`. Do not retry the batch of 60 documents during or after rollout unless the user gives separate explicit consent for that batch retry.
6. If rollout or readiness checks fail, roll back `x-ffs-api-image`, `x-ffs-migrate-image`, and `x-ffs-converter-image` together to the last known-good coherent digest set (`1.1.0-alpha.3`), preserving `S3_KEY_PREFIX`, S3 credentials, and database state.
