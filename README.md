# Fake filesystem for agents

A virtual filesystem HTTP API that gives autonomous agents and internal services a familiar command-like interface for files and directories. Paths are absolute POSIX. Command outputs are plain-text, shell-style strings returned in the JSON response envelope's `response` field, while binary downloads are streamed separately. The filesystem is backed by PostgreSQL (ltree) and SeaweedFS (S3-compatible blob storage) but no backend internals are exposed to callers.

## Quick start

```bash
docker compose up --build -d
```

Wait for all services to become healthy. The API listens on `http://127.0.0.1:8080`.

Check readiness:

```bash
curl http://localhost:8080/readyz
# {"status":"ready"}
```

Create a directory and write a file:

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/mkdir \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects"}'

curl -s -X POST http://localhost:8080/v1/filesystem/commands/write_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/hello.txt","content_text":"hello world\n"}'
```

Read it back:

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/read_file \
  -H 'Content-Type: application/json' \
  -d '{"path":"/projects/hello.txt"}'
# {"response":"hello world\n"}
```

## API at a glance

| Method | Path | Purpose |
|--------|------|---------|
| `GET` | `/healthz` | Liveness probe |
| `GET` | `/readyz` | Readiness probe (postgres + ltree + blob storage + converter) |
| `POST` | `/v1/filesystem/commands/{command}` | Run a filesystem command |
| `GET` | `/v1/filesystem/binary?path=...` | Download a file as raw binary |
| `POST` | `/v1/filesystem/archive/jobs/upload-extract` | Upload and extract a zip archive (disabled by default; returns `status: received`) |
| `GET` | `/v1/filesystem/archive/jobs/{job_id}` | Poll an async archive job (disabled by default) |

Full API reference and curl examples for every command are in [docs/api.md](docs/api.md). The machine-readable contract is at [docs/openapi.yml](docs/openapi.yml).

## Integration rules

- **No authentication.** The API has no built-in auth layer. Run it behind a reverse proxy, on a private network, or with an auth sidecar in production.
- **10 MiB request body limit.** Requests larger than 10 MiB are rejected at the transport layer.
- **Command-level errors return HTTP 200.** When a command fails for expected reasons (file not found, directory not empty, ambiguous edit), the response is HTTP 200 with an error string in the `response` field. Reserve status code checks for transport problems (HTTP 400, 500).
- **All paths must be absolute.** Paths like `projects/file.txt` or `./file.txt` are rejected. Use `/projects/file.txt`.
- **Traversal and dot segments are rejected.** Paths containing `/../`, `/./`, or ending in `/..` or `/.` receive HTTP 400.
- **Server-enforced caps** apply to caller-controlled limits: `tree` max depth 8 / max nodes 2000, `glob` max matches 200, `grep` max matches 200. The `glob` and `grep` commands share the same `limit` struct field, and `applyServerCaps` applies both checks sequentially, so the `grep` cap (200) always wins as the final value.
- **Binary files** cannot be read via `read_file`, edited via `edit_file`, or searched via `grep`. Use `GET /v1/filesystem/binary` to download them.
- **Truncation notices** are appended to response text when output exceeds configured limits. The JSON envelope includes `"truncated": true` in those cases.
- **Archive jobs are disabled by default.** Set `ARCHIVE_JOBS_ENABLED=true` (env var or compose) to enable zip creation, extraction, and upload-extract routes. When enabled, `create_zip` and `extract_zip` commands return async job acknowledgements with `job_id` and `status: "pending"`. `POST /v1/filesystem/archive/jobs/upload-extract` returns `status: "received"` — the upload is accepted immediately, then staged to `pending` in the background before worker pickup. Poll `GET /v1/filesystem/archive/jobs/{job_id}` to check completion. Zip extraction skips system metadata entries (`__MACOSX/`, `.DS_Store`, `Thumbs.db`, `desktop.ini`, `._*` AppleDouble files, `.Spotlight-V100/`, `.Trashes/`, `.fseventsd/`); useful dotfiles (e.g., `.env.example`, `.gitignore`) are extracted normally. Extraction enforces safety limits: no traversal, no symlinks, no duplicates, no dot-segment or backslash entries, max 10 000 entries, max 600 MiB per file, max 600 MiB total, max 200× compression ratio.
- **Upload-extract body limit.** The `POST /v1/filesystem/archive/jobs/upload-extract` endpoint accepts multipart uploads up to 600 MiB (aligned with archive processing caps).

## Local development

```bash
make up          # Start the stack
make down        # Stop and remove everything (including volumes)
make logs        # Tail all container logs
make test        # Run unit + feature tests in Docker
make smoke       # Run feature tests against the running stack
make lint        # go vet in Docker
make fmt         # go fmt in Docker
```

