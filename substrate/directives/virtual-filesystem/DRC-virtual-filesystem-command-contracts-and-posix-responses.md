---
type: api
priority: critical
area: virtual-filesystem
---

# Virtual filesystem command contracts and POSIX-style responses

## Purpose & Context

Define the command surface that agents and internal services use to interact with the virtual filesystem. The contract must preserve the semantics from the analysis document while making them concrete for implementation in Go, including path validation rules, deterministic response formatting, explicit safety checks, and streaming behavior for binary content.

## Actors and Roles

- **Agent callers**: Need deterministic command behavior, readable `response` text, and safety guardrails against ambiguous or destructive edits.
- **Internal workflow services**: Need the same command contract as agents so orchestration logic can rely on identical semantics.
- **Command router**: Receives validated requests, dispatches to the correct handler, and guarantees the presence of `response` in every successful command-level outcome.
- **Binary streaming handler**: Serves binary payload downloads and uploads while preserving the same path validation and error semantics as the JSON command surface.

## Implementation Requirements

### Transport contract

- Expose a JSON command endpoint at `POST /v1/filesystem/commands/{command}` for every command except binary download streaming.
- Expose binary download at `GET /v1/filesystem/binary?path=<absolute-posix-path>`.
- For command-level outcomes such as missing files, existing targets, ambiguous edits, or non-text files, return HTTP `200` with a JSON body that still contains `response`. Reserve HTTP `4xx` and `5xx` for malformed transport requests, authentication problems, or infrastructure failures where the command could not be meaningfully executed.
- The JSON response envelope must always include:
  - `response: string`
- The implementation may add machine-readable fields such as `exit_code`, `truncated`, `metadata`, or `matches`, but `response` remains the canonical field agents are expected to reason over.

### Common request rules

- Every path field must be an absolute normalized POSIX path. Handlers must reject relative paths and unnormalized traversal before command execution.
- Unless otherwise specified, output lists must be newline-separated, UTF-8, and sorted lexicographically by normalized absolute path or entry name. Do not use terminal-width-dependent column formatting.
- Shell-style errors must remain stable across releases. Once wording is chosen for a command family, do not vary it opportunistically.
- No response may expose internal IDs, SQL details, storage bucket names, object keys, or implementation-specific stack traces.

### Command definitions

#### `ls`

- Request body: `{ "path": "/absolute/path" }`
- If the path is a directory, `response` returns one entry name per line, sorted lexicographically.
- If the path is a file, `response` returns only that file name.
- If the path does not exist, return a shell-style message equivalent to `ls: cannot access '<path>': No such file or directory`.

#### `read_file`

- Request body: `{ "path": "/absolute/path", "from": 1, "to": 100 }`
- Line indexes are **1-based and inclusive**.
- When `from` and `to` are omitted, return the first `1000` lines.
- When the returned slice is incomplete, append a final line exactly in the form `[output truncated after N lines]`.
- If only one bound is present, derive the missing bound so the request still describes a closed inclusive range.
- If the file is binary-only or the path is a directory, return a readable error in `response` and do not stream content.

#### `touch`

- Request body: `{ "path": "/absolute/path" }`
- If the file does not exist and the parent directory exists, create an empty text file.
- If the file already exists, update its modification timestamp.
- Do not create missing parent directories implicitly.

#### `rm`

- Request body: `{ "path": "/absolute/path", "recursive": false }`
- Default `recursive` to `false`.
- Deleting a non-empty directory without `recursive=true` must return a shell-style directory-not-empty error.
- Deleting `/` is forbidden.

#### `cp`

- Request body: `{ "source": "/absolute/source", "destination": "/absolute/destination", "recursive": false, "overwrite": false }`
- Default `recursive` to `false` and `overwrite` to `false`.
- File-to-file copy may overwrite only when `overwrite=true` and the destination is a file.
- Directory copy requires `recursive=true`.
- In the first milestone, copying a directory into an existing destination directory is not a merge operation; return an explicit error instead.

#### `mv`

- Request body: `{ "source": "/absolute/source", "destination": "/absolute/destination", "overwrite": false }`
- Default `overwrite` to `false`.
- File rename or move may overwrite only when `overwrite=true` and the destination is a file.
- Moving a directory into its own descendant is forbidden.
- Directory moves must appear atomic to callers.

#### `mkdir`

- Request body: `{ "path": "/absolute/path", "parents": false }`
- Default `parents` to `false`.
- `parents=true` behaves like `mkdir -p` and succeeds silently if the directory already exists.
- `parents=false` returns a file-exists error if the directory already exists.

#### `tree`

- Request body: `{ "path": "/absolute/path", "max_depth": 8, "max_nodes": 2000 }`
- Render an ASCII tree with stable ordering.
- If output is truncated by depth or node limits, append `[tree output truncated]` as the final line.

#### `edit_file`

- Request body always includes `path` and `mode`.
- Supported modes in the first milestone:
  - `replace_range`
  - `append`
