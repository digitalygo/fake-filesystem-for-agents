# Virtual filesystem API reference

Base URL: `http://127.0.0.1:8080` (local compose stack).

Machine-readable contract: [docs/openapi.yml](openapi.yml).

## Transport model

The API exposes two operational endpoints and one command-routing endpoint plus a dedicated binary download endpoint:

- `GET /healthz`: liveness
- `GET /readyz`: readiness (checks PostgreSQL, ltree persistence, S3 blob storage, and the optional converter sidecar when configured)
- `POST /v1/filesystem/commands/{command}`: all filesystem operations
- `GET /v1/filesystem/binary?path=<path>`: binary file download
- `POST /v1/filesystem/archive/jobs/upload-extract`: upload and extract a zip archive (disabled by default)
- `GET /v1/filesystem/archive/jobs/{job_id}`: poll an async archive job (disabled by default)

### Request format

All command endpoints accept JSON request bodies with `Content-Type: application/json`. Path fields must be absolute POSIX paths (start with `/`, no `..` or `.` segments).

Body size limit: **10 MiB**. Larger requests are rejected with HTTP 400.

### Response envelope

Every non-streaming response is JSON with this structure:

```json
{
  "response": "<command output text>",
  "truncated": true
}
```

| Field | Type | Description |
|-------|------|-------------|
| `response` | string | Always present. Contains command output or error text. |
| `truncated` | boolean | Present when output was cut short by limits. Omitted when `false`. |
| `mutation` | object | Present only on committed success for `write_file` and `rm_file`. Absent on command errors and on HTTP 500. See the mutation contract below. |

### HTTP status codes

| Status | Meaning |
|--------|---------|
| `200` | Command executed. Check `response` for success vs. command-level errors. |
| `400` | Malformed transport (missing command, invalid JSON, invalid path). |
| `500` | Infrastructure failure (db down, blob storage unreachable). |

Key rule: **command-level errors return HTTP 200** with an error string in `response`. For example, reading a nonexistent file returns 200 with `{"response":"read_file: /no/such/file: No such file or directory"}`. Reserve `4xx`/`5xx` checks for transport or infrastructure failures.

### No authentication

The API has no built-in auth. Secure it at the network or reverse-proxy layer in production.

---

## Operational endpoints

### `GET /healthz`

Liveness check. Returns 200 if the process is running.

```bash
curl http://localhost:8080/healthz
# {"status":"ok"}
```

### `GET /readyz`

Readiness check. Runs dependency probes concurrently under one shared timeout derived from the request context and `READINESS_TIMEOUT` (defaults to `15s` when absent or empty; when non-empty, it must be a strictly positive Go duration or startup fails with `invalid config: READINESS_TIMEOUT: must be a positive Go duration`).

```bash
curl http://localhost:8080/readyz
# {"status":"ready"}
```

Probe execution rules:

- PostgreSQL (`Ping` then `Root`), S3 blob storage (`Ping`), and the optional converter sidecar (`Ping`, only when `CONVERTER_URL` is configured) run concurrently.
- A failure in one dependency check does not cancel sibling checks.
- The ltree `Root` query runs only after PostgreSQL `Ping` succeeds and only while the shared context still has remaining budget. If `Ping` fails or the context is already exhausted, `Root` is skipped.
- The S3 `Ping` probe checks object-level write and delete operations under `<S3_KEY_PREFIX>` by writing and deleting a zero-byte, non-addressable object at `<S3_KEY_PREFIX>/ping/<random-hex>` with a single SDK attempt (`RetryMaxAttempts = 1`) per `PutObject` and `DeleteObject` call, without bucket-level S3 requests. Cleanup runs best effort within the same shared budget (never `context.Background()`), so a temporary probe object may remain under `<S3_KEY_PREFIX>/ping/` if the deadline expires after the write succeeds.

On failure, `/readyz` returns HTTP `503` with the unchanged envelope (`status` and `errors`) and fixed, sanitized diagnostic strings. Raw SDK, SQL, transport, bucket, prefix, key, or credential details are never echoed:

```json
{
  "status": "not ready",
  "errors": ["postgres unreachable", "blob storage access denied"]
}
```

| Diagnostic string | Condition |
|-------------------|-----------|
| `postgres unreachable` | Database `Ping` failed before context expiry. |
| `ltree persistence not ready` | Database `Ping` succeeded, but `Root` failed before context expiry or returned `nil`. |
| `blob storage access denied` | S3 probe `PutObject` or `DeleteObject` returned HTTP `401` or `403`. |
| `blob storage unreachable` | S3 probe failed with `ErrUnavailable` (HTTP `408`, `429`, `5xx`, service throttling, or non-timeout transport error), `ErrNotFound` (such as HTTP `404` for a missing bucket, kept generic), or another non-context error. |
| `blob storage probe cleanup failed` | S3 probe `PutObject` succeeded, but `DeleteObject` failed and that result was collected before the response was written. Emitted alongside the classified cause (`blob storage access denied` or `blob storage unreachable`) or the shared timeout/cancellation marker when observed before response emission; if the shared readiness deadline expires before `DeleteObject` returns, `/readyz` may return the aggregate timeout or cancellation marker without this cleanup-specific marker. |
| `converter unreachable` | Configured converter sidecar `Ping` failed before context expiry. |
| `readiness check timed out` | The shared readiness deadline expired, or a dependency check or network operation timed out. Genuine failures observed before the deadline are preserved, and checks that ran out of budget are not falsely reported as unreachable dependencies. |
| `readiness check canceled` | The request context was canceled before all checks completed. |

See [docs/readiness-release.md](readiness-release.md) for healthcheck timeout alignment and release verification steps.

---

