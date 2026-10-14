# Managed Markdown verification

## Scope and baseline

The change is based on FFS `alpha` commit
`d446afa866b6ddd7754617307cdbcd351d46e25b`. It adds the authenticated managed API,
scoped PostgreSQL metadata/receipts/leases, and protections around the existing
FFS nodes. It introduces no alternate Markdown store, semantic epoch, workspace
artifact-write pause, paid provider calls, infrastructure credentials, deployment,
or changes to `main`/`alpha`.

Review coordination: [FFS PR #9](https://github.com/digitalygo/fake-filesystem-for-agents/pull/9)
[Envai Teams backend PR #45](https://github.com/digitalygo/envai-teams/pull/45),
and [PHP SDK PR #7](https://github.com/digitalygo/envai-teams-sdk-php/pull/7).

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

Initial managed-feature validation used Go 1.26.9 and real PostgreSQL 18.3. The full serial Go test
suite passed with 90.5% total statement coverage. The new managed package passed with the race detector and 90.9%
statement coverage. All 123 Python gate tests passed. OpenAPI YAML parsing and
internal/external reference checks passed. The final Go vet and API/migrate/converter native binary builds also passed.

## Environment limitations and initial race finding

`make lint`, `make test`, Docker Compose configuration, the complete
SeaweedFS/converter feature stack, and Docker image builds require Docker, which
was unavailable in the implementation environment. Equivalent native Go vet,
unit/integration/race tests and Go binary builds were run. The initial published feature head `16b3781b03a1b0faf05c7d7b41fd2cd87160dfde`
subsequently passed [CI run 38450868239](https://github.com/digitalygo/fake-filesystem-for-agents/actions/runs/38450868239):
both Compose configuration checks, `make test`, and all three Docker image builds
passed. Local native checks are not claimed to be a Compose pass; the follow-up
changes below still need CI on their own published commit.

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
fixtures. The approved follow-up below fixes the confirmed fixture race without adding
source-level skips or reducing test data. The original failure remains documented
for before/after traceability.

Local PostgreSQL is 18.3; Compose remains pinned to its existing 18.4 image.
The approved follow-up below updates the confirmed Go security-patch gap;
unrelated dependency and PostgreSQL image versions are unchanged.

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

## Follow-up: asynchronous archive fixture race and patched Go toolchain

The archive handler fixture now protects its job map with an RWMutex and copies
records at every ownership boundary, including both JSON buffers and the optional
claim timestamp. This fixes the reproduced `UpdateJob`/`FindJob` race and prevents
callers from changing stored snapshots after a lock has been released. Duplicate
handler fixtures now share that implementation. The staging blob fixture also
locks its map and allocates a distinct key per upload. Error injection is set up
before the handler or staging goroutine starts.

Regressions cover concurrent create/update/poll/stage/read operations, independent
job snapshots, and retained payload ownership. Archive success now waits for
`pending` and compares the staged ZIP bytes exactly; staging failure still checks
`failed` and its error text. Service-worker fixtures were audited: their worker
steps run synchronously, so they do not share the asynchronous handler race.
Production uses the concurrency-safe pgx pool, scans each poll into a fresh
JobRecord, and retains no caller-owned payload buffers. A real PostgreSQL
`TestArchiveJobConcurrentPolling` regression exercises updates and four polling
readers concurrently, checking atomic status/payload snapshots and ownership.
Its table is cloned into a temporary isolated schema so the live Compose archive
worker cannot claim the test records.
No related production data race was found in this bounded audit.

The tagged feature vet check additionally caught an existing unchecked HTTP
error before `resp.Body.Close()` in the binary-directory test. It now checks the
error before using the response, preserving the original response assertions.

Go 1.26.9, released October 8, fixes security issues in the Go command and the
crypto/tls, html/template, net/http, net/textproto and os packages. The old 1.26.6
pins therefore missed a confirmed security patch. See the [official release
history](https://go.dev/doc/devel/release#go1.26.9).

All Go build/test entrypoints and the go.mod floor now use 1.26.9. Dockerfile,
Makefile, coverage runner, feature runner and the existing pin-parity tests agree
on this immutable multi-platform image:

```
golang:1.26.9-alpine3.24@sha256:3082400e369fa24d5fc60bca20edab3f6d604e0c5a690ec66b295eff4dd87ade
```

The Docker registry's content digest matched an independent SHA-256 calculation
of its OCI index bytes. All eight Linux platform image configs were verified by
digest and report `GOLANG_VERSION=1.26.9`, `GOTOOLCHAIN=local`. The
[official image source](https://github.com/docker-library/golang/blob/863ac37dfb5a3fd948626c8b4a818b6bd73b88a8/1.26/alpine3.24/Dockerfile)
and [official-images library](https://github.com/docker-library/official-images/blob/master/library/golang)
confirm provenance. Native API, migrate and converter builds are separately
checked with `go version -m`; registry config inspection does not substitute for
executing Docker containers.


The follow-up source scan with govulncheck 1.9.0 also found
[GO-2026-6629 / CVE-2026-56851](https://pkg.go.dev/vuln/GO-2026-6629) in the imported
`golang.org/x/text/secure/precis` package at v0.39.0. Its shared `Profile.String`
symbol is reachable via pgx's SCRAM authentication. The advisory specifically
describes the Nickname profile; pgx uses OpaqueString, so this report does not
claim a demonstrated exploitable Nickname-input route in FFS. The affected
dependency is nevertheless minimally patched to the fixed v0.41.0, along with
its required x/sync v0.22.0 minimum. The existing x/text floor test is updated;
no unused x/net dependency was added or upgraded. Module checksum verification
passed, and the post-patch source scan reports no vulnerabilities.

### Boundary-test resource evidence

Both original large-input cases remain enabled in the normal suite:
`TestHandlerArchiveUploadExtract_Oversized` uses the exact 600 MiB + 1 byte
boundary, and `TestExtractZipFromBlob_TooLarge` retains 600 MiB + 10 bytes.
Both now assert the specific size-limit error, so an unrelated invalid-ZIP error
cannot make them pass. The API test streams its input and preparses the full form
to a disk-backed file; this isolates the archive-size guard from transport
parsing, which the other handler tests exercise. It does not reduce the limit or
payload size. No test has gained a source-level skip.

A whole-repository race run was attempted. These two cases were killed by the
environment rather than reporting a race or assertion failure. Individual serial
diagnostic retries used `GOMAXPROCS=1 GOGC=5 GOMEMLIMIT=256MiB`, directly executing
race-compiled test binaries with `-test.parallel=1 -test.count=1` and the exact
single-test name. Both terminated with SIGKILL (shell-equivalent exit 137): the
API case after 35.18 seconds, sampled peak RSS 5,493,956 KiB; the service case
after 9.25 seconds, sampled peak RSS 5,453,768 KiB. Child resource-accounting peaks
were 5,494,540 and 5,520,332 KiB respectively. `/proc/self/cgroup` reported `0::/`,
but `/sys/fs/cgroup` was absent; an exact configured memory limit or OOM-counter
confirmation was therefore unavailable. The observed resource limit is not
presented as a proven production OOM defect.

Every other test is also run with the race detector, and the changed asynchronous
archive cases are repeated 20 times. The two high-memory cases still run in the
complete non-race suite. The following local race command explicitly excludes
only those two resource-limited diagnostics; it is not described as a complete
race pass and does not change the repository's normal CI gate:

```sh
GOMAXPROCS=2 GOGC=25 GOMEMLIMIT=1GiB go test -race -p=1 -parallel=2 -count=1 \
  -skip '^(TestHandlerArchiveUploadExtract_Oversized|TestExtractZipFromBlob_TooLarge)$' \
  -coverpkg=./... -coverprofile=bounded-race.cover ./...
go test -race -count=20 \
  -run 'TestArchive(JobFixture|Fixtures)|TestHandlerArchiveUploadExtract_(Success|StageBlobError)' ./cmd/api
go test -race -tags=feature -count=10 -run TestArchiveJobConcurrentPolling ./tests/feature
go vet -tags=feature ./tests/feature
go mod verify
govulncheck ./...
```


### Final follow-up results

After the dependency patch, Go 1.26.9 and real PostgreSQL 18.3 passed the complete
normal suite at **90.6%** statement coverage, including both full-size cases.
The explicitly bounded all-other-tests race run passed at **90.5%**; the managed
real-database race suite passed at **90.9%**. The changed archive concurrency,
snapshot and asynchronous staging cases passed 20 repeated race runs. Production
PostgreSQL job polling passed 10 repeated race runs. Normal and feature-tagged
Go vet, all 123 Python gate tests, shell syntax checks, module checksum
verification and diff checks passed. API, migrate and converter native builds
passed; build metadata confirms Go 1.26.9, with the applicable linked x/text and
x/sync versions matching v0.41.0 and v0.22.0. The post-patch govulncheck source scan
reports no vulnerabilities.

At that stage, the two individually measured race-memory failures above remained
an explicit local verification limit. The review remediation below supersedes
that race limitation. Docker remains unavailable locally; each published commit
still needs the existing full Docker/Compose CI workflow, and an older successful
CI run is not substituted for that check.

## Review remediation: staging cleanup and bounded archive reads (2026-10-14)

The confirmed managed-denial leak is fixed by registering cleanup of the trusted,
job-owned staging token before checking destination authorization. The denial
still happens before any archive open, ZIP parsing, or destination write. Cleanup
uses its existing fresh, ten-second context, so cancellation of the request or
job cannot suppress it. Direct, cancelled, and worker regressions verify one
abort of the owned token, preservation of a second staged upload, zero archive
opens, and unchanged VFS nodes. The original independent review reproducer now
passes unchanged. The real-PostgreSQL managed-denial fixture now stages actual
ZIPs instead of supplying a nil blob dependency and a fabricated token.

Memory profiling of the unchanged large fixtures confirmed unnecessary production
allocation: `io.ReadAll` allocated about 1,312 MiB while reading each 600 MiB
boundary input. Two narrow changes remove that overhead:

- The upload handler rejects an oversized `multipart.FileHeader.Size` measured
  by the server's parser before opening or copying the uploaded file. Its bounded
  read and byte-count check remain in place for accepted files.
- Uploaded staging blobs are copied through a cancellation-aware, bounded reader
  into a private 0600 temporary file. Shared extraction now accepts `io.ReaderAt`,
  preserving the existing ZIP validation and extraction rules without retaining
  another archive-sized heap buffer. At most 600 MiB plus one sentinel byte is
  copied. All returns close/remove the temporary file and abort the original
  job-owned staging object.

Regressions exercise the actual 600 MiB, 600 MiB+1, and 600 MiB+10 boundaries;
malformed/truncated ZIPs; exact successful content; injected temporary-file
creation, source-read, destination-write, and close failures; cancellation before
and during reading; and removal of temporary files. No existing large input,
assertion, or skip changed. SHA-256 checks confirm that both original test files
(`cmd/api/main_test.go`, `internal/vfs/service/archive_test.go`) match the
pre-remediation copies exactly.

The after-change allocation profiles show about 7.6 MiB total sampled allocations
for the API boundary and 1,202 MiB for the service boundary. The latter still
includes both unchanged 600 MiB test-fixture allocations (input and fake-reader
string copy). These are allocation/heap measurements, not a claim that temporary
storage never consumes memory: the supplied Compose API uses a 1 GiB `/tmp`
tmpfs and a 2 GiB memory limit. Operators must retain sufficient writable
temporary-storage capacity for the bounded spool.

### Newly executed verification

With Go 1.26.9 and disposable PostgreSQL 18.3:

```sh
export FFS_TEST_DSN="$DATABASE_URL" POSTGRES_DSN="$DATABASE_URL"
unset GOGC GOMEMLIMIT GOMAXPROCS GORACE GOFLAGS
go test -race -p=1 -count=1 -v ./...
go test -p=1 -count=1 -coverpkg=./... -coverprofile=full-normal.cover ./...
go vet ./...
go vet -tags=feature ./tests/feature
go build ./cmd/api ./cmd/migrate ./cmd/converter
go mod verify
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s .github/scripts/tests -v
# After applying the embedded migrations to the disposable database:
go test -race -tags=feature -count=10 -run '^TestArchiveJobConcurrentPolling$' ./tests/feature
```

The **complete race suite passed**, exit 0 in 193.32 seconds, with no skipped
tests or reduced fixtures. `-p=1` serializes packages, as the existing coverage
runner does; no GC, heap, CPU, or race-detector caps were set. Both original large
tests passed, as did `TestCreateZip_TooManyEntries`. Sampled peak process RSS was
86,828 KiB for API tests and 3,245,176 KiB for service tests; the unrelated
converter package peaked at 3,861,392 KiB and also passed.

The preceding default package-parallel full-race attempt is retained as a failed
run: both archive boundaries passed, but `cmd/converter` received SIGKILL while
packages ran concurrently. No race report was emitted. Cgroup limit/OOM counters
remain unavailable, so the precise host kill mechanism is not asserted. This
failed attempt is distinct from the subsequent complete serialized-package pass.

The complete normal suite passed at **90.6%** statement coverage. All 34 production
statements intersecting the remediation diff were covered; `ExtractZipFromBlob`
and every new spool helper have **100%** statement coverage. Vet, feature-tagged
vet, all three native builds, module checksum verification, all **123 Python
gate tests**, ten real-PostgreSQL polling race repetitions, actionlint, shell
syntax, and diff checks passed. Default golangci-lint still reports the prior
debt (75 reported issues on both baseline and modified trees); lint restricted
to this remediation patch reports zero issues. The same four pre-existing
unformatted Go files are unchanged. These new local results do not claim a
Docker/Compose or published-commit CI pass.
