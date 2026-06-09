---
status: draft
created_at: 2026-06-09
---

# Plan for database services, path encoding, and migrations

## Problem statement

The virtual filesystem depends on PostgreSQL as the canonical store, `ltree` as the hierarchy index model, and an S3-compatible blob backend for binary payloads. The database-facing plan must turn the greenfield bootstrap into a real persistence layer, create the migration story required by Docker-from-day-0, and publish shared path and storage primitives that the API plan can reuse without redefining behavior.

## Decision summary

- Own the canonical path normalization and reversible `ltree` encoding in this plan because both the repository layer and the API layer depend on the same rules.
- Use plain SQL migrations managed by `pressly/goose/v3` so schema history stays readable, reviewable, and runnable from a one-shot container.
- Seed the logical root directory `/` during the initial migration so downstream code can treat root existence as an invariant.
- Use `github.com/jackc/pgx/v5` for PostgreSQL connectivity and transaction control.
- Use an internal blob adapter backed by S3-compatible storage through the AWS SDK for Go v2. Keep the adapter path-independent so file moves and renames never rename objects in storage.
- Complete the real `migrate` Compose service in this plan and make it fail fast if `ltree` cannot be enabled or the schema cannot be applied.
- Keep repository interfaces narrow and command-agnostic. The API plan should compose primitives such as list, read text, write content, move subtree, and fetch metadata rather than speaking SQL directly.

## Target state

After execution of this plan, the repository should contain:

- SQL migrations that create and evolve the VFS schema.
- A shared path package that:
  - normalizes absolute POSIX paths;
  - rejects relative or traversal paths;
  - encodes path segments into reversible `ltree` labels;
  - decodes `ltree` labels back into normalized path segments when needed.
- PostgreSQL bootstrap code using `pgx/v5`.
- Repository and transaction helpers for nodes and blobs.
- A blob storage adapter interface plus an S3-compatible implementation.
- A real `cmd/migrate` binary and Compose `migrate` service.
- Automated tests that prove migrations, path encoding, subtree queries, and blob cleanup semantics before any HTTP handlers are added.

## Step-by-step procedure

1. **Start only after the bootstrap checkpoint passes**
   - Confirm that Plan 1 has frozen the module path, Docker naming contract, and dependency families.
   - Reuse the service names and env names from the bootstrap plan exactly; do not redefine them.
   - Expected assignment: orchestrator.

2. **Create the migration convention and initial schema**
   - Add a migrations directory structure and naming convention such as `0001_initial_vfs_schema.sql`.
   - The first migration must:
     - enable `ltree` with `CREATE EXTENSION IF NOT EXISTS ltree`;
     - create `vfs_blobs`;
     - create `vfs_nodes` with `absolute_path`, `path_tree`, `node_kind`, `content_text`, `blob_id`, `size_bytes`, `mime_type`, `checksum_sha256`, `created_at`, and `updated_at`;
     - create the unique B-tree index on `absolute_path`;
     - create the GiST index on `path_tree` using `gist_ltree_ops`;
     - insert the logical root row for `/`.
   - Add follow-up migrations only if they express a real schema evolution, not just stylistic separation.
   - Expected assignment: implementation agent.

3. **Implement the shared path package**
   - Build one package that owns:
     - path normalization;
     - path validation failure reasons;
     - reversible `ltree` encoding using a constant root label and `s_<hex-utf8-bytes>` per segment;
     - label length overflow detection.
   - Unit-test edge cases thoroughly: repeated slashes, trailing slash handling, root path, Unicode segments, reserved traversal patterns, and encoded label overflow.
   - Make this package the only source of truth for path-to-`ltree` conversion. Later API code must call it, not reimplement it.
   - Expected assignment: implementation agent.

4. **Implement PostgreSQL connection and migration runner code**
   - Add `pgx/v5` pool setup under `internal/platform/db`.
   - Add `cmd/migrate` so the migration runner can be invoked inside a container without requiring host tooling.
   - Ensure startup fails fast when `ltree` is missing, the DSN is invalid, or migrations are not applied cleanly.
   - Update Compose so `migrate` becomes a real one-shot service instead of a placeholder.
   - Expected assignment: implementation agent.