## Command endpoint

`POST /v1/filesystem/commands/{command}`

All commands share the same request body schema. Only the fields relevant to each command are consumed; unknown fields are ignored. Path fields are validated at the transport layer before service dispatch.

### Common request fields

| Field | Type | Used by |
|-------|------|---------|
| `path` | string | `ls`, `read_file`, `touch`, `rm`, `rm_file`, `mkdir`, `tree`, `edit_file`, `write_file`, `get_file_metadata`, `grep` |
| `source` | string | `cp`, `mv`, `convert_file`, `create_zip`, `extract_zip` |
| `destination` | string | `cp`, `mv`, `convert_file`, `create_zip`, `extract_zip` |
| `from` | int | `read_file` |
| `to` | int | `read_file` |
| `recursive` | bool | `rm`, `cp` |
| `overwrite` | bool | `cp`, `mv`, `write_file`, `convert_file` |
| `parents` | bool | `mkdir` |
| `max_depth` | int | `tree` |
| `max_nodes` | int | `tree` |
| `mode` | string | `edit_file` |
| `old_text_value` | string | `edit_file` (`replace_range` mode) |
| `new_text_value` | string | `edit_file` (both modes) |
| `content_text` | string | `write_file` |
| `content_binary` | string | `write_file` (base64-encoded) |
| `pattern` | string | `glob`, `grep` |
| `regex` | bool | `grep` |
| `ignore_case` | bool | `grep` |
| `include_glob` | string | `grep` |
| `template_path` | string | `convert_file` |
| `video_codec` | string | `convert_file` |
| `audio_codec` | string | `convert_file` |
| `video_bitrate` | string | `convert_file` |
| `audio_bitrate` | string | `convert_file` |
| `width` | int | `convert_file` |
| `height` | int | `convert_file` |
| `frame_rate` | int | `convert_file` |
| `sample_rate` | int | `convert_file` |
| `channels` | int | `convert_file` |
| `preset` | string | `convert_file` |
| `crf` | int | `convert_file` |
| `start_time` | string | `convert_file` |
| `duration` | string | `convert_file` |
| `limit` | int | `glob`, `grep` |

---

## Path rules

- **Absolute paths only.** Paths must start with `/`. Relative paths like `file.txt` are rejected with HTTP 400.
- **No traversal or dot segments.** `/../`, `/./`, and trailing `/..` or `/.` are rejected.
- **Canonicalization.** Repeated slashes are collapsed; trailing slashes are stripped (except root `/`).
- **Root is special.** Commands that would mutate `/` (rm, touch, mv, write_file) return command errors.

---

## Server caps (enforced limits)

Some commands accept caller-controlled limits. The server enforces caps to prevent scans from consuming excessive resources:

| Parameter | Command | Effective cap | Notes |
|-----------|---------|---------------|-------|
| `max_depth` | `tree` | 8 | |
| `max_nodes` | `tree` | 2000 | |
| `limit` | `glob` | 200 | `glob` and `grep` share one `limit` field; `applyServerCaps` runs both checks sequentially, so the `grep` cap (200) is the final value even for `glob` calls. |
| `limit` | `grep` | 200 | |

Values set to 0, negative, or exceeding the cap are silently clamped to the cap.

---

## Commands

### `ls`

List directory contents or return the file name for a single file.

```bash
# List root
curl -s -X POST http://localhost:8080/v1/filesystem/commands/ls \
  -H 'Content-Type: application/json' \
  -d '{"path":"/"}'

# List a specific directory
curl -s -X POST http://localhost:8080/v1/filesystem/commands/ls \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects"}'
```

| Field | Required | Description |
|-------|----------|-------------|
| `path` | Yes | Absolute path to a directory or file |

Response:

- Directory: one entry name per line, sorted alphabetically. Empty directory returns `""`.
- File: the file name on a single line.
- Not found: `ls: cannot access '<path>': No such file or directory`.

---

### `read_file`

Read a text file with optional line range. Line numbers are 1-based and inclusive.

```bash
# Read first 1000 lines (default)
curl -s -X POST http://localhost:8080/v1/filesystem/commands/read_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/hello.txt"}'

# Read lines 10 through 25
curl -s -X POST http://localhost:8080/v1/filesystem/commands/read_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/hello.txt","from":10,"to":25}'

# Read from line 5 to end
curl -s -X POST http://localhost:8080/v1/filesystem/commands/read_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/hello.txt","from":5}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `path` | Yes | — | Absolute path to a text file |
| `from` | No | 1 | Start line (1-based, inclusive) |
| `to` | No | 1000 | End line (1-based, inclusive) |

Behavior:

- Both omitted: reads first 1000 lines.
- Only `from`: reads from that line to end of file.
- Only `to`: reads from line 1 to that line.
- If the file exceeds the range, `"truncated": true` is set and the output ends with `[output truncated after N lines]`.
- Directory or binary file: returns error in `response`.
- `from > to`: returns error.

---

### `touch`

Create an empty file or update an existing file's modification timestamp. Does not create parent directories.

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/touch \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/newfile.txt"}'
```

| Field | Required | Description |
|-------|----------|-------------|
| `path` | Yes | Absolute path to create or update |

Response: empty string on success. Root path returns error.

---

### `rm`

Remove a file or directory.

