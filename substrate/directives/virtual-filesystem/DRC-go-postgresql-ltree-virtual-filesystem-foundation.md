---
type: integration
priority: critical
area: virtual-filesystem
---

# Go + PostgreSQL ltree virtual filesystem foundation

## Purpose & Context

Implement the virtual filesystem as a greenfield Go service backed by PostgreSQL and `ltree`, aligned with the existing expectations and analysis documents. The system must accept only absolute POSIX paths, return shell-like textual feedback for agent compatibility, hide all internal identifiers and storage details, and be runnable through Docker from day 0 for local development, CI, and smoke testing.

## Actors and Roles

- **Agents and internal services**: Submit filesystem commands, expect deterministic POSIX-style behavior, and never see internal IDs or storage topology.
- **Virtual filesystem API service**: Written in Go, validates requests, normalizes paths, executes command logic, and produces the canonical `response` string.
- **PostgreSQL service**: Source of truth for hierarchy, metadata, text content, and command-visible state; `ltree` is the indexing model for subtree queries.
- **Blob storage adapter**: Stores binary payloads behind an internal interface; local Docker uses an S3-compatible service such as MinIO, while callers remain unaware of backend details.
- **Platform and CI runners**: Boot the entire stack with Docker Compose, execute migrations, run tests, and verify health without requiring host-installed Go, PostgreSQL, or storage tooling.

## Implementation Requirements

### Base architecture

- Implement a single stateless Go API process with clear internal boundaries:
  - transport layer for HTTP request parsing and streaming responses;
  - command application layer for `ls`, `read_file`, `touch`, `rm`, `cp`, `mv`, `mkdir`, `tree`, `edit_file`, `get_file_binary`, `write_file`, `glob`, `grep`, and `get_file_metadata`;
  - persistence layer for PostgreSQL access;
  - blob storage adapter for binary payload reads and writes.
- Keep command handlers thin. Shared behaviors such as path normalization, subtree loading, overwrite checks, truncation rules, and shell-style error formatting must live in reusable services, not be reimplemented per handler.
- Keep the transport contract independent from storage details. Command handlers may use internal UUIDs, object keys, and transactional helpers, but none of those identifiers may appear in any client-visible payload.

### Docker-first runtime from day 0

- The repository must be runnable with `docker compose up --build` from the first implementation milestone.
- Provide at minimum these services in Compose:
  - `api`: the Go service built from a multi-stage Dockerfile;
  - `postgres`: PostgreSQL with the `ltree` extension enabled during bootstrap;
  - `migrate`: a one-shot migration runner that blocks `api` readiness until schema creation succeeds;
  - `blob-storage`: local S3-compatible storage for binary payloads;
  - optional `blob-storage-init` or equivalent bootstrap task for bucket creation.
- Expose health checks for PostgreSQL, blob storage, and the Go API. The API must not report healthy until database connectivity, `ltree` availability, and blob storage reachability have all been verified.
- Local development, integration tests, and CI smoke tests must use the same containerized dependencies. Host-installed binaries may be optional for editor convenience, but they must not be required to boot, migrate, or test the stack.

### Persistence model

- Use PostgreSQL as the canonical store for directory hierarchy, metadata, and text content.
- Create a `vfs_nodes` table that stores at minimum:
  - internal primary key;
  - `absolute_path` as canonical text path, unique;
  - `path_tree` as encoded `ltree`, unique;
  - `node_kind` with at least `file` and `directory`;
  - `content_text` for textual file bodies;
  - `blob_id` nullable for binary-backed content;
  - `size_bytes`, `mime_type`, `checksum_sha256`, `created_at`, and `updated_at`.
- Create a `vfs_blobs` table for immutable binary payload metadata, including at minimum `blob_id`, storage key, checksum, size, mime type, and timestamps.
- Add a unique B-tree index on `absolute_path` and a GiST index on `path_tree` using `gist_ltree_ops` so subtree reads, copies, moves, and deletes can use indexed `ltree` operators.
- Treat `/` as a logical root node stored explicitly as a directory row.

### Path canonicalization and `ltree` mapping

- Normalize every incoming path before any database lookup:
  - require an absolute POSIX path beginning with `/`;
  - reject empty strings, relative paths, `.` segments, and `..` segments;
  - collapse repeated `/` characters;
  - remove trailing `/` except for the root path.
