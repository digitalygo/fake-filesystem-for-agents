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

See `compose.override.yaml.example` if you need to expose postgres or blob-storage ports on the host.

## Architecture

- **Go 1.26** HTTP server (stdlib `net/http` with Go 1.22+ routing patterns)
- **PostgreSQL** with ltree extension for hierarchical path storage
- **SeaweedFS** S3-compatible blob storage for binary files
- **Converter sidecar** (pandoc, ffmpeg, typst) for `convert_file` document and media conversions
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