```bash
# Remove a file
curl -s -X POST http://localhost:8080/v1/filesystem/commands/rm \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/old.txt"}'

# Remove a directory and its contents
curl -s -X POST http://localhost:8080/v1/filesystem/commands/rm \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/old-dir","recursive":true}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `path` | Yes | — | Absolute path to remove |
| `recursive` | No | `false` | Required to remove non-empty directories |

Behavior:

- Non-empty directory without `recursive: true`: `rm: cannot remove '<path>': Directory not empty`.
- Root `/`: always rejected.
- Not found: error in `response`.
- Legacy `rm` is unchanged by `rm_file`. It can still remove an empty directory and, with `recursive: true`, a non-empty directory.

---

### `rm_file`

Remove exactly one ordinary file. This is the file-only delete operation for consumers that need a committed delete receipt with stable file identity.

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/rm_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/old.txt"}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `path` | Yes | — | Absolute path to the file to remove |

Behavior:

- Takes `path` only. There is no `recursive` or `overwrite` field for this command.
- Succeeds only when the target is an existing ordinary file. The storage delete checks the canonical path and the file kind in one operation and returns the deleted row identity.
- Empty directory, non-empty directory, missing path, root `/`, and managed namespace targets return a command error in `response` with no `mutation` field. Directories and their descendants are never removed by this command.
- On success the response carries a `mutation` with `kind: "deleted"` and the same `file_id` the file had before deletion.
- Do not send `rm_file` to an older server and fall back to `rm`. An older server rejects the command with HTTP 400 `unknown command: rm_file` and removes nothing. Treat that as a capability error.

---

### `cp`

Copy a file or directory.

```bash
# Copy a file
curl -s -X POST http://localhost:8080/v1/filesystem/commands/cp \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects/a.txt","destination":"/backups/a.txt"}'

# Copy a directory recursively
curl -s -X POST http://localhost:8080/v1/filesystem/commands/cp \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects","destination":"/projects-copy","recursive":true}'

# Overwrite an existing file
curl -s -X POST http://localhost:8080/v1/filesystem/commands/cp \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects/a.txt","destination":"/backups/a.txt","overwrite":true}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `source` | Yes | — | Absolute path to copy from |
| `destination` | Yes | — | Absolute path to copy to |
| `recursive` | No | `false` | Required to copy directories |
| `overwrite` | No | `false` | Required to overwrite an existing destination |

Quirks:

- Copying a directory into an existing directory returns an error (no merge).
- Copying a file over a directory or vice versa returns an error even with `overwrite: true`.
- Copying a directory requires `recursive: true`.
- Copy operations use database transactions with lock scoping for safety.

---

### `mv`

Move or rename a file or directory.

```bash
# Rename
curl -s -X POST http://localhost:8080/v1/filesystem/commands/mv \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects/old.txt","destination":"/projects/new.txt"}'

# Move and overwrite
curl -s -X POST http://localhost:8080/v1/filesystem/commands/mv \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects/a.txt","destination":"/archive/a.txt","overwrite":true}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `source` | Yes | — | Absolute path to move |
| `destination` | Yes | — | Absolute destination path |
| `overwrite` | No | `false` | Required to overwrite an existing destination |

Behavior:

- Moving a directory into its own descendant is forbidden.
- File over directory (or directory over file) errors even with overwrite.
- Overwrite deletes the destination and renames the source in one transaction.

---

### `mkdir`

Create a directory.

```bash
# Create a single directory
curl -s -X POST http://localhost:8080/v1/filesystem/commands/mkdir \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/new-dir"}'

# Create nested directories (like mkdir -p)
curl -s -X POST http://localhost:8080/v1/filesystem/commands/mkdir \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/a/b/c","parents":true}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `path` | Yes | — | Absolute path to create |
| `parents` | No | `false` | Create intermediate directories |

Behavior:

- `parents: true` succeeds silently if the directory already exists (`mkdir -p` semantics).
- `parents: false` with an existing path returns `mkdir: cannot create directory '<path>': File exists`.
- Missing parent without `parents: true` returns an error.
- Creating `/` returns an error.

---

### `tree`

Render an ASCII tree of a directory structure.

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/tree \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects"}'
```

| Field | Required | Default | Server cap | Description |
|-------|----------|---------|------------|-------------|
| `path` | Yes | — | — | Root of the tree |
| `max_depth` | No | 8 | 8 | Maximum nesting depth |
| `max_nodes` | No | 2000 | 2000 | Maximum nodes to render |

Response example:

```text
/projects
├── project-a/
│   ├── README.md
│   └── src/
│       └── main.go
└── project-b/
    └── notes.txt
```

If truncated by depth or node count: `[tree output truncated]` appended, with `"truncated": true`. When the path is a file, returns just the file name. Directories get a trailing `/` in the tree.

---

### `edit_file`

Edit a text file in-place using `replace_range` or `append` mode.

```bash
# Append text
curl -s -X POST http://localhost:8080/v1/filesystem/commands/edit_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/file.txt","mode":"append","new_text_value":"additional content\n"}'

# Replace an exact match
curl -s -X POST http://localhost:8080/v1/filesystem/commands/edit_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/file.txt","mode":"replace_range","old_text_value":"old text","new_text_value":"new text"}'
```

| Field | Required | Mode | Description |
|-------|----------|------|-------------|
| `path` | Yes | Both | Absolute path to a text file |
| `mode` | Yes | Both | `"replace_range"` or `"append"` |
| `old_text_value` | Yes | `replace_range` | Exact text to find and replace |
| `new_text_value` | Yes | Both | Text to insert or replace with |

Safety rules:

- `replace_range` is case-sensitive and requires **exactly one** match in the file.
- Zero matches: `edit_file: pattern not found in '<path>'`.
- Multiple matches: `edit_file: pattern is ambiguous (N matches) in '<path>'; no changes applied`. The file is left unchanged.
- Directory or binary file: returns error.
- `append` writes the text exactly as supplied; no automatic newline is added.

---

### `write_file`

Create or overwrite a file with text or binary content.

```bash
# Create a text file
curl -s -X POST http://localhost:8080/v1/filesystem/commands/write_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/file.txt","content_text":"file content\n"}'

