---
status: completed
created_at: 2026-06-11
updated_at: 2026-06-11
reviewer: security-review-specialist
target: Conversion sidecar feature, convert_file command, and supporting runtime/config changes
scope: Manual source and diff review of current working tree changes for cmd/converter, internal/converter, cmd/api, internal/vfs/service, config, Dockerfile, Compose, gitignore, and related tests
supporting_docs:
  - git status --short
  - git diff -- scoped conversion and runtime files
  - substrate/directives/virtual-filesystem/DRC-virtual-filesystem-command-contracts-and-posix-responses.md
  - substrate/directives/virtual-filesystem/DRC-go-postgresql-ltree-virtual-filesystem-foundation.md
  - substrate/traces/reviews/2026-06-10-phase-3-vfs-api-security-review.md
---

# Conversion sidecar security review

## Summary

Found 3 medium and 1 low security findings. Main risks: converter tools run on untrusted VFS content with unrestricted network reachability, conversion request/output handling lacks hard size and cleanup controls, and `convert_file` can persist output through stale destination state after a long sidecar call. No shell command injection was found in the reviewed pandoc/ffmpeg calls because arguments use `exec.CommandContext` and source/target formats are allowlisted.

## Scope and methodology

Reviewed `git status --short`, scoped `git diff`, current source for the requested conversion sidecar, API, VFS service, config, Docker, Compose, gitignore, and related unit tests. Traced command execution, argument construction, temp-file lifecycle, sidecar readiness, path and template handling, HTTP error mapping, output persistence, container hardening, and prior review findings. No Docker containers, scanners, network calls, or active tests were run.

## Findings by severity

### Medium

#### 🟡 risk: converter sidecar can become an SSRF and internal-network pivot

- **Location** — `internal/vfs/service/service.go:1331-1344`, `internal/vfs/service/service.go:1422-1452`, `cmd/converter/main.go:208-259`, `cmd/converter/main.go:284-332`, `compose.yaml:9-12`, `compose.yaml:158-168`
- **Evidence** — `ConvertFile` reads source and template bytes from VFS/blob storage and sends them to the sidecar. The sidecar writes those bytes to temp files, then runs `pandoc` or `ffmpeg` with no network sandbox, no ffmpeg protocol whitelist, and no egress restriction. The converter is attached to the same normal bridge network as the API and data services.
- **Impact** — Crafted documents or media containers that cause pandoc/ffmpeg to resolve remote resources can make the sidecar issue requests to internal service names or external hosts. This can probe `api`, `postgres`, and `blob-storage` network reachability, hit unauthenticated GET endpoints, or become cloud-metadata SSRF if reused outside local Compose.
- **False-positive notes** — No live network fetch was tested. Exploitability depends on the exact parser/format path inside pandoc, typst, and ffmpeg. Risk remains plausible because untrusted content reaches network-capable conversion tools and Compose does not isolate converter egress.
- **Remediation** — Put converter on a separate internal network shared only with API, with no data-service reachability and no external egress. Add tool-level blocking where possible, for example ffmpeg network protocol deny/whitelist flags before `-i`. Run pandoc/typst in a network-isolated sandbox. Add regression tests using documents/media that reference `http://api:8080/` and assert no outbound request occurs.

#### 🟡 risk: conversion request and output handling lacks hard size, timeout, and cleanup controls