- `replace_range` request body adds:
  - `old_text_value`
  - `new_text_value`
- `replace_range` is case-sensitive, matches exact text, and must apply the change only when exactly one occurrence exists.
- If zero matches exist, return `edit_file: pattern not found in '<path>'`.
- If more than one match exists, return `edit_file: pattern is ambiguous (N matches) in '<path>'; no changes applied`.
- `append` request body adds:
  - `new_text_value`
- `append` writes the provided text exactly as supplied. Do not auto-insert a newline.

#### `get_file_binary`

- Binary downloads use the dedicated streaming endpoint.
- On success, return the binary stream with content headers and the normalized file name when available.
- On command-level failure, return JSON with `response` instead of a partial binary stream.

#### `write_file`

- Request body: `{ "path": "/absolute/path", "content_text": "...", "content_binary": "...", "overwrite": false }`
- Require at least one of `content_text` or `content_binary`.
- Default `overwrite` to `false`.
- If the file exists and `overwrite=false`, return a deterministic shell-style error.
- If both text and binary content are provided, persist both under the same file node.

#### `glob`

- Request body: `{ "pattern": "/absolute/**/*.md", "limit": 1000 }`
- Patterns must be written against absolute paths.
- Support `*`, `?`, and `**` semantics.
- `response` returns one matched absolute path per line, sorted lexicographically.
- If the result set exceeds the enforced limit, append a final truncation notice.

#### `grep`

- Request body: `{ "pattern": "text or regex", "path": "/absolute/path", "regex": false, "ignore_case": false, "include_glob": "*.md", "limit": 200 }`
- Search only text files under the provided subtree path.
- Return results in the form `<absolute-path>:<1-based-line-number>: <line text>`.
- Limit applies to matched lines, not files. If truncated, append a final truncation notice.

#### `get_file_metadata`

- Request body: `{ "path": "/absolute/path" }`
- `response` must resemble a compact `stat` or `ls -l` style summary.
- The implementation may include an additional structured `metadata` object, but `response` remains authoritative for agent reasoning.

### Safety and formatting rules

- Default to non-destructive behavior. Overwrite and recursive semantics must be explicit flags, not silent defaults.
- For read operations with bounded output, truncation notices must be consistent and machine-detectable.
- For edit operations, no partial mutation is allowed when the match set is zero or greater than one.
- For list operations, stable sorting is mandatory so repeated calls on unchanged data produce identical text output.

## Inputs & Outputs

- **Inputs**:
  - command name in the endpoint path;
  - JSON body containing absolute path fields and command-specific options;
  - query parameter `path` for binary download.
- **Outputs**:
  - JSON body with mandatory `response` for every non-streaming command and every command-level failure;
  - binary HTTP stream for successful `get_file_binary` responses;
  - optional structured companion fields for machine consumers.

## Edge / Failure Cases

- A command that receives a relative path, traversal segment, or malformed payload must fail before repository access.
- `read_file`, `edit_file`, and `grep` against binary-only files must return readable command errors instead of empty success.
- `edit_file` with multiple matches must leave the file unchanged.
- `cp` and `mv` into incompatible existing targets must fail explicitly rather than attempting silent merges.
- `tree`, `glob`, `grep`, and `read_file` must signal truncation clearly whenever configured limits are hit.

## Acceptance Criteria

- [ ] Every supported command accepts only absolute POSIX paths and returns a JSON body containing `response`, except successful binary stream downloads.
- [ ] `read_file` uses 1-based inclusive ranges, defaults to the first 1000 lines, and emits a stable truncation notice when output is incomplete.
- [ ] `edit_file` applies `replace_range` only when exactly one exact match exists and otherwise leaves the file unchanged.
- [ ] `cp`, `mv`, `rm`, and `mkdir` default to safe non-destructive behavior unless explicit flags request overwrite, recursion, or parent creation.
- [ ] `ls`, `tree`, `glob`, and `grep` produce stable deterministic textual output suitable for LLM consumption.
- [ ] No command response exposes database IDs, storage bucket names, object keys, or implementation stack traces.

## Constraints / Non-goals

- Do not execute shell commands on behalf of callers.
- Do not return host filesystem paths, database table names, or storage backend internals.
- Do not implement implicit directory merge behavior in the first milestone.
- Do not use terminal-width-dependent formatting that changes output from one environment to another.


## Structured managed integration exception

The authenticated `/v1/managed/{namespace}/{workspace_id}` service API described
in `docs/managed-api.md` exposes a separately generated opaque service handle,
never a SQL node ID. Its JSON revision/CAS/receipt/lease contracts are independent
from legacy shell responses. Managed roots are inaccessible through legacy
commands, including recursive parents and conversion/archive side effects;
non-managed shell behavior is unchanged. Markdown still resides only in the
existing FFS PostgreSQL nodes. This exception does not expose database internals,
blob keys, or an alternative document store.