# Overwrite an existing file
curl -s -X POST http://localhost:8080/v1/filesystem/commands/write_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/file.txt","content_text":"new content\n","overwrite":true}'

# Write binary content (base64-encoded)
curl -s -X POST http://localhost:8080/v1/filesystem/commands/write_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/image.png","content_binary":"iVBORw0KGgoAAAA...","overwrite":true}'
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `path` | Yes | — | Absolute path for the new file |
| `content_text` | No | — | UTF-8 text content |
| `content_binary` | No | — | Base64-encoded binary content |
| `overwrite` | No | `false` | Required to overwrite an existing file |

Behavior:

- At least one of `content_text` or `content_binary` is required.
- Existing file without `overwrite: true`: `write_file: cannot create '<path>': File exists`.
- Existing directory: `write_file: '<path>': Is a directory`.
- Missing parent directory: error.
- Root path: error.
- If both text and binary are provided, both are persisted.
- If binary storage copies the upload but fails to remove the temporary object, the write does not commit. The API returns HTTP 500 with `{"response":"internal server error"}` and no `mutation`. After database rollback, the server makes a bounded, best-effort attempt to remove only that upload's temporary object. If cleanup still fails, the temporary object may remain. The server does not delete the final blob, which may already back other committed files.
- On committed success the response carries a `mutation` with `kind: "created"` or `kind: "updated"`. The kind is derived inside the write transaction from the state locked on the target path (and, on creation, a shared row lock on the immediate parent directory), not from a pre-write lookup. A no-clobber refusal, a directory target, a missing parent, and a managed denial return no `mutation` field.

---

### File mutation contract

`write_file` and `rm_file` return an additive `mutation` object on committed success:

```json
{
  "response": "",
  "mutation": {
    "kind": "created",
    "path": "/projects/file.txt",
    "file_id": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
  }
}
```

| Field | Type | Description |
|-------|------|-------------|
| `kind` | string | One of `created`, `updated`, `deleted`. `created` and `updated` come from `write_file`; `deleted` comes from `rm_file`. |
| `path` | string | The normalized authorized absolute virtual path that committed. |
| `file_id` | string | Opaque file incarnation token. It is stable across updates and across the delete of the same incarnation. Delete followed by recreate at the same path produces a new `file_id`. It never contains the raw node UUID, a storage bucket name, or an object key. |

Rules for consumers:

- Read `mutation` only from the response of the invoking call. There is no event broker, global feed, subscription, or durable outbox. Nothing is published to a consumer that did not make the call.
- `mutation` is present only when the command committed on a mutation-aware server. A non-empty `response` and any HTTP 500 response carry no mutation and must not be treated as success.
- An older pre-event server can return HTTP 200 on `write_file` with `response: ""` and no `mutation` field (`mutation` absent). When `mutation` is absent on an apparently empty 200 response, reconcile the path state before acting and do not claim a success notification.
- If a write returns HTTP 500 or the response is lost (network timeout or transport failure), the outcome is ambiguous. The server may leave an unreferenced content-addressed final blob object in storage after a post-upload commit failure; that unreferenced key is expected and safe. The caller must not claim success and should reconcile with a read before retrying. There is no receipt replay or idempotency key for ordinary commands.
- Managed namespace paths stay denied for these commands. The managed wiki API is a separate contract and is not affected.

---

### `glob`

Find files matching an absolute glob pattern. Supports `*`, `?`, and `**`.

```bash
# Find all .md files under /projects
curl -s -X POST http://localhost:8080/v1/filesystem/commands/glob \
  -H 'Content-Type: application/json' \
  -d '{"pattern":"/projects/**/*.md"}'

# With limit
curl -s -X POST http://localhost:8080/v1/filesystem/commands/glob \
  -H 'Content-Type: application/json' \
  -d '{"pattern":"/projects/*.txt","limit":50}'
```

| Field | Required | Default | Server cap | Description |
|-------|----------|---------|------------|-------------|
| `pattern` | Yes | — | — | Absolute glob pattern |
| `limit` | No | 1000 | 200 | Max matches to return (see Server caps above for why the effective cap is 200) |

Response: one matched absolute path per line, sorted lexicographically. Truncation note appended when limit exceeded.

Pattern root extraction: the longest prefix without `*`, `?`, or `**` is used to scope the scan. Files outside the pattern root are not scanned.

---

### `grep`

Search for a pattern in text files under a directory tree.

```bash
# Plain text search
curl -s -X POST http://localhost:8080/v1/filesystem/commands/grep \
  -H 'Content-Type: application/json' \
  -d '{"pattern":"TODO","path":"/projects"}'

# Regex search, case-insensitive
curl -s -X POST http://localhost:8080/v1/filesystem/commands/grep \
  -H 'Content-Type: application/json' \
  -d '{"pattern":"todo|fixme","path":"/projects","regex":true,"ignore_case":true}'

# Search only .go files
curl -s -X POST http://localhost:8080/v1/filesystem/commands/grep \
  -H 'Content-Type: application/json' \
  -d '{"pattern":"func main","path":"/src","include_glob":"*.go","limit":10}'
```

| Field | Required | Default | Server cap | Description |
|-------|----------|---------|------------|-------------|
| `pattern` | Yes | — | — | Text or regex to search for |
| `path` | Yes | — | — | Directory or file to search under |
| `regex` | No | `false` | — | Interpret pattern as a regex |
| `ignore_case` | No | `false` | — | Case-insensitive matching |
| `include_glob` | No | — | — | Filter files by glob pattern |
| `limit` | No | 200 | 200 | Max matched lines to return |

