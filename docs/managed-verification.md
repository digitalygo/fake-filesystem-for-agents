# Managed Markdown verification

## Scope and baseline

The change is based on FFS `alpha` commit
`d446afa866b6ddd7754617307cdbcd351d46e25b`. It adds the authenticated managed API,
scoped PostgreSQL metadata/receipts/leases, and protections around the existing
FFS nodes. It introduces no alternate Markdown store, semantic epoch, workspace
artifact-write pause, paid provider calls, infrastructure credentials, deployment,
or changes to `main`/`alpha`.

## Tests

Real PostgreSQL 18 integration tests are in `internal/vfs/managed/*_test.go` and
run when `FFS_TEST_DSN` or `POSTGRES_DSN` points to a disposable test database.
Each test creates its own schema, applies the embedded migrations, and drops only
its test schema afterward. The existing Compose feature runner now includes the
managed package and merges its coverage into the unchanged repository 90% gate.

The suite exercises:

- Exact UTF-8 content and range boundaries, trailing newline preservation, more
  than 1,000 lines, and rejection of lossy invalid-Unicode JSON inputs
- Opaque handles across move; monotone revisions; concurrent create/CAS; ABA
  delete/recreate; missing/stale/cross-scope identities
- RAW immutability, trusted lifecycle capabilities, withdrawn RAW move rejection,
  and generic legacy write/edit/touch/copy/move/convert/archive/recursive-delete
  denial, including the PostgreSQL trigger
- Complete paginated inventory/search across 1,005 documents, including a full
  1,000-entry transport page and restart over 1,006 entries after mutation; literal
  case-sensitive matching; filter-bound and revision-invalidated cursors
- Durable acquire identity and resource-fence preconditions; delayed first
  acquire; expired renewals; higher-priority waiters; both mutation/queue lock
  orderings; DB clock checked after waiting for destination-parent, relation,
  document, scope, resource and lease-request locks
- One mutation per grant, receipt replay after expiry/release, replay that cannot
  consume a successor grant, and independently mutable artifact resources
- Injected receipt-write failure rolling back content/revision; post-commit
  response-loss recovery and concurrent idempotent replay
- Authentication, capability checks, strict request bodies, typed sanitized
  errors, invalid startup credentials, and recovery after database loss

Local commands (using the configured disposable PostgreSQL instance):

```sh
export FFS_TEST_DSN="$DATABASE_URL"
go test -p=1 -count=1 -coverpkg=./... -coverprofile=all.cover ./...
go test -race -count=1 -coverprofile=managed.cover ./internal/vfs/managed
go vet ./...
go build ./cmd/api ./cmd/migrate ./cmd/converter
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s .github/scripts/tests -q
git diff --check
```

Final validation used Go 1.26.9 and real PostgreSQL 18.3. The full serial Go test
suite passed with 90.5% total statement coverage. The new managed package passed with the race detector and 90.9%
statement coverage. All 123 Python gate tests passed. OpenAPI YAML parsing and
internal/external reference checks passed. The final Go vet and API/migrate/converter native binary builds also passed.

## Explicit limitations and pre-existing failures

`make lint`, `make test`, Docker Compose configuration, the complete
SeaweedFS/converter feature stack, and Docker image builds require Docker, which
was unavailable in the implementation environment. Equivalent native Go vet,
unit/integration/race tests and Go binary builds were run. The complete Docker
workflow still needs its normal CI run; the local checks are not claimed to be a
full Compose pass.

A broad repository race run found pre-existing asynchronous archive-test races.
They were reproduced against an untouched checkout of the baseline commit with:

```sh
go test -race -coverpkg=./... -count=5 \
  -run 'TestHandlerArchiveUploadExtract' ./cmd/api
```

The baseline report includes `fakeJobRepo.UpdateJob` writing its map at
`cmd/api/main_test.go:73` concurrently with `fakeJobRepo.FindJob` reading it at
`:59`, called by `TestHandlerArchiveUploadExtract_StageBlobError` at `:2740` while
`archiveUploadExtract` stages the uploaded archive in a background goroutine.
The baseline test failed with `race detected during execution of test`; the
larger repeated race run was also killed while exercising memory-heavy legacy
fixtures. Those unrelated tests were not weakened or changed. The new managed
real-PostgreSQL suite passes the race detector separately.

Local PostgreSQL is 18.3; Compose remains pinned to its existing 18.4 image.
The repository's pre-existing Go/Docker toolchain pins remain unchanged rather
than mixing release-security upgrades into this feature. Deployment must use a
patched supported toolchain and review those existing pins separately.

Registration refuses existing legacy file content rather than silently adopting
it. Rolling migration 00004 down is deliberately blocked while managed scopes
exist, so a rollback cannot reopen protected RAW through legacy routes. Larger
real-provider files, infrastructure proxy sizing, provider smoke tests, and the
cross-repository Envai lifecycle integration remain rollout checks.


## Independent review: parent-FK lock expiry

Independent PostgreSQL review reproduced a create that checked its grant, then
waited on a destination directory's foreign-key row lock until after expiry and
incorrectly committed. The same gap also affected move. It is now fixed:

- `ensureDirs` acquires `FOR KEY SHARE` on existing ancestors and the destination
  parent before the final authoritative clock check. Newly created parents are
  already owned by that transaction. The subsequent parent FK needs no new
  conflicting row lock.
- Mutations obtain the ordinary `ROW EXCLUSIVE` relation locks on every table
  they modify before the clock check, avoiding later implicit relation-lock
  upgrades. These locks are compatible with other ordinary writers.
- The selected lease request is locked `FOR UPDATE` before checking the clock,
  so consuming the grant cannot wait on that row afterward. Acquire also
  refreshes its database clock after any request-row wait before returning an
  existing grant or minting a new one.
- Scope, resource and existing document rows are already locked; new-document
  and receipt uniqueness is serialized by the scope row. Foreign-key targets
  are either locked already or created in the same transaction. Existing-file
  deletes update the already-locked managed document reference. Normal schema
  writes therefore introduce no remaining unacquired blocking row/relation lock
  after the authoritative check. No HTTP/S3 operation runs in the transaction.

The independent overlay reproducer passes after the fix. The final rerun used
Go 1.26.9 and PostgreSQL 18.3: all serial Go tests passed at 90.5% total coverage,
the managed real-database race suite passed at 90.9%, and Go vet plus all three
native binary builds passed. All 123 Python gate tests passed again. Committed regressions in
`lock_expiry_test.go` confirm the actual PostgreSQL blocking relationship before
letting the FFS database clock pass the grant's expiry. Both create and move are
rejected after a parent lock wait; content and receipt table-lock waits and
lease-row waits are also covered. Failed mutations leave no target content or
receipt; an expired move preserves the original handle/path/revision/content.
The suite also rejects a repeated acquire that expires while its request row is
locked. These tests run with the race detector on real PostgreSQL 18.