5. **Implement repository interfaces and PostgreSQL adapters**
   - Create repository interfaces that support the API plan without forcing SQL awareness upward.
   - Suggested boundaries:
     - node lookup by absolute path;
     - subtree listing and descendant checks through `ltree` operators;
     - text content read and write primitives;
     - node creation, rename, delete, copy, and metadata retrieval;
     - transaction helpers for subtree mutations.
   - Explicitly support row locking or scope locking for directory `rm`, `cp`, and `mv` so later command handlers can preserve atomic caller-visible behavior.
   - Expected assignment: implementation agent.

6. **Implement the blob metadata store and blob adapter**
   - Store blob metadata in `vfs_blobs` and keep object keys opaque.
   - Design immutable blob keys that do not include filesystem paths.
   - Implement the S3-compatible adapter with explicit operations for temporary upload, immutable commit or association, stream read, and cleanup.
   - Choose one cleanup strategy now for failed writes: same-request cleanup first, with an explicit backlog item only if asynchronous cleanup is later needed.
   - Expected assignment: implementation agent.

7. **Add database and storage tests before the API layer starts**
   - Write integration tests that prove:
     - migrations run end to end on a fresh PostgreSQL instance;
     - the root row exists after migration;
     - absolute path normalization and `ltree` encoding round-trip correctly;
     - subtree queries work through the GiST-backed `ltree` index model;
     - path conflicts and descendant checks behave predictably;
     - temporary blob cleanup leaves no persistent orphan on failed write scenarios.
   - Run these tests against the same containerized dependencies the final stack will use.
   - Expected assignment: implementation agent and orchestrator.

8. **Run the persistence security checkpoint**
   - Ask `security-review-specialist` to review:
     - path traversal rejection;
     - SQL query construction and parameterization;
     - transaction and locking boundaries for subtree mutations;
     - whether blob cleanup failures could leak data or create dangling references;
     - whether any error path could expose SQL or storage internals.
   - Fix findings before the API plan begins.
   - Expected assignment: `security-review-specialist` plus implementation agent.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Path normalization and `ltree` encoding are implemented twice in different layers | High | Make one shared package in this plan and require all later code to call it |
| Encoded labels exceed PostgreSQL `ltree` limits for long Unicode names | High | Add explicit overflow detection and tests before repository code is consumed by handlers |
| The root row is missing or duplicated | Medium | Seed `/` in the initial migration and test the invariant immediately after migration |
| Subtree move or delete locking is underspecified | High | Publish repository-level transaction helpers and locking rules before any command handler calls them |
| Blob upload failures leave orphaned objects or dangling metadata | High | Choose a concrete cleanup strategy now and test it with failure injection |
| The migration service exists in Compose but cannot fail fast | High | Make `cmd/migrate` the real authority and wire container exit codes into Compose behavior |

## Success criteria

- [ ] A real migration runner exists and can create the VFS schema on a clean PostgreSQL instance with `ltree` enabled.
- [ ] The database schema includes `vfs_nodes`, `vfs_blobs`, the required indexes, and the logical root row for `/`.
- [ ] One shared package owns path normalization and reversible `ltree` encoding, and its tests cover edge cases thoroughly.
- [ ] PostgreSQL repositories expose command-ready primitives without leaking SQL concerns into the future API layer.
- [ ] The blob adapter uses path-independent immutable keys and has a tested cleanup path for failed writes.
- [ ] Compose contains a real one-shot `migrate` service that later API readiness can depend on.
- [ ] A security review has covered traversal, SQL, locking, and blob cleanup concerns before Plan 3 starts.

## Research references

- `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
- `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
- `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
- `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
- `substrate/analysis/Specifiche dei comandi del filesystem virtuale per agenti.md`
- `substrate/traces/plans/2026-06-09-project-bootstrap-docker-go-foundation.md`
- <https://www.postgresql.org/docs/current/ltree.html>
- <https://go.dev/dl/>
- <https://pkg.go.dev/net/http>