Response format: `<absolute-path>:<1-based-line-number>: <line text>`, one per line. Truncated when limit exceeded: `[output truncated after N matches]` appended.

Only text files are searched. Binary files are skipped. Directories are scanned recursively. The server scans up to 200 descendants regardless of the caller's limit.

---

### `get_file_metadata`

Retrieve file or directory metadata.

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/get_file_metadata \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/hello.txt"}'
```

| Field | Required | Description |
|-------|----------|-------------|
| `path` | Yes | Absolute path |

Response format:

```text
  File: /projects/hello.txt
  Size: 12        Type: file
  MIME: text/plain
  Created: 2026-06-10 10:30:00
  Modified: 2026-06-10 10:30:00
```

The `MIME:` line is always present. Directories show `Type: directory` with an empty MIME value. The `Blob: yes` line appears only when the file has an associated blob in blob storage.

---

---

### `convert_file`

Convert a file from one format to another using pandoc, typst, or ffmpeg. The converter sidecar must be running and reachable.

#### Document conversion

```bash
# Markdown to PDF
curl -s -X POST http://localhost:8080/v1/filesystem/commands/convert_file \
  -H 'Content-Type: application/json' \
  -d '{"source":"/docs/report.md","destination":"/docs/report.pdf"}'

# With a template (docx target uses --reference-doc; other targets use --template)
curl -s -X POST http://localhost:8080/v1/filesystem/commands/convert_file \
  -H 'Content-Type: application/json' \
  -d '{"source":"/docs/notes.md","destination":"/docs/notes.docx","template_path":"/templates/corp-style.docx"}'

# With overwrite
curl -s -X POST http://localhost:8080/v1/filesystem/commands/convert_file \
  -H 'Content-Type: application/json' \
  -d '{"source":"/docs/report.md","destination":"/docs/report.pdf","overwrite":true}'
```

#### Media conversion

```bash
# Convert video with encoding params
curl -s -X POST http://localhost:8080/v1/filesystem/commands/convert_file \
  -H 'Content-Type: application/json' \
  -d '{"source":"/media/clip.mov","destination":"/media/clip.mp4","video_codec":"libx264","video_bitrate":"2M","audio_codec":"aac"}'

# Resize an image
curl -s -X POST http://localhost:8080/v1/filesystem/commands/convert_file \
  -H 'Content-Type: application/json' \
  -d '{"source":"/media/logo.png","destination":"/media/logo.webp","width":800,"height":600}'
```

#### Parameters

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `source` | Yes | — | Absolute path to the source file |
| `destination` | Yes | — | Absolute path for the output file |
| `overwrite` | No | `false` | Overwrite an existing destination file |
| `template_path` | No | — | Absolute path to a template file for document conversions |
| `video_codec` | No | — | Video codec for ffmpeg (`-c:v`) |
| `audio_codec` | No | — | Audio codec for ffmpeg (`-c:a`) |
| `video_bitrate` | No | — | Video bitrate for ffmpeg (`-b:v`) |
| `audio_bitrate` | No | — | Audio bitrate for ffmpeg (`-b:a`) |
| `width` | No | — | Output width in pixels (requires `height`) |
| `height` | No | — | Output height in pixels (requires `width`) |
| `frame_rate` | No | — | Output frame rate for ffmpeg (`-r`) |
| `sample_rate` | No | — | Audio sample rate for ffmpeg (`-ar`) |
| `channels` | No | — | Audio channels for ffmpeg (`-ac`) |
| `preset` | No | — | Encoding preset for ffmpeg (`-preset`) |
| `crf` | No | — | Constant rate factor for ffmpeg (`-crf`) |
| `start_time` | No | — | Start time offset for ffmpeg (`-ss`) |
| `duration` | No | — | Duration limit for ffmpeg (`-t`) |

#### Supported document source formats

`md`, `markdown`, `docx`, `odt`, `txt`, `rtf`, `html`, `htm`, `csv`, `tsv`, `xlsx`

#### Supported document target formats

`md`, `markdown`, `docx`, `odt`, `txt`, `rtf`, `html`, `htm`, `pdf`

#### Explicit limitations

- **PDF input is not supported.** Converting from PDF to another format returns an error.
- **xlsx, csv, and tsv are not valid document targets.** These formats are source-only for documents.
- **Support is pair-based, not all-to-all.** Each source-target pair is individually validated.
- **Media support is by common extension allowlist**, not arbitrary ffmpeg passthrough. Supported media extensions: `mp4`, `webm`, `mkv`, `mov`, `avi`, `mp3`, `wav`, `flac`, `ogg`, `aac`, `wma`, `m4a`, `opus`, `gif`, `png`, `jpg`, `jpeg`, `webp`, `bmp`, `tiff`, `svg`.

#### Template behavior

- When the target format is `docx` or `odt`, the template is passed as `--reference-doc` to pandoc.
- For all other document target formats, the template is passed as `--template` (when pandoc supports it).
- PDF targets use typst as the PDF engine (`--pdf-engine typst`).
- Templates are optional. When omitted, pandoc uses its built-in defaults.

#### Output persistence

- **Text output** (md, markdown, txt, html, htm, csv, tsv): stored as `ContentText`. Readable through `read_file`.
- **Binary output** (pdf, docx, odt, rtf, all media): stored in blob storage. Download through `GET /v1/filesystem/binary`.

#### Errors

- Conversion validation failures return HTTP 200 with error text in `response` (e.g., unsupported format pair, PDF input, missing converter).
- Infrastructure failures (converter unreachable, db errors) return HTTP 500.
- Source or destination not found, directory instead of file, overwrite conflict: HTTP 200 with command-style error.
- `template_path` not found or is a directory: HTTP 200 with command-style error.

---

## Binary download

`GET /v1/filesystem/binary?path=<absolute-path>`

Download a file's raw bytes. Suitable for both binary files (images, PDFs) and text files.

```bash
curl -o output.png http://localhost:8080/v1/filesystem/binary?path=/projects/image.png
```

| Parameter | Required | Description |
|-----------|----------|-------------|
| `path` | Yes | Absolute path to the file to download |

Response:

- **Success (200):** Raw binary stream with appropriate `Content-Type`, `Content-Disposition` (with filename), and `Content-Length` headers.
- **Command error (200):** JSON body with `response` containing the error (e.g., file not found, is a directory).
- **Infrastructure error (500):** JSON body with `"response":"internal server error"`.

Text files fall back to streaming the text content with `Content-Type: text/plain`. Binary files with a blob storage backend stream from SeaweedFS.

---

## Archive jobs (disabled by default)

The archive job subsystem is off unless `ARCHIVE_JOBS_ENABLED=true` is set at startup. When disabled, `create_zip` and `extract_zip` commands return `"archive jobs are not enabled"` and the archive-specific routes return 404.

### Feature flag

Set `ARCHIVE_JOBS_ENABLED=true` in the environment or compose file. Default is `false`.

### Async model

`create_zip` and `extract_zip` return immediate acknowledgements with a `job_id` and `status: "pending"`. A background worker in the API process picks up jobs and executes them.

`upload-extract` follows an extended lifecycle: the endpoint returns `status: "received"` as soon as the multipart upload is accepted. Background staging moves the job to `pending` before the worker picks it up. The full lifecycle is: `received` → `pending` → `running` → `succeeded|failed`.

Poll `GET /v1/filesystem/archive/jobs/{job_id}` to check completion for any archive job type.

### Archive commands

#### `create_zip`

Create a zip archive from a VFS file or directory. The zip is stored in the VFS and can be downloaded via the binary endpoint.

| Field | Required | Description |
|-------|----------|-------------|
| `source` | Yes | Absolute path to source file or directory |
| `destination` | Yes | Absolute path for the output `.zip` file (must end in `.zip`) |

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/create_zip \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects","destination":"/backups/projects.zip"}'

# Response: {"response":"job enqueued","job_id":"abc-123","status":"pending"}
```

