---
status: draft
created_at: 2026-06-09
---

# Plan for the HTTP API, command handlers, and full-stack verification

## Problem statement

The virtual filesystem still needs its public command surface: a small Go HTTP service that exposes the contract defined in the directives, preserves POSIX-like caller semantics, and completes the Docker-first stack with real health checks and end-to-end smoke coverage. This plan must build on the bootstrap and persistence work without redefining path rules, storage contracts, or command safety behavior.

## Decision summary

- Build the API on `net/http` and `http.NewServeMux` with method-aware routing; do not introduce a third-party web framework.
- Use a small transport layer that does only routing, request decoding, response encoding, request limits, logging, and panic-safe recovery.
- Keep the JSON envelope minimal and directive-aligned:
  - `response` is always present for non-streaming commands and command-level failures;
  - optional fields such as `truncated` and `metadata` may be added when the directive already allows them;
  - do not expand the contract speculatively before command semantics are stable.
- Choose stable operational endpoints now:
  - `GET /healthz` for liveness;
  - `GET /readyz` for readiness;
  - `POST /v1/filesystem/commands/{command}` for JSON commands;
  - `GET /v1/filesystem/binary` for binary download.
- Implement commands in the order implied by the expectations:
  1. read-only and discovery;
  2. safe non-destructive mutations;
  3. destructive or overwrite-sensitive mutations;
  4. targeted edit and binary streaming.
- Finalize the real `api` service, its healthcheck wiring, and the full `docker compose up --build` acceptance point in this plan.

## Target state

After execution of this plan, the repository should provide:

- a real `cmd/api` binary using `net/http`;
- transport helpers for JSON command requests and responses;
- health and readiness endpoints;
- the complete command surface for:
  - `ls`
  - `read_file`
  - `touch`
  - `rm`
  - `cp`
  - `mv`
  - `mkdir`
  - `tree`
  - `edit_file`
  - `get_file_binary`
  - `write_file`
  - `glob`
  - `grep`
  - `get_file_metadata`
- stable shell-like error mapping without internal identifier leakage;
- end-to-end containerized smoke coverage for the required representative flow;
- a full Compose stack where `api` readiness depends on `migrate`, PostgreSQL, `ltree` availability, and blob storage reachability.

## Step-by-step procedure

1. **Start only after the persistence checkpoint passes**
   - Confirm that Plan 2 has delivered working migrations, path normalization, `ltree` encoding, repository primitives, and blob adapter behavior.
   - Explicitly treat those packages as upstream contracts. Do not reimplement path rules or storage semantics inside handlers.
   - Expected assignment: orchestrator.

2. **Build the transport foundation first**
   - Implement `cmd/api` with a custom `http.Server`, explicit timeouts, and `http.NewServeMux`.
   - Add middleware or wrappers for:
     - structured request logging;
     - request ID propagation if adopted;
     - panic recovery;
     - JSON decode failure handling;
     - request body size limits for command endpoints.
   - Use the Go 1.22+ routing model where helpful, including method-aware patterns and `r.PathValue("command")`.
   - Expected assignment: implementation agent.

3. **Implement health and readiness before business commands**
   - Add `GET /healthz` for process liveness.
   - Add `GET /readyz` that verifies:
     - migrations are applied;
     - PostgreSQL is reachable;
     - `ltree`-dependent persistence is usable;
     - blob storage is reachable.
   - Wire the real `api` container healthcheck in Compose only after these endpoints exist.
   - Expected assignment: implementation agent.

4. **Implement shared command helpers and shell-style error formatting**
   - Create helpers for:
     - command request decoding;
     - mandatory `response` encoding;
     - stable truncation notices;
     - command-level error responses that still return HTTP `200` when the transport itself succeeded.
   - Centralize shell-style wording so all handlers share one formatter instead of building strings independently.
   - Expected assignment: implementation agent.

5. **Implement read-only and discovery commands first**
   - Build handlers for `ls`, `read_file`, `tree`, `glob`, `grep`, and `get_file_metadata`.
   - Verify the directive details exactly:
     - `read_file` uses 1-based inclusive ranges and defaults to the first 1000 lines;
     - truncation notices are stable and machine-detectable;
     - list outputs are newline-separated and stable-sorted;
     - `grep` returns `<absolute-path>:<1-based-line-number>: <line text>`.
   - These handlers should use the repository and shared path packages created in Plan 2 rather than inline logic.
   - Expected assignment: implementation agent.