- **Location** — `cmd/converter/main.go:34`, `cmd/converter/main.go:73-90`, `cmd/converter/main.go:145-162`, `cmd/converter/main.go:259-266`, `cmd/converter/main.go:332-339`, `internal/converter/client.go:91-96`, `internal/converter/client.go:146-156`, `internal/converter/client.go:186-196`, `internal/converter/xlsx.go:72-79`, `internal/converter/xlsx.go:111-118`, `compose.yaml:176-187`
- **Evidence** — Sidecar uses `http.ListenAndServe` with no server timeouts. Handlers call `ParseMultipartForm(50 << 20)` and `ParseMultipartForm(200 << 20)`, but those values are memory thresholds, not hard body limits. Handlers do not call `r.MultipartForm.RemoveAll()`. Source files, tool output files, sidecar responses, and XLSX zip entries are read fully into memory; `CombinedOutput` also buffers process output. Compose gives converter a writable `/tmp` tmpfs but no request-count or per-process guard.
- **Impact** — Internal callers can exhaust converter memory, fill `/tmp`, or pin CPU with oversized multipart bodies, zip bombs, huge ffmpeg parameters, or large conversion output. Through API, existing large blobs or expansion-heavy conversions can also exhaust API memory when the HTTP client reads the whole response before storage.
- **False-positive notes** — API JSON requests are capped at 10 MiB, and Compose resource limits reduce blast radius. Direct sidecar requests remain uncapped, and conversion output can be much larger than API input. No stress tests were run.
- **Remediation** — Add `http.Server` read/header/write/idle timeouts. Wrap sidecar bodies in `http.MaxBytesReader` with strict document/media limits and return `413` on overflow. Always `defer r.MultipartForm.RemoveAll()` after successful parse. Stream uploads and outputs through size-limited temp files instead of `io.ReadAll`; reject output above configured maximum. Add per-conversion `context.WithTimeout`, bounded ffmpeg parameters, `-nostdin`, process/pid limits, and uncompressed XLSX byte caps.

#### 🟡 risk: `convert_file` can persist output through stale destination state after conversion

- **Location** — `internal/vfs/service/service.go:1347-1359`, `internal/vfs/service/service.go:1422-1452`, `internal/vfs/service/service.go:1500-1509`, `internal/vfs/service/service.go:1553-1567`, `internal/vfs/repository/postgres.go:113-123`
- **Evidence** — `ConvertFile` reads `existingDst` before calling the sidecar. The external conversion can take seconds or minutes. Afterward, overwrite paths update that preloaded node. Repository `Update` writes by node ID, not by current path plus ID/version.
- **Impact** — A concurrent `mv`, `rm`, or writer can move or replace the destination while conversion is running. The stale ID update can write converted output to a path different from the requested destination, clobber newer content, or return a 500 after blob upload with only best-effort cleanup. Future path-based authorization would be bypass-prone.
- **False-positive notes** — Current tests cover overwrite success and update failures, not concurrent destination mutation during conversion. No auth layer exists today, so current impact is integrity and reliability, not cross-tenant access.
- **Remediation** — Do not update stale destination nodes after sidecar return. After conversion, start a transaction, lock destination and parent scopes, re-fetch destination by path, and update using an ID/path/version precondition. For long conversions, prefer a reservation or pending-output record instead of holding locks across the tool process. Make post-upload cleanup durable through an outbox/retry path.

### Low

#### 🟡 risk: direct sidecar `template_format` can escape the conversion temp directory

- **Location** — `cmd/converter/main.go:107-119`, `cmd/converter/main.go:238-249`
- **Evidence** — The sidecar lowercases `template_format` but does not validate it. When template data exists, it builds `tplPath := filepath.Join(tmpDir, "template."+templateFmt)` and writes the uploaded bytes there. Values containing path separators and `..` components can clean outside the per-request temp directory.
- **Impact** — A caller with direct sidecar access can write attacker-controlled template bytes to other paths writable by the converter UID, at least elsewhere under `/tmp` in the Compose runtime. This can leave data outside request cleanup or interfere with other temp-file users.
- **False-positive notes** — API callers do not directly control `template_format`; API derives it from a VFS path extension. Converter has no host port, runs non-root, has read-only root filesystem, and `/tmp` is noexec/nosuid, so practical impact is limited in Compose.
- **Remediation** — Validate `template_format` against a small extension allowlist and reject any separator, empty value, or dot segment when template data is supplied. After path construction, verify the cleaned path remains inside `tmpDir`, or avoid caller-derived file names entirely.

## Remediation timeline