#### `extract_zip`

Extract a zip file stored in the VFS into a destination directory.

| Field | Required | Description |
|-------|----------|-------------|
| `source` | Yes | Absolute path to the `.zip` file in the VFS |
| `destination` | Yes | Absolute path to the extraction destination directory |

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/extract_zip \
  -H 'Content-Type: application/json' \
  -d '{"source":"/backups/projects.zip","destination":"/restored"}'

# Response: {"response":"job enqueued","job_id":"def-456","status":"pending"}
```

### Endpoints

#### Text ingestion during extraction

Archive extraction (`extract_zip` and `upload-extract`) now ingests text for supported document formats. The converter sidecar extracts searchable text stored in the `ContentText` database column, while the original binary bytes remain in blob storage. This means `read_file` and `grep` can operate on extracted text, and `GET /v1/filesystem/binary` returns the original bytes.

**Blob + extracted-text formats:** `pdf`, `docx`, `odt`, `rtf`, `xlsx` — original bytes preserved in blob storage, extracted text in `ContentText`. Text extraction degrades gracefully: if the converter is unavailable or extraction fails, the blob is still stored but `ContentText` stays empty (file remains downloadable). PDFs must already include a text layer; OCR is not supported in this pass.

**Direct text/light-path formats:** `html`, `htm`, `csv`, `tsv`, `md`, `markdown`, `txt` — stored directly as `ContentText` when the content is valid UTF-8, with no blob reference.

All other file types (images, media, unknown binaries) follow the existing binary-only blob path with no extracted text.

#### `POST /v1/filesystem/archive/jobs/upload-extract`

Upload a `.zip` file via multipart form and extract it into the VFS asynchronously. Accepts exactly one file in the `file` field plus a `destination` form field. Body limit: 600 MiB.

The endpoint acknowledges immediately with `status: "received"` (HTTP 202) after accepting the upload. Background staging moves the job to `pending`, then the worker executes it. Poll for completion as usual.

```bash
curl -X POST http://localhost:8080/v1/filesystem/archive/jobs/upload-extract \
  -F "file=@archive.zip" \
  -F "destination=/data/imported"

# Response (202): {"response":"job enqueued","job_id":"ghi-789","status":"received"}
```

##### Postman: upload and extract a zip archive

1. Set the method to `POST` and the URL to `http://127.0.0.1:8080/v1/filesystem/archive/jobs/upload-extract`.
2. Under **Body**, select **form-data**.
3. Add a `file` field:
   - Change the field type dropdown from **Text** to **File**.
   - Click **Select Files** and pick the `.zip` archive to upload.
4. Add a `destination` field (type **Text**) with the absolute VFS path, e.g. `/data/imported`.
5. Click **Send**.

Response (202):

```json
{"response":"job enqueued","job_id":"<uuid>","status":"received"}
```

Poll `GET /v1/filesystem/archive/jobs/{job_id}` until `status` is `succeeded` or `failed`. The job transitions through `received` → `pending` → `running` → terminal state.

**Prerequisites**: `ARCHIVE_JOBS_ENABLED=true` must be set at startup. The multipart body limit is **600 MiB**.

#### `GET /v1/filesystem/archive/jobs/{job_id}`

Poll an archive job for its current state and results.

