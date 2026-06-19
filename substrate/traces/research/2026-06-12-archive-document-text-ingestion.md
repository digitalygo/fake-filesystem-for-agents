---
status: completed
created_at: 2026-06-12
---

# Archive document text ingestion research

## Scope

Assess how to extract searchable text from non-scanned PDFs and other convertible document formats during archive ingestion, then persist that text in the VFS database while preserving the original file bytes.

## Executive summary

The current repository can already store both `ContentText` and `BlobID` on the same VFS node, and `read_file`, `grep`, and `get_file_binary` already have most of the behavior needed for that model. The missing pieces are a non-OCR text-extraction capability for PDF and office formats in the converter sidecar, plus archive-ingestion logic that stores extracted text alongside the original blob-backed file instead of choosing only one storage path. The safest first scope is archive ingestion only (`extract_zip` and `upload-extract`), not all binary writes, because archive work already runs asynchronously and has per-entry failure reporting.

## What I reviewed

- `internal/converter/format.go`
- `internal/converter/client.go`
- `cmd/converter/main.go`
- `internal/vfs/service/service.go`
- `internal/vfs/service/archive.go`
- `Dockerfile`
- `README.md`
- `docs/api.md`
- `docs/openapi.yml`
- `substrate/traces/plans/2026-06-11-file-conversion-sidecar.md`
- `substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md`
- Subagents:
  - `codebase-analyzer`
  - `codebase-pattern-finder`
  - `web-researcher`
  - `complex-problem-researcher`

## Findings

### Current repository behavior

1. The data model already supports dual storage on a single node.
   - `repository.VFSNode` has both `ContentText` and `BlobID`, and the DB schema stores both independently (`internal/vfs/repository/repository.go:10-24`; `migrations/00001_initial_vfs_schema.sql:14-29`, per subagent verification).

2. Archive extraction currently makes a hard text-versus-blob choice.
   - `storeExtractedFile` stores UTF-8/NUL-free entries as `ContentText` and everything else as blob-only (`internal/vfs/service/archive.go:603-611`).
   - That means extracted PDFs, DOCX files, ODT files, and XLSX files become blob-backed files with no searchable DB text.

3. `read_file` and `grep` operate only on node text content.
   - `read_file` rejects binary nodes via `isBinaryNode` (`internal/vfs/service/service.go:127-191`, `1169-1180`).
   - `grep` skips binary nodes and searches only `ContentText` (`internal/vfs/service/service.go:966-1078`).

4. The converter sidecar has no text-extraction endpoint yet.
   - Only `/document/convert` and `/media/convert` exist (`cmd/converter/main.go:64-68`).
   - PDF input is explicitly rejected (`internal/converter/format.go:169-172`; `internal/vfs/service/service.go:1395-1397`, `1761-1763`).

### Tooling choice

1. The current sidecar already has pandoc, typst, and ffmpeg (`Dockerfile:26-31`).
2. For non-OCR PDF text extraction, the lightest practical addition is `pdftotext` from `poppler-utils`, according to web research.
3. For other document types already supported by the converter sidecar (`docx`, `odt`, `rtf`, `html`, `txt`, `csv`, `tsv`, `xlsx`), pandoc or the existing XLSX preprocessing path can produce plain text without OCR.

### Scope decision

The highest-confidence first implementation scope is:

- apply extracted-text persistence during `extract_zip` and `upload-extract` only;
- preserve original binary files in blob storage;
- persist extracted text into DB on the same node;
- do not broaden the first pass to synchronous `write_file` binary uploads or to `convert_file` binary outputs.

Why:

- archive ingestion already runs async through the worker;
- per-entry failure semantics already exist;
- synchronous `write_file` would inherit converter latency and timeout risk immediately;
- `convert_file` binary outputs are lower-value because they are generated artifacts, not imported external documents.

## Recommendations

1. Add a converter-sidecar text extraction endpoint, separate from `convert_file`.
2. Support PDF text-layer extraction through `pdftotext`; skip OCR for now.
3. Reuse pandoc/plain-text extraction for other document formats where practical.
4. During archive extraction, store the original file as blob and the extracted text in DB when extraction succeeds.
5. Tighten `isBinaryNode` semantics so blob-backed files with empty DB text are always treated as binary, even if their extension implies a text-like MIME.

## Sources

- <https://pkgs.alpinelinux.org/package/edge/main/x86_64/poppler-utils>
- <https://github.com/py-pdf/benchmarks>
- <https://pandoc.org/MANUAL.html>