1. Isolate converter network egress and internal-service reachability before exposing `convert_file` to untrusted content.
2. Add hard body/output limits, multipart temp cleanup, server timeouts, and conversion timeouts before large-file use.
3. Rework `convert_file` persistence to revalidate and lock destination state after conversion before writing output.
4. Validate sidecar `template_format` even if current API callers cannot exploit it directly.

## Validation notes

- Add unit tests for sidecar `MaxBytesReader` overflow, `MultipartForm.RemoveAll()` cleanup, output-size rejection, and template-format separator rejection.
- Add converter tests proving ffmpeg parameters are capped and conversion contexts kill long-running child processes.
- Add integration tests with a fake HTTP server URL embedded in markdown/media and assert converter does not make the request.
- Add concurrency tests where destination moves or is replaced while `ConvertFile` waits on a fake converter; assert output writes only to the requested destination or fails safely.
- Run full unit, feature, and Compose readiness tests after fixes.

## Update: 2026-06-11 by security-review-specialist

### Prior finding status

- Converter sidecar SSRF and internal-network pivot (medium): downgraded to low / partially resolved — `compose.yaml` now isolates converter on `converter-net`, marks that network `internal: true`, and keeps data services off it. `ffmpeg` now runs with `-protocol_whitelist file,pipe`; `pandoc` now runs with `--sandbox`. Residual risk: converter and API still share `converter-net`, so tool-driven fetches to API remain possible unless `pandoc`/`typst` network behavior is proven blocked in the deployed image.
- Conversion request and output resource controls (medium): partially resolved — sidecar request bodies now use `http.MaxBytesReader`, multipart forms call `RemoveAll`, per-conversion contexts bound tool runtime, output files are size-checked before reads, and Compose gives converter bounded tmpfs/resources. Still open: `CombinedOutput` buffers tool output, XLSX XML entries are read/unmarshaled without uncompressed caps, API client responses are read without hard response limits, blob source reads are unbounded, and caller-controlled media parameter ranges remain uncapped.
- `convert_file` stale destination overwrite race (medium): resolved — post-conversion persistence now starts a transaction, locks destination/parent paths, re-fetches destination by path, and creates or updates only after revalidation. New lock-order availability risk from that remediation is tracked separately.
- Direct sidecar `template_format` path escape (low): resolved — sidecar rejects empty, unsupported, separator-bearing, and dot-segment template formats before building the template path.

### New findings

No new independent vulnerability is appended to this review thread. New lock-order availability finding is documented in `substrate/traces/reviews/2026-06-11-convert-file-lock-order-deadlock-review.md`.

### New validation notes

Manual source and diff review only. No Docker, scanners, network probes, or active tests were run. Retest with: unit tests for body/output/template validation, concurrency tests covering parent/child destination mutations, sidecar SSRF probes against `api:8080`, and large XLSX/tool-output stress fixtures.

## Update: 2026-06-11 final re-review by security-review-specialist

### Prior finding status

- Converter sidecar SSRF and internal-network pivot (medium): partially resolved; residual low — `compose.yaml:12-14` makes `converter-net` internal, `compose.yaml:172-173` attaches converter only to that network, and `compose.yaml:222-224` keeps only API shared with converter. `cmd/converter/main.go:298-304` adds pandoc `--sandbox`; `cmd/converter/main.go:364-369` adds ffmpeg `-protocol_whitelist file,pipe`. Remaining scope: tool-driven fetches to `api` on shared `converter-net` are still possible if sandbox/tool behavior permits network I/O, but converter no longer reaches postgres, blob-storage, host ports, or external egress in Compose.
- Conversion request and output resource controls (medium): partially resolved; still open at medium for large conversion workloads — `cmd/converter/main.go:111-124` and `cmd/converter/main.go:200-211` enforce request body limits and cleanup, and `cmd/converter/main.go:172-178` / `cmd/converter/main.go:244-249` bound tool runtime. Remaining scope: `cmd/converter/main.go:327-332` and `cmd/converter/main.go:410-415` still buffer tool output via `CombinedOutput`; `internal/converter/client.go:146-156` and `internal/converter/client.go:186-196` still read full sidecar responses; `internal/vfs/service/service.go:1699-1714` still reads whole source blobs; `internal/converter/xlsx.go:72-78`, `internal/converter/xlsx.go:111-118`, and `internal/converter/xlsx.go:130-144` still read/unmarshal zip XML entries without uncompressed caps.
- `convert_file` stale destination overwrite race (medium): resolved for stale path/ID writes — `internal/vfs/service/service.go:1468-1481` routes persistence through post-conversion transaction helpers, `internal/vfs/service/service.go:1498-1514` and `internal/vfs/service/service.go:1607-1627` lock and re-fetch destination by path before update/create. Lock-order availability follow-up remains tracked in `substrate/traces/reviews/2026-06-11-convert-file-lock-order-deadlock-review.md`.
- Direct sidecar `template_format` path escape (low): resolved — `cmd/converter/main.go:165-169` validates template format when template data is present, and `cmd/converter/main.go:529-546` rejects empty, unsupported, separator-bearing, and dot-segment values before `cmd/converter/main.go:306-309` builds the template path.