```bash
curl -s http://localhost:8080/v1/filesystem/archive/jobs/abc-123

# Response (200):
# {
#   "response": "job found",
#   "job_id": "abc-123",
#   "status": "succeeded",
#   "result": {"summary":"zip created","target_path":"/backups/projects.zip","size_bytes":1234}
# }
```

Job statuses: `received` (upload-extract only), `pending`, `running`, `succeeded`, `failed`. Terminal states include `result` (on success) or `error` (on failure). Expired `running` jobs (claim TTL: 5 minutes) are automatically reclaimed by the worker.

### Zip safety limits

Extraction enforces these limits. Any violation causes entry rejection with a reason code.

| Limit | Value |
|-------|-------|
| Max entries | 10 000 |
| Max per-file uncompressed bytes | 600 MiB |
| Max total uncompressed bytes | 600 MiB |
| Max compression ratio | 200× (reject if decompressed > 200x compressed size) |
| Traversal rejection | Entries with `/../`, `/./`, `\`, absolute paths, exact `.` or `..` |
| Symlink rejection | Unix symlink entries are rejected |
| System metadata ignored | OS metadata entries are skipped (not extracted): `__MACOSX/`, `.DS_Store`, `Thumbs.db`, `desktop.ini`, `._*`, `.Spotlight-V100/`, `.Trashes/`, `.fseventsd/` |
| Duplicate rejection | Case-insensitive duplicate file names are rejected |
| No nested extraction | Extracted files are not recursively extracted |
| Error sanitization | Polling `error` field uses stable text; infrastructure errors are `"internal server error"` |

---

## Notable quirks for SDK and client authors

1. **HTTP 200 on errors.** Do not rely on status codes alone to detect command failure — check `response` for error text.

2. **No authentication.** No API keys, tokens, or sessions. Secure externally.

3. **10 MiB body limit.** Large files must be written via `content_binary` (base64) or uploaded in chunks if supported in future releases.

4. **Empty success.** Successful mutating commands (`touch`, `rm`, `cp`, `mv`, `mkdir`, `write_file`, `edit_file`) return `{"response":""}` on success. An empty string is success, not an error.

5. **Truncated responses.** Check `truncated` in the JSON envelope. When true, the output is incomplete and the response text explains why.

6. **Server caps are silent.** If you set `limit: 5000` in a `glob` call, the server silently clamps to 200 (see Server caps). No warning is returned.

7. **`read_file` defaults.** With no `from`/`to`, you get the first 1000 lines. Files longer than 1000 lines are truncated.

8. **Binary/text distinction.** A file with a blob ID and a non-text MIME type is considered binary. Text files with blob storage (e.g., `application/json`) are still readable via `read_file`.

9. **No merge on directory copy.** Copying `/a` to `/b` when `/b` already exists as a directory returns an error, even with overwrite.

10. **No implicit parent creation.** `touch`, `write_file`, and `mkdir` (without `parents`) require the parent directory to exist.

11. **`convert_file` output routing.** Converted text formats (md, txt, html, csv, tsv) land in the filesystem as `ContentText` and are immediately readable via `read_file`. Binary outputs (pdf, docx, odt, rtf, media) go to blob storage and must be downloaded via `GET /v1/filesystem/binary`.

---

## Converter sidecar (internal)

The converter is a separate internal service at `http://converter:8080` inside the Docker Compose network. It handles document conversion, text extraction, and media conversion. The main API calls these endpoints internally; they are **not** part of the public API surface and are only reachable from within the Compose network.

### `GET /healthz` (converter)

Liveness check. Returns 200 if the converter process is running.

```bash
curl http://converter:8080/healthz
# {"status":"ok"}
```

### `GET /readyz` (converter)

Readiness check. Returns 200 if pandoc, typst, ffmpeg, and pdftotext are on PATH. Returns 503 with a `missing` array listing unavailable tools on failure.

```bash
curl http://converter:8080/readyz
# {"status":"ready"}
```

Failure example:

```json
{"status":"not ready","missing":["pandoc"]}
```

### Converter conversion and extraction endpoints

All converter endpoints accept `multipart/form-data`. Errors return `application/json` with an `error` field and appropriate HTTP status codes (400 for validation, 500 for infrastructure). Successful conversions return the output bytes directly with the appropriate `Content-Type`.

#### `POST /document/convert`

Convert a document from one format to another using pandoc (with typst for PDF output).

**Body cap:** 50 MiB.

**Fields:**

| Field | Required | Description |
|-------|----------|-------------|
| `source` | Yes | The source file to convert |
| `source_format` | Yes | Source format extension (e.g. `md`, `docx`) |
| `target_format` | Yes | Target format extension (e.g. `pdf`, `html`) |
| `template` | No | Optional template file for pandoc |
| `template_format` | No | Required when `template` is supplied (e.g. `docx`, `html`) |

**Supported source formats:** `md`, `markdown`, `docx`, `odt`, `txt`, `rtf`, `html`, `htm`, `csv`, `tsv`, `xlsx`

**Supported target formats:** `md`, `markdown`, `docx`, `odt`, `txt`, `rtf`, `html`, `htm`, `pdf`

PDF input is not supported. xlsx, csv, and tsv are source-only. Support is pair-based, not all-to-all.

Template behavior mirrors `convert_file`: templates use `--reference-doc` for docx/odt targets, `--template` otherwise. PDF targets use typst as the PDF engine (`--pdf-engine typst`).

Responses:

- **200:** Raw conversion output with appropriate `Content-Type` (e.g. `application/pdf`, `text/html`).
- **400:** Validation error (unsupported format, missing fields, body too large). JSON body with `error` field.
- **405:** Method not allowed.
- **500:** Conversion failure. JSON body with `error` field.

#### `POST /document/extract-text`

Extract plain text from a supported document format. PDF uses pdftotext; all other formats use pandoc `--to plain`.