- Store the normalized absolute path verbatim as the client-facing source of truth.
- Derive `path_tree` from the normalized path through a deterministic reversible encoding per segment. This is required because file names can contain characters that would conflict with `ltree` label separators or locale-specific matching.
- Use a constant synthetic root label such as `root`, then encode each path segment to a safe lowercase hexadecimal label with a stable prefix, for example `s_<hex-utf8-bytes>`. This keeps every `ltree` label inside the documented allowed character set while remaining reversible.
- Reject a path segment if its encoded label would exceed PostgreSQL `ltree` label length limits. The resulting command response must still use shell-style wording.

### Transactions and consistency rules

- Wrap every metadata mutation in a PostgreSQL transaction.
- For subtree mutations (`rm`, `cp`, `mv` on directories), lock the affected source and destination scopes before applying changes so concurrent writers cannot create duplicate paths or partial subtree moves.
- Blob storage keys must be path-independent and immutable. Moving or renaming a file must update database state only; it must not rename objects in blob storage.
- Copying a binary-backed file may reuse the same immutable blob reference. Garbage collection of unreferenced blobs may be asynchronous, but command completion must reflect the correct logical filesystem state immediately after commit.
- If a blob upload fails before transaction commit, abort the command and leave the database unchanged. If a transaction fails after a temporary upload, delete the temporary object in the same request path or enqueue guaranteed cleanup.

### Query and search strategy

- Use `ltree` operators such as `<@` and `@>` for subtree listing, subtree deletion, and descendant checks.
- Keep text searches scoped by subtree path first, then evaluate content matching only on candidate text files under that subtree.
- Store text content as UTF-8 and preserve exact bytes for command-visible responses except where explicit truncation rules apply.

### Observability and operations

- Emit structured logs from the Go service with command name, normalized path inputs, duration, result class, and truncation flags, but never log full binary payloads.
- Provide a health endpoint and a readiness endpoint. Readiness must fail when migrations are pending or any required dependency is unavailable.
- Include a containerized smoke test that boots Compose, creates sample directories and files, exercises a representative command flow, and tears the stack down cleanly.

## Inputs & Outputs

- **Inputs**:
  - HTTP JSON command requests containing absolute path fields and command-specific options;
  - streamed binary request bodies for binary writes when needed;
  - environment variables injected through Docker Compose for database DSN, storage endpoint, credentials, and service ports.
- **Outputs**:
  - JSON responses for command operations, always including `response` as the primary agent-facing field;
  - HTTP binary streams for binary download operations;
  - migration status, health status, and structured logs for operators.

## Edge / Failure Cases

- Invalid or non-canonical paths must be rejected before any storage interaction.
- Root path deletion, root path renaming, and moving a directory into one of its own descendants must be blocked explicitly.
- Missing parent directories must produce deterministic shell-style errors instead of implicit auto-creation, unless a command explicitly supports parent creation.
- If PostgreSQL starts without `ltree`, the migration container must fail fast and prevent the API from becoming ready.
- If blob storage is unavailable, text-only commands may continue only if they do not require blob access; any command that needs binary storage must fail explicitly and leave no partial writes.

## Acceptance Criteria

- [ ] `docker compose up --build` boots the Go API, PostgreSQL, migrations, and blob storage without requiring host-installed Go or PostgreSQL tooling.
- [ ] PostgreSQL enables `ltree`, creates the virtual filesystem schema, and exposes indexed subtree queries through `path_tree`.
- [ ] The API stores canonical absolute paths as client-visible truth and a separate reversible `ltree` encoding for hierarchy traversal.
- [ ] File moves and directory moves are logically atomic from the caller perspective and never expose internal identifiers or storage keys.
- [ ] Binary storage references are path-independent so rename and move operations do not require physical object renames.
- [ ] Containerized smoke tests verify at least one end-to-end flow covering directory creation, text write, text read, subtree listing, rename, and cleanup.

## Constraints / Non-goals

- Do not expose S3 buckets, object keys, database primary keys, or any other internal storage identifiers in client-visible responses.
- Do not depend on the host filesystem as the canonical data store.
- Do not require Kubernetes, cloud-managed services, or manual post-start bootstrap steps in the first milestone; Docker Compose is the required baseline runtime.
- Do not implement implicit directory merge semantics for complex subtree copies or moves until they are explicitly specified in a future directive.
