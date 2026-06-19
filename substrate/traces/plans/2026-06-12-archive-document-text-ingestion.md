---
status: draft
created_at: 2026-06-12
---

# Plan for archive document text ingestion

## Problem statement

Archive extraction currently stores plain UTF-8 files as DB text and everything else as blob-backed binary data. That prevents imported PDFs and other convertible document formats from becoming searchable or readable through the VFS command surface, even when the source files contain extractable text and do not need OCR.

## Decision summary

- Implement text extraction for archive ingestion only in this pass: `extract_zip` and `upload-extract`.
- Preserve the original binary file bytes in blob storage.
- Persist extracted text on the same VFS node so `read_file` and `grep` can use it.
- Add a new internal converter-sidecar text extraction endpoint instead of overloading `convert_file`.
- Support non-OCR PDF extraction with `pdftotext` and use the existing pandoc-based sidecar for other practical document formats.
- Do not broaden the first pass to synchronous `write_file` binary uploads or general binary outputs from `convert_file`.

## Target state

After implementation:

- extracted PDFs with a text layer become searchable/readable after archive import;
- extracted DOCX/ODT/RTF/XLSX and other supported document formats also gain DB-backed extracted text when feasible;
- original files remain downloadable through `GET /v1/filesystem/binary`;
- archive jobs keep async semantics and per-entry reporting;
- docs explain that OCR is not included and only text-layer PDFs are covered.

## Step-by-step procedure

1. **Extend the converter sidecar for text extraction**
   - Add a new internal endpoint, e.g. `POST /document/extract-text`.
   - Add a converter client method and request/response types for text extraction.
   - Use `pdftotext` for PDF input and pandoc/plain-text extraction for other supported document formats.
   - Expected assignment: `go-dev`.

2. **Add runtime dependency support**
   - Extend the converter image with the package needed for non-OCR PDF extraction.
   - Ensure readiness covers the added binary.
   - Expected assignment: `go-dev`.

3. **Update archive storage semantics**
   - Teach archive extraction to keep original binary files in blob storage while also saving extracted text in DB when extraction succeeds.
   - Keep direct-text entries on the existing lightweight path.
   - Tighten binary detection so blob-backed nodes with empty DB text remain binary regardless of misleading text-like MIME.
   - Expected assignment: `go-dev`.

4. **Add tests**
   - Unit tests for sidecar text extraction routing and validation.
   - Service tests for archive import of PDF and other supported documents.
   - Feature coverage for zip import containing at least one PDF/text-layer document and one additional convertible document type if practical.
   - Expected assignment: `go-dev`.

5. **Update docs**
   - Document archive text extraction behavior, supported non-OCR formats, and OCR exclusion.
   - Keep Postman/archive-upload docs aligned.
   - Expected assignment: `documentation-writer`.

6. **Run verification and security review**
   - Run the authoritative repository test/coverage workflow.
   - Run `security-review-specialist` over the new converter/archive changes and read the updated review artifact.
   - Expected assignment: orchestrator + `security-review-specialist`.

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| PDF extraction silently fails on scanned PDFs | Medium | Document text-layer-only support explicitly; leave OCR out of scope |
| Synchronous conversion logic leaks into fast paths | High | Limit first pass to async archive jobs only |
| Blob-backed files with empty text look readable due to MIME | Medium | Tighten `isBinaryNode` semantics and add regression tests |
| Large extracted text increases memory/DB pressure | Medium | Keep existing archive size caps and re-review memory findings after implementation |

## Success criteria

- [ ] Archive-imported text-layer PDFs persist extracted text in DB while retaining original binary bytes.
- [ ] At least the practical non-OCR document formats supported by the sidecar gain the same behavior where feasible.
- [ ] `read_file` and `grep` work on imported extracted text.
- [ ] `GET /v1/filesystem/binary` still downloads the original file bytes.
- [ ] Repository coverage/test workflow still passes.
- [ ] Security review has been rerun and inspected.

## Research references

- `substrate/traces/research/2026-06-12-archive-document-text-ingestion.md`
- `substrate/traces/research/2026-06-11-conversion-endpoint-constraints-and-options.md`
- `substrate/traces/plans/2026-06-11-file-conversion-sidecar.md`
- `substrate/traces/reviews/2026-06-12-async-archive-jobs-security-review.md`