**Body cap:** 50 MiB.

**Fields:**

| Field | Required | Description |
|-------|----------|-------------|
| `source` | Yes | The source file to extract text from |
| `source_format` | Yes | Source format extension |

**Supported formats:** `pdf`, `docx`, `odt`, `rtf`, `html`, `htm`, `csv`, `tsv`, `xlsx`, `md`, `markdown`, `txt`

Responses:

- **200:** Extracted text as `text/plain; charset=utf-8`.
- **400:** Validation error (unsupported format, missing fields, body too large, output too large). JSON body with `error` field.
- **405:** Method not allowed.
- **500:** Extraction failure. JSON body with `error` field.

#### `POST /media/convert`

Convert media files using ffmpeg. Supports video transcode, audio conversion, image resize, and other ffmpeg operations.

**Body cap:** 200 MiB.

**Fields:**

| Field | Required | Description |
|-------|----------|-------------|
| `source` | Yes | The source file to convert |
| `source_format` | Yes | Source format extension (e.g. `mov`, `png`) |
| `target_format` | Yes | Target format extension (e.g. `mp4`, `webp`) |
| `video_codec` | No | ffmpeg `-c:v` (e.g. `libx264`) |
| `audio_codec` | No | ffmpeg `-c:a` (e.g. `aac`) |
| `video_bitrate` | No | ffmpeg `-b:v` (e.g. `2M`) |
| `audio_bitrate` | No | ffmpeg `-b:a` (e.g. `128k`) |
| `width` | No | Output width in pixels (requires `height`) |
| `height` | No | Output height in pixels (requires `width`) |
| `frame_rate` | No | ffmpeg `-r` (e.g. `30`) |
| `sample_rate` | No | ffmpeg `-ar` (e.g. `44100`) |
| `channels` | No | ffmpeg `-ac` (e.g. `2`) |
| `preset` | No | ffmpeg `-preset` (e.g. `medium`) |
| `crf` | No | ffmpeg `-crf` (e.g. `23`) |
| `start_time` | No | ffmpeg `-ss` (e.g. `00:01:30`) |
| `duration` | No | ffmpeg `-t` (e.g. `00:05:00`) |

**Supported extensions:** `mp4`, `webm`, `mkv`, `mov`, `avi`, `mp3`, `wav`, `flac`, `ogg`, `aac`, `wma`, `m4a`, `opus`, `gif`, `png`, `jpg`, `jpeg`, `webp`, `bmp`, `tiff`, `svg`

Responses:

- **200:** Raw conversion output with appropriate `Content-Type` (e.g. `video/mp4`, `image/webp`).
- **400:** Validation error (unsupported format, missing fields, body too large). JSON body with `error` field.
- **405:** Method not allowed.
- **500:** Conversion failure. JSON body with `error` field.

### Converter output size limits

| Limit | Value |
|-------|-------|
| Document conversion output | 100 MiB |
| Media conversion output | 500 MiB |
| Text extraction output | 50 MiB |


## Managed Markdown integration V1

The existing `vfs_nodes.content_text` remains the sole Markdown authority. New
service-to-service routes at `/v1/managed/{namespace}/{workspace_id}` provide
opaque handles, monotone revisions, exact UTF-8 reads, complete paginated search,
transactional compare-and-swap, persistent mutation receipts and database-clock
leases with fencing and priority. See [the managed contract](managed-api.md)
and [machine-readable OpenAPI](managed-openapi.yml).

This surface requires an infrastructure-provisioned Bearer service credential.
Set `FFS_MANAGED_CREDENTIALS` to a JSON array of principals containing a lowercase
`token_sha256` (hash of an existing provisioned credential), `namespace`,
`workspaces` (explicit identifiers or an intentionally trusted `*`), and
`capabilities` (`read`, `artifact_write`, `lifecycle`, `outbox`). Empty configuration
keeps managed routes inaccessible. Invalid configuration fails startup. No token
is generated or stored by this feature. Terminate TLS on trusted infrastructure,
keep FFS private, and do not place credentials/grants in prompts or public APIs.

Registration derives `/workspaces/{workspace_id}/wiki`; it refuses overlapping
scopes or existing legacy files. Registered roots disappear from legacy reads,
listings, searches and binary downloads. Legacy mutation guards and a PostgreSQL
trigger protect direct, recursive, conversion and archive writes. Existing
non-managed consumers keep their shell contracts. Current RAW visibility remains
an Envai domain gate; a scoped FFS handle is not itself permission to serve a RAW.

Rollout: deploy migration 00004 and authenticated API first, configure existing
service credentials through approved infrastructure, verify API contract, then
register empty/new wiki scopes and switch clients. Inventory existing wiki data
first; do not invent S3 originals or silently import freeform Markdown as RAW.
An explicit legacy migration remains separate. Reverting the managed schema is
blocked while registered scopes exist so rollback cannot reopen protected RAW.

The structured request envelope permits up to 6,001,048,576 transport bytes to
cover worst-case JSON escaping of a 1 GB text upload. No successful read/write
silently truncates. PostgreSQL's field-size/storage constraints can still reject
an oversized conversion; callers must preserve the original and report failure.
Read responses default to 1 MiB and support chunks up to 8 MiB. Deployments must
size proxy limits, timeouts and memory for their intended document sizes.

Validation: run `FFS_TEST_DSN=postgres://... go test -race ./internal/vfs/managed`
against a disposable PostgreSQL database. Tests create isolated schemas and use
real locks, concurrent writers, fault injection, receipt recovery and legacy
bypass attempts. `make test` includes these tests in its real-service feature
phase and merges coverage under the unchanged 90% repository gate.