`make test` (`./scripts/coverage/run.sh`) runs unit tests, builds coverage-instrumented `api`, `migrate`, and `converter` images via the test-only `tests/feature/compose.coverage.yaml` and `tests/feature/coverage.Dockerfile` overlay, collects `GOCOVERDIR` binary counters alongside the Go feature and managed-database suite, and enforces the `>= 90.0%` merged repository-wide coverage gate in `coverage/cover.out`. Run `make test` and `make smoke` only in a disposable container environment where `vfs-*` containers and `postgres_data` / `seaweedfs_data` volumes can be torn down (`tests/feature/run.sh` runs `compose down --volumes` on startup and exit). Setting `COVERAGE_ONLY=1 ./scripts/coverage/run.sh` runs unit-only diagnostics and does not evaluate the repository coverage gate.

See `compose.override.yaml.example` if you need to expose postgres or blob-storage ports on the host.

### Configuration

Required environment variables (injected by `compose.yaml` in local setups):

| Variable | Purpose |
| -------- | ------- |
| `HTTP_PORT` | API listen port |
| `POSTGRES_DSN` | PostgreSQL connection string |
| `S3_ENDPOINT` | S3-compatible blob storage endpoint URL |
| `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` | Blob storage credentials |
| `S3_BUCKET` | Blob storage bucket name |
| `S3_KEY_PREFIX` | Mandatory physical key namespace for all blob objects (local value: `vfs/local`) |
| `S3_REGION` | S3 region |
| `S3_USE_PATH_STYLE` | Use path-style S3 addressing (`true` or `false`) |
| `CONVERTER_URL` | Optional converter sidecar URL |
| `READINESS_TIMEOUT` | Optional total readiness budget as a positive Go duration (default when absent or empty: `15s`) |
| `ARCHIVE_JOBS_ENABLED` | Enable archive job routes (`true` or `false`) |

`S3_KEY_PREFIX` scopes every blob object under one physical namespace. The API, the database, and all callers work exclusively with logical keys (`tmp/<sha256>/<random>` temp tokens and bare 64-character hex committed keys); the prefix is applied only inside the storage adapter immediately before each S3 operation. The value is validated at startup and must be 1 to 128 characters of slash-separated segments, where each segment starts with a lowercase alphanumeric and contains only lowercase alphanumerics or hyphens (for example `vfs/alpha` or the local `vfs/local`). Leading, trailing, or repeated slashes, dots, uppercase letters, whitespace, and percent encoding are rejected without normalization. Startup fails when the variable is absent or invalid. During `GET /readyz`, the S3 probe checks object-level write and delete operations under the prefix using single-attempt `PutObject` and `DeleteObject` calls on a zero-byte, non-addressable key (`<S3_KEY_PREFIX>/ping/<random-hex>`), without bucket-level S3 calls. Probe cleanup is best effort within the shared readiness budget, and a temporary zero-byte object may remain under `<S3_KEY_PREFIX>/ping/` if the deadline expires after the write succeeds.

`READINESS_TIMEOUT` bounds the entire `GET /readyz` check across PostgreSQL (`Ping` then `Root`), S3 blob storage, and the optional converter sidecar when `CONVERTER_URL` is configured. When absent or empty, it defaults to `15s`; when set, it must be a strictly positive Go duration (`time.ParseDuration`), and malformed, zero, negative, or overflowing values fail startup with a sanitized configuration error. Local `compose.yaml` and the sibling `swarm/stacks/envai-aaas-alpha/docker-compose.yml` stack set the API container healthcheck timeout to `20s` (above the `15s` readiness budget) while keeping converter healthchecks unchanged. See [docs/api.md](docs/api.md) for the `/readyz` response contract and [docs/readiness-release.md](docs/readiness-release.md) for verification and release rollout procedures.

## Converter sidecar (internal)

The converter is a separate internal service on `http://converter:8080` (Docker network only) that handles document and media conversions plus text extraction. It is **not** part of the public API and is only reachable inside the Compose network.

| Method | Path | Purpose |
|--------|------|---------|
| `GET` | `/healthz` | Liveness probe |
| `GET` | `/readyz` | Readiness probe (checks pandoc, typst, ffmpeg, pdftotext) |
| `POST` | `/document/convert` | Convert a document between supported formats |
| `POST` | `/document/extract-text` | Extract plain text from a document |
| `POST` | `/media/convert` | Convert media files with ffmpeg |

### Endpoint details