6. **Implement safe non-destructive mutations next**
   - Add `touch` and `mkdir`.
   - Enforce parent existence and `mkdir -p` semantics exactly as documented.
   - Keep defaults non-destructive and explicit.
   - Expected assignment: implementation agent.

7. **Implement overwrite-sensitive and destructive commands**
   - Add `write_file`, `rm`, `mv`, and `cp`.
   - Preserve repository-layer locking and transaction boundaries from Plan 2.
   - Ensure command defaults remain safe:
     - `overwrite=false` unless explicitly requested;
     - `recursive=false` unless explicitly requested;
     - no implicit directory merges in the first milestone.
   - Verify that move and copy behavior never leak storage keys or internal IDs.
   - Expected assignment: implementation agent.

8. **Implement targeted editing and binary streaming last**
   - Add `edit_file` with `replace_range` and `append`.
   - Make `replace_range` fail closed on zero or multiple matches, with no partial writes.
   - Add `get_file_binary` using the dedicated binary endpoint.
   - Ensure binary failures return JSON command errors rather than partial streams.
   - Expected assignment: implementation agent.

9. **Finalize Compose, smoke tests, and end-to-end verification**
   - Complete the real `api` service in Compose using the Docker assets from Plan 1 and the `migrate` service from Plan 2.
   - Add a smoke test that boots the stack and proves at least this flow:
     - create a directory;
     - write a text file;
     - read it back;
     - list the subtree;
     - rename a node;
     - clean up.
   - Extend smoke coverage to include one targeted edit and one binary retrieval if practical.
   - Expected assignment: implementation agent and orchestrator.

10. **Run the API security checkpoint before declaring the stack ready**
    - Ask `security-review-specialist` to review:
      - request size limits and streaming behavior;
      - panic recovery and error leakage;
      - traversal rejection enforcement at the transport boundary;
      - shell-style error stability without stack traces;
      - overwrite and recursive safety defaults;
      - ambiguity handling in `edit_file`.
    - Fix findings before claiming the final Docker-first acceptance criteria.
    - Expected assignment: `security-review-specialist` plus implementation agent.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Handlers reimplement path normalization instead of calling the shared package | High | Make the path package from Plan 2 the only allowed normalization path and review imports accordingly |
| HTTP status handling drifts from the directive contract | High | Centralize the command response envelope and error mapping before implementing individual handlers |
| Command output formatting becomes unstable across handlers | High | Build one formatter for shell-like output and truncation notices, then reuse it everywhere |
| `edit_file` semantics become partially destructive | High | Implement `replace_range` only after shared write primitives exist and test zero-match and multi-match failures explicitly |
| Readiness reports healthy before migrations or blob storage are actually ready | High | Wire readiness to real dependency checks and keep the Compose healthcheck on `/readyz` |
| Large responses or uploads overwhelm the process | Medium | Add request body limits, streaming discipline, and bounded text output at the transport layer |

## Success criteria

- [ ] The API uses `net/http` and `http.NewServeMux`, with no third-party HTTP framework introduced.
- [ ] `GET /healthz` and `GET /readyz` exist and Compose uses the real readiness signal for the API container.
- [ ] All supported commands are exposed through the documented HTTP contract and always provide `response` where required.
- [ ] Read-only, safe-mutation, destructive, edit, and binary commands are implemented in the dependency order defined by the expectations.
- [ ] Command-level failures produce stable shell-like text without leaking database IDs, storage keys, or stack traces.
- [ ] `docker compose up --build` can boot the full stack with working migrations, API readiness, and blob storage reachability.
- [ ] A containerized smoke test verifies the representative end-to-end command flow required by the directive.
- [ ] A security review has covered the public HTTP surface and command safety behavior before the stack is declared ready.

## Research references

- `substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md`
- `substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md`
- `substrate/expectations/virtual-filesystem/EXP-agent-friendly-virtual-filesystem-command-experience.md`
- `substrate/expectations/virtual-filesystem/EXP-safe-file-content-access-and-editing.md`
- `substrate/analysis/Specifiche dei comandi del filesystem virtuale per agenti.md`
- `substrate/traces/plans/2026-06-09-project-bootstrap-docker-go-foundation.md`
- `substrate/traces/plans/2026-06-09-database-services-and-migrations.md`
- <https://go.dev/blog/routing-enhancements>
- <https://pkg.go.dev/net/http>
- <https://www.postgresql.org/docs/current/ltree.html>
