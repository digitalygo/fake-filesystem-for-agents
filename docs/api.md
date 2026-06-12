# Virtual filesystem API reference

Base URL: `http://127.0.0.1:8080` (local compose stack).

Machine-readable contract: [docs/openapi.yml](openapi.yml).

## Transport model

The API exposes two operational endpoints and one command-routing endpoint plus a dedicated binary download endpoint:

- `GET /healthz` — liveness
- `GET /readyz` — readiness (checks postgres, ltree persistence, and blob storage)
- `POST /v1/filesystem/commands/{command}` — all filesystem operations
- `GET /v1/filesystem/binary?path=<path>` — binary file download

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

Readiness check. Verifies connectivity to postgres, ltree persistence, and blob storage.

```bash
curl http://localhost:8080/readyz
# {"status":"ready"}
```

On failure, returns 503 with error details:

```json
{
  "status": "not ready",
  "errors": ["postgres unreachable", "blob storage unreachable"]
}
```

---

## Command endpoint

`POST /v1/filesystem/commands/{command}`

All commands share the same request body schema. Only the fields relevant to each command are consumed; unknown fields are ignored. Path fields are validated at the transport layer before service dispatch.

### Common request fields

| Field | Type | Used by |
|-------|------|---------|
| `path` | string | `ls`, `read_file`, `touch`, `rm`, `mkdir`, `tree`, `edit_file`, `write_file`, `get_file_metadata`, `grep` |
| `source` | string | `cp`, `mv`, `convert_file` |
| `destination` | string | `cp`, `mv`, `convert_file` |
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