**`POST /document/convert`** — multipart form-data. Fields: `source` (file), `source_format`, `target_format`, optional `template` (file) with `template_format`. Body cap: 50 MiB. Supported source formats: `md`, `markdown`, `docx`, `odt`, `txt`, `rtf`, `html`, `htm`, `csv`, `tsv`, `xlsx`. Supported target formats: `md`, `markdown`, `docx`, `odt`, `txt`, `rtf`, `html`, `htm`, `pdf`. PDF input is not supported. xlsx, csv, tsv are source-only. Templates use `--reference-doc` for docx/odt targets, `--template` otherwise. PDF output uses typst as the PDF engine.

**`POST /document/extract-text`** — multipart form-data. Fields: `source` (file), `source_format`. Body cap: 50 MiB. Supported formats: `pdf`, `docx`, `odt`, `rtf`, `html`, `htm`, `csv`, `tsv`, `xlsx`, `md`, `markdown`, `txt`. PDF uses pdftotext; all others use pandoc. Returns `text/plain; charset=utf-8`.

**`POST /media/convert`** — multipart form-data. Fields: `source` (file), `source_format`, `target_format`, plus optional ffmpeg parameters: `video_codec`, `audio_codec`, `video_bitrate`, `audio_bitrate`, `width`, `height`, `frame_rate`, `sample_rate`, `channels`, `preset`, `crf`, `start_time`, `duration`. Body cap: 200 MiB. Supported extensions: `mp4`, `webm`, `mkv`, `mov`, `avi`, `mp3`, `wav`, `flac`, `ogg`, `aac`, `wma`, `m4a`, `opus`, `gif`, `png`, `jpg`, `jpeg`, `webp`, `bmp`, `tiff`, `svg`.

All conversion and extraction responses are raw binary with the appropriate `Content-Type`. Errors return `application/json` with an `error` field.

## Architecture

- **Go 1.26** HTTP server (stdlib `net/http` with Go 1.22+ routing patterns)
- **PostgreSQL** with ltree extension for hierarchical path storage
- **SeaweedFS** S3-compatible blob storage for binary files
- **Converter sidecar** (pandoc, ffmpeg, typst) for `convert_file` document and media conversions and archive text ingestion
- Containerized with Docker Compose; read-only API container with tmpfs for temp files

Convert a Markdown file to PDF:

```bash
curl -s -X POST http://localhost:8080/v1/filesystem/commands/convert_file \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects/doc.md","destination":"/projects/doc.pdf"}'
```

Download the binary result:

```bash
curl -o doc.pdf "http://localhost:8080/v1/filesystem/binary?path=/projects/doc.pdf"
```

### Archive jobs and document text ingestion (disabled by default)

To enable archive jobs, set the env var:

```bash
ARCHIVE_JOBS_ENABLED=true docker compose up -d --build api
```

Create a zip from VFS files and download it:

```bash
# Enqueue a create_zip job
curl -s -X POST http://localhost:8080/v1/filesystem/commands/create_zip \
  -H 'Content-Type: application/json' \
  -d '{"source":"/projects","destination":"/projects.zip"}'
# {"response":"job enqueued","job_id":"<uuid>","status":"pending"}

# Poll until done
curl -s http://localhost:8080/v1/filesystem/archive/jobs/<uuid>
# {"response":"job found","job_id":"<uuid>","status":"succeeded","result":{...}}

# Download the zip
curl -o projects.zip "http://localhost:8080/v1/filesystem/binary?path=/projects.zip"
```

During extraction (`extract_zip` and `upload-extract`), system metadata entries are skipped (not extracted): `__MACOSX/`, `.DS_Store`, `Thumbs.db`, `desktop.ini`, `._*` AppleDouble files, `.Spotlight-V100/`, `.Trashes/`, `.fseventsd/`. Useful dotfiles (e.g., `.env.example`, `.gitignore`) are extracted normally. Binary document formats get text ingested into the filesystem: the original bytes are preserved in blob storage and the converter sidecar extracts searchable text stored in the `ContentText` database column so that `read_file` and `grep` work on the extracted text.

**Upload-extract lifecycle:** `received` → `pending` → `running` → `succeeded|failed`. The endpoint acknowledges with `status: "received"` as soon as the multipart upload is accepted; background staging then moves the job to `pending` before the worker picks it up.

**Supported blob+extracted-text formats:** `pdf`, `docx`, `odt`, `rtf`, `xlsx` (text extraction uses the converter sidecar; PDFs must already contain a text layer — OCR is not included). **Direct text/light-path formats** (`html`, `htm`, `csv`, `tsv`, `md`, `markdown`, `txt`) are stored as `ContentText` directly when their content is valid UTF-8, without a blob reference.

`GET /v1/filesystem/binary` always returns the original bytes for blob-backed files, regardless of extracted text presence.