### New findings

No new independent vulnerability added to this review thread.

### New validation notes

Manual source and diff re-review only. No Docker, scanner, network probe, or active test was run by this reviewer. Retest with sidecar SSRF probes against `api:8080`, zip-bomb XLSX fixtures, oversized conversion output fixtures, and full `convert_file` concurrency tests.


## Update: 2026-06-11 second final re-review by security-review-specialist

### Prior finding status

- Converter sidecar SSRF and internal-network pivot (medium): partially resolved; residual low still open — `compose.yaml:12-14` makes `converter-net` internal, `compose.yaml:172-173` attaches converter only to that network, `compose.yaml:222-224` shares only API with converter, and `cmd/converter/main.go:390` restricts ffmpeg protocols to `file,pipe`. Still open because `cmd/converter/main.go:314-319` builds pandoc args without `--sandbox`, so document conversions can still attempt local or HTTP resource resolution against the API on the shared converter network. Converter cannot reach postgres, blob-storage, host ports, or external egress in Compose.
- Conversion request and output resource controls (medium): still open at medium — `cmd/converter/main.go:129` and `cmd/converter/main.go:179` cap request bodies, `cmd/converter/main.go:361` and `cmd/converter/main.go:448` cap sidecar output size, and `cmd/converter/main.go:348-356` / `cmd/converter/main.go:435-444` cap tool stderr capture. Remaining scope: `cmd/converter/main.go:70-73` lacks HTTP server timeouts; `cmd/converter/main.go:221-256` and `cmd/converter/main.go:259-282` parse multipart forms without `MultipartForm.RemoveAll`; `internal/converter/client.go:153` and `internal/converter/client.go:193` read large sidecar responses into memory; `internal/vfs/service/service.go:1591-1597` persists binary output from an in-memory `[]byte`; allowed media output is 500 MB at `cmd/converter/main.go:27-28` while API container memory is 256 MB at `compose.yaml:239-243`.
- `convert_file` stale destination overwrite race (medium): resolved — `internal/vfs/service/service.go:1489-1492` routes persistence through post-conversion transaction helpers, and `internal/vfs/service/service.go:1515-1525` / `internal/vfs/service/service.go:1627-1639` lock and re-fetch the destination by path before write.
- Direct sidecar `template_format` path escape (low): resolved — `cmd/converter/main.go:146-150` validates template format before conversion, and `cmd/converter/main.go:556-568` rejects empty, unsupported, separator-bearing, and dot-segment values before `cmd/converter/main.go:321-323` uses the value in a filename.

### New findings

No new independent vulnerability added to this review thread.

### New validation notes

Manual source and diff re-review only. No Docker, scanner, network probe, or active test was run by this reviewer. Retest with pandoc SSRF/local-resource fixtures against `api:8080`, oversized conversion output fixtures near API memory limits, slowloris-style sidecar requests, and full `convert_file` concurrency tests.
