package service

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	vfspath "github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

// Safety limits for archive operations.
const (
	MaxZipEntryCount       = 10_000
	MaxZipEntrySizeBytes   = 600 << 20 // 600 MiB per-file uncompressed
	MaxZipTotalSizeBytes   = 600 << 20 // 600 MiB total uncompressed
	MaxZipCompressionRatio = 200       // If actual_uncompressed > 200x compressed_size, reject
)

// ignoredSystemDirs are archive directory prefixes that represent OS metadata.
// The directory itself and all descendants are skipped during extraction.
var ignoredSystemDirs = []string{
	"__MACOSX",
	".Spotlight-V100",
	".Trashes",
	".fseventsd",
}

// ignoredSystemFiles are archive entry basenames that represent OS metadata.
// Matched case-insensitively anywhere in the archive tree.
var ignoredSystemFiles = []string{
	".DS_Store",
	"Thumbs.db",
	"desktop.ini",
}

// IsIgnoredArchiveSystemEntry checks whether a cleaned entry name represents
// operating-system metadata that should be skipped during extraction.
// Returns (true, reason string) if the entry should be ignored.
func IsIgnoredArchiveSystemEntry(name string) (bool, string) {
	// Match directory-based ignores: any path segment that is an ignored
	// system directory means the entry (and all descendants) are skipped.
	// This catches wrapped archives where the metadata directory is nested:
	//   bundle/__MACOSX/._x  →  segment "__MACOSX" matches
	parts := strings.Split(name, "/")
	for _, seg := range parts {
		for _, prefix := range ignoredSystemDirs {
			if seg == prefix {
				return true, "system metadata"
			}
		}
	}

	// Match basename-based ignores: anywhere in the archive tree.
	base := path.Base(name)
	for _, ignored := range ignoredSystemFiles {
		if strings.EqualFold(base, ignored) {
			return true, "system metadata"
		}
	}

	// Match AppleDouble resource fork pattern (._* files).
	if strings.HasPrefix(base, "._") {
		return true, "system metadata"
	}

	return false, ""
}

// Archive service errors used as per-entry reason codes.
var (
	ErrArchiveTraversal    = errors.New("archive: traversal path rejected")
	ErrArchiveSymlink      = errors.New("archive: symlink or hardlink rejected")
	ErrArchiveDuplicate    = errors.New("archive: duplicate entry rejected")
	ErrArchiveOversized    = errors.New("archive: entry exceeds size limit")
	ErrArchiveTooManyFiles = errors.New("archive: too many entries")
	ErrArchiveRatio        = errors.New("archive: suspicious compression ratio")
	ErrArchiveNotAZip      = errors.New("archive: not a valid zip file")
	ErrArchiveNoEntries    = errors.New("archive: no entries found")
)

// ArchiveEntryResult records the outcome of a single zip entry during extraction.
type ArchiveEntryResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" or a reason code like "traversal", "symlink", etc.
	Reason string `json:"reason,omitempty"`
}

// ArchiveJobResult is the result payload stored on the job after completion.
type ArchiveJobResult struct {
	Summary string               `json:"summary"`
	Entries []ArchiveEntryResult `json:"entries,omitempty"`
}

// ZipCreateResult is the result payload for create_zip jobs.
type ZipCreateResult struct {
	Summary    string `json:"summary"`
	TargetPath string `json:"target_path"`
	SizeBytes  int64  `json:"size_bytes"`
}

// CreateZip creates a zip archive from a source path in the VFS and stores
// the resulting zip as a binary file at the target path.
//
// The target path must end in .zip and must not already exist.
// The source path can be a file or a directory.
func (s *Service) CreateZip(ctx context.Context, sourcePath, targetPath string) (*ZipCreateResult, error) {
	if err := s.checkLegacy(ctx, true, sourcePath, targetPath); err != nil {
		return nil, NewCommandError("managed namespace access denied")
	}
	normalizedSrc, err := vfspath.Validate(sourcePath)
	if err != nil {
		return nil, NewCommandError("create_zip: invalid source: " + err.Error())
	}
	normalizedDst, err := vfspath.Validate(targetPath)
	if err != nil {
		return nil, NewCommandError("create_zip: invalid target: " + err.Error())
	}
	if !strings.HasSuffix(normalizedDst, ".zip") {
		return nil, NewCommandError("create_zip: target path must end with .zip extension")
	}

	// Check source exists.
	srcNode, err := s.repo.FindByPath(ctx, normalizedSrc)
	if err != nil {
		return nil, fmt.Errorf("create_zip: %w", err)
	}
	if srcNode == nil {
		return nil, NewCommandError(fmt.Sprintf("create_zip: %s: No such file or directory", normalizedSrc))
	}

	// Check target does not exist.
	existing, err := s.repo.FindByPath(ctx, normalizedDst)
	if err != nil {
		return nil, fmt.Errorf("create_zip: %w", err)
	}
	if existing != nil {
		return nil, NewCommandError(fmt.Sprintf("create_zip: cannot create '%s': File exists", normalizedDst))
	}

	// Ensure parent of target exists.
	dstParent := vfspath.Parent(normalizedDst)
	if dstParent != "/" {
		parentNode, err := s.repo.FindByPath(ctx, dstParent)
		if err != nil {
			return nil, fmt.Errorf("create_zip: %w", err)
		}
		if parentNode == nil || parentNode.Kind != domain.KindDirectory {
			return nil, NewCommandError(fmt.Sprintf("create_zip: cannot create '%s': No such file or directory", normalizedDst))
		}
	}

	// Collect nodes to zip.
	var nodesToZip []*repository.VFSNode

	if srcNode.Kind == domain.KindFile {
		nodesToZip = []*repository.VFSNode{srcNode}
	} else {
		descendants, err := s.repo.ListDescendants(ctx, normalizedSrc)
		if err != nil {
			return nil, fmt.Errorf("create_zip: %w", err)
		}
		nodesToZip = append(nodesToZip, srcNode)
		nodesToZip = append(nodesToZip, descendants...)
	}

	if len(nodesToZip) > MaxZipEntryCount {
		return nil, NewCommandError(fmt.Sprintf("create_zip: source contains %d entries (max %d)", len(nodesToZip), MaxZipEntryCount))
	}

	// Check total source bytes before building the zip in memory.
	var totalSourceBytes int64
	for _, node := range nodesToZip {
		totalSourceBytes += node.SizeBytes
		if node.ContentText != "" && node.SizeBytes == 0 {
			totalSourceBytes += int64(len(node.ContentText))
		}
	}
	if totalSourceBytes > MaxZipTotalSizeBytes {
		return nil, NewCommandError(fmt.Sprintf("create_zip: total source size %d exceeds limit %d", totalSourceBytes, MaxZipTotalSizeBytes))
	}

	// Build zip in memory, then store via blob.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	for _, node := range nodesToZip {
		relPath := computeZipRelPath(normalizedSrc, node)

		// Skip the source root container directory itself — it would produce
		// an absolute or empty zip entry name.
		if relPath == "" {
			continue
		}

		if node.Kind == domain.KindDirectory {
			_, err := zw.CreateHeader(&zip.FileHeader{
				Name:   relPath + "/",
				Method: zip.Store,
			})
			if err != nil {
				return nil, fmt.Errorf("create_zip: write header: %w", err)
			}
			continue
		}

		// Read file data.
		data, err := s.readNodeData(ctx, node)
		if err != nil {
			return nil, fmt.Errorf("create_zip: read %s: %w", node.AbsolutePath, err)
		}

		fh, err := zw.CreateHeader(&zip.FileHeader{
			Name:   relPath,
			Method: zip.Deflate,
		})
		if err != nil {
			return nil, fmt.Errorf("create_zip: write header: %w", err)
		}
		if _, err := fh.Write(data); err != nil {
			return nil, fmt.Errorf("create_zip: write entry: %w", err)
		}
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("create_zip: close: %w", err)
	}

	// Store zip via blob temp-upload/commit semantics.
	zipData := buf.Bytes()
	zipSize := int64(len(zipData))

	tempToken, err := s.blob.TempUpload(ctx, bytes.NewReader(zipData), zipSize)
	if err != nil {
		return nil, fmt.Errorf("create_zip: temp upload: %w", err)
	}

	key, err := s.blob.CommitTemp(ctx, tempToken)
	if err != nil {
		_ = s.blob.AbortTemp(ctx, tempToken)
		return nil, fmt.Errorf("create_zip: commit temp: %w", err)
	}

	blobRec := &repository.BlobRecord{
		StorageKey: key,
		SizeBytes:  zipSize,
		MIMEType:   "application/zip",
	}
	if err := s.repo.CreateBlob(ctx, blobRec); err != nil {
		_ = s.blob.Delete(ctx, key)
		return nil, fmt.Errorf("create_zip: create blob: %w", err)
	}

	// Create VFS node pointing to the zip blob.
	node := &repository.VFSNode{
		AbsolutePath: normalizedDst,
		Kind:         domain.KindFile,
		BlobID:       &blobRec.ID,
		SizeBytes:    zipSize,
		MIMEType:     "application/zip",
	}
	if err := s.repo.Create(ctx, node); err != nil {
		_ = s.repo.DeleteBlob(ctx, blobRec.ID)
		_ = s.blob.Delete(ctx, key)
		return nil, fmt.Errorf("create_zip: create node: %w", err)
	}

	return &ZipCreateResult{
		Summary:    "zip created",
		TargetPath: normalizedDst,
		SizeBytes:  zipSize,
	}, nil
}

// computeZipRelPath returns the relative path of a node within a zip archive
// based on the source root path.
func computeZipRelPath(srcRoot string, node *repository.VFSNode) string {
	if node.AbsolutePath == srcRoot {
		return node.Name
	}
	rel := strings.TrimPrefix(node.AbsolutePath, srcRoot)
	return strings.TrimPrefix(rel, "/")
}

// ExtractZip reads a zip file stored in the VFS and extracts its entries into
// the destination directory using safe extraction rules.
func (s *Service) ExtractZip(ctx context.Context, sourcePath, destDir string) (*ArchiveJobResult, error) {
	if err := s.checkLegacy(ctx, true, sourcePath, destDir); err != nil {
		return nil, NewCommandError("managed namespace access denied")
	}
	normalizedSrc, err := vfspath.Validate(sourcePath)
	if err != nil {
		return nil, NewCommandError("extract_zip: invalid source: " + err.Error())
	}
	normalizedDst, err := vfspath.Validate(destDir)
	if err != nil {
		return nil, NewCommandError("extract_zip: invalid destination: " + err.Error())
	}
	if !strings.HasSuffix(strings.ToLower(normalizedSrc), ".zip") {
		return nil, NewCommandError("extract_zip: source must be a .zip file")
	}

	srcNode, err := s.repo.FindByPath(ctx, normalizedSrc)
	if err != nil {
		return nil, fmt.Errorf("extract_zip: %w", err)
	}
	if srcNode == nil {
		return nil, NewCommandError(fmt.Sprintf("extract_zip: %s: No such file or directory", normalizedSrc))
	}
	if srcNode.Kind == domain.KindDirectory {
		return nil, NewCommandError(fmt.Sprintf("extract_zip: %s: Is a directory", normalizedSrc))
	}

	// Reject oversized source before loading into memory.
	if srcNode.SizeBytes > MaxZipTotalSizeBytes {
		return nil, NewCommandError(fmt.Sprintf("extract_zip: source size %d exceeds limit %d", srcNode.SizeBytes, MaxZipTotalSizeBytes))
	}

	// Read zip data from VFS.
	zipData, err := s.readNodeData(ctx, srcNode)
	if err != nil {
		return nil, fmt.Errorf("extract_zip: %w", err)
	}

	return s.extractZipReader(ctx, bytes.NewReader(zipData), int64(len(zipData)), normalizedDst)
}

// extractZipReader is shared by VFS-sourced data and disk-spooled uploads.
func (s *Service) extractZipReader(ctx context.Context, readerAt io.ReaderAt, size int64, destDir string) (*ArchiveJobResult, error) {
	if err := s.checkLegacy(ctx, true, destDir); err != nil {
		return nil, NewCommandError("managed namespace access denied")
	}
	zr, err := zip.NewReader(readerAt, size)
	if err != nil {
		return nil, NewCommandError(fmt.Sprintf("archive: invalid zip data: %v", err))
	}

	if len(zr.File) == 0 {
		return nil, NewCommandError("archive: zip contains no entries")
	}
	if len(zr.File) > MaxZipEntryCount {
		return nil, NewCommandError(fmt.Sprintf("archive: too many entries (%d, max %d)", len(zr.File), MaxZipEntryCount))
	}

	// Ensure destination directory exists.
	dstNode, err := s.repo.FindByPath(ctx, destDir)
	if err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	if dstNode == nil {
		return nil, NewCommandError(fmt.Sprintf("archive: %s: No such file or directory", destDir))
	}
	if dstNode.Kind != domain.KindDirectory {
		return nil, NewCommandError(fmt.Sprintf("archive: %s: Not a directory", destDir))
	}

	// Phase 1: validate every entry and build a parallel results slice.
	entries := make([]ArchiveEntryResult, len(zr.File))
	seen := make(map[string]bool)
	var totalUncompressed int64

	for i, f := range zr.File {
		raw := f.Name
		entries[i] = ArchiveEntryResult{Name: raw, Status: "ok"}

		// Safety: validate raw name before any normalization.
		// Reject empty, absolute, backslash, or dot-segment entries.
		if !isValidZipEntryName(raw) {
			entries[i].Status = "rejected"
			entries[i].Reason = "traversal"
			continue
		}

		// Normalize using POSIX path semantics (not OS-specific filepath).
		name := path.Clean(raw)

		// Skip operating-system metadata entries (macOS resource forks
		// and hidden system dirs, Windows thumbnails, Spotlight indexes,
		// Trashes, fsevents, AppleDouble files, etc.).
		if ignored, reason := IsIgnoredArchiveSystemEntry(name); ignored {
			entries[i].Status = "skipped"
			entries[i].Reason = reason
			continue
		}

		// Safety: reject symlinks (Unix mode bits in ExternalAttrs).
		if isZipSymlink(f) {
			entries[i].Status = "rejected"
			entries[i].Reason = "symlink"
			continue
		}

		// Safety: reject duplicate entry names (case-insensitive).
		lcName := strings.ToLower(name)
		if seen[lcName] {
			entries[i].Status = "rejected"
			entries[i].Reason = "duplicate"
			continue
		}
		seen[lcName] = true

		// Directories are created on demand in phase 2 — mark as ok.
		if f.FileInfo().IsDir() {
			continue
		}

		// Safety: max per-file claimed uncompressed bytes.
		if f.UncompressedSize64 > MaxZipEntrySizeBytes {
			entries[i].Status = "rejected"
			entries[i].Reason = "oversized"
			continue
		}
		if f.UncompressedSize64 > 0 {
			totalUncompressed += int64(f.UncompressedSize64)
		}
	}

	if totalUncompressed > MaxZipTotalSizeBytes {
		return &ArchiveJobResult{
			Summary: fmt.Sprintf("total uncompressed size %d exceeds limit %d", totalUncompressed, MaxZipTotalSizeBytes),
			Entries: entries,
		}, NewCommandError("archive: total uncompressed size exceeds limit")
	}

	// Phase 2: write entries that passed validation.
	var createdCount int
	for i, f := range zr.File {
		e := &entries[i]
		if e.Status != "ok" {
			continue
		}

		// Create directories.
		if f.FileInfo().IsDir() {
			name := path.Clean(f.Name)
			dirPath := destDir + "/" + name
			canonical, err := vfspath.Validate(dirPath)
			if err != nil {
				e.Status = "rejected"
				e.Reason = "invalid path"
				continue
			}
			if err := s.ensureDir(ctx, canonical); err != nil {
				e.Status = "rejected"
				e.Reason = "mkdir failed"
			}
			continue
		}

		name := path.Clean(f.Name)
		rawPath := destDir + "/" + name

		// Validate destination path and use the canonical result.
		filePath, err := vfspath.Validate(rawPath)
		if err != nil {
			e.Status = "rejected"
			e.Reason = "invalid path"
			continue
		}

		// Ensure parent directory exists.
		parentPath := vfspath.Parent(filePath)
		if err := s.ensureDir(ctx, parentPath); err != nil {
			e.Status = "rejected"
			e.Reason = "mkdir failed"
			continue
		}

		// Check if file already exists.
		existing, err := s.repo.FindByPath(ctx, filePath)
		if err != nil {
			e.Status = "rejected"
			e.Reason = "lookup failed"
			continue
		}
		if existing != nil {
			e.Status = "rejected"
			e.Reason = "file exists"
			continue
		}

		// Decompress entry into memory (bounded).
		rc, err := f.Open()
		if err != nil {
			e.Status = "rejected"
			e.Reason = "read failed"
			continue
		}

		entryData, err := io.ReadAll(io.LimitReader(rc, MaxZipEntrySizeBytes+1))
		rc.Close()
		if err != nil {
			e.Status = "rejected"
			e.Reason = "read failed"
			continue
		}
		if int64(len(entryData)) > MaxZipEntrySizeBytes {
			e.Status = "rejected"
			e.Reason = "oversized"
			continue
		}

		// Compression ratio check: decompressed size vs compressed entry size.
		// A tiny compressed entry that expands enormously is a zip bomb signal.
		if f.CompressedSize64 > 0 && int64(len(entryData)) > 0 {
			ratio := int64(len(entryData)) / int64(f.CompressedSize64)
			if ratio > MaxZipCompressionRatio {
				e.Status = "rejected"
				e.Reason = "compression ratio"
				continue
			}
		}

		// Store via blob or text depending on content type.
		if err := s.storeExtractedFile(ctx, filePath, entryData); err != nil {
			e.Status = "rejected"
			e.Reason = "store failed"
			continue
		}

		createdCount++
	}

	// Check for complete failure.
	if createdCount == 0 {
		return &ArchiveJobResult{
			Summary: "no entries extracted",
			Entries: entries,
		}, NewCommandError("archive: no entries were extracted")
	}

	return &ArchiveJobResult{
		Summary: fmt.Sprintf("%d entries extracted to %s", createdCount, destDir),
		Entries: entries,
	}, nil
}

// isValidZipEntryName validates raw zip entry names before cleaning. Rejects:
// empty names, absolute paths, backslash-containing names (non-POSIX), and
// any path segment that is exactly "." or ".." (traversal or dot-segment).
func isValidZipEntryName(raw string) bool {
	if raw == "" {
		return false
	}
	if strings.HasPrefix(raw, "/") {
		return false
	}
	if strings.Contains(raw, "\\") {
		return false
	}
	// Per-segment check: reject any segment that is "." or "..".
	for _, seg := range strings.Split(raw, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// isZipSymlink checks whether a zip FileHeader represents a Unix symlink.
func isZipSymlink(f *zip.File) bool {
	// Only relevant for Unix-created zips (creator version >= 3.0).
	if f.CreatorVersion>>8 < 3 {
		return false
	}
	mode := (f.ExternalAttrs >> 16) & 0xFFFF
	if mode == 0 {
		return false
	}
	return (mode & 0170000) == 0120000
}

// ensureDir creates a directory path if it doesn't exist.
func (s *Service) ensureDir(ctx context.Context, dirPath string) error {
	normalized, err := vfspath.Validate(dirPath)
	if err != nil {
		return err
	}
	if normalized == "/" {
		return nil
	}

	existing, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return err
	}
	if existing != nil {
		if existing.Kind != domain.KindDirectory {
			return fmt.Errorf("path exists but is not a directory")
		}
		return nil
	}

	// Create parent first.
	parentPath := vfspath.Parent(normalized)
	if err := s.ensureDir(ctx, parentPath); err != nil {
		return err
	}

	node := &repository.VFSNode{
		AbsolutePath: normalized,
		Kind:         domain.KindDirectory,
	}
	return s.repo.Create(ctx, node)
}

// storeFileAsBlob stores data as a blob and creates a VFS file node.
func (s *Service) storeFileAsBlob(ctx context.Context, filePath string, data []byte) error {
	tempToken, err := s.blob.TempUpload(ctx, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("temp upload: %w", err)
	}

	key, err := s.blob.CommitTemp(ctx, tempToken)
	if err != nil {
		_ = s.blob.AbortTemp(ctx, tempToken)
		return fmt.Errorf("commit temp: %w", err)
	}

	blobRec := &repository.BlobRecord{
		StorageKey: key,
		SizeBytes:  int64(len(data)),
		MIMEType:   detectMIMEType(filePath, data),
	}
	if err := s.repo.CreateBlob(ctx, blobRec); err != nil {
		_ = s.blob.Delete(ctx, key)
		return fmt.Errorf("create blob: %w", err)
	}

	node := &repository.VFSNode{
		AbsolutePath: filePath,
		Kind:         domain.KindFile,
		BlobID:       &blobRec.ID,
		SizeBytes:    int64(len(data)),
		MIMEType:     detectMIMEType(filePath, data),
	}
	if err := s.repo.Create(ctx, node); err != nil {
		_ = s.repo.DeleteBlob(ctx, blobRec.ID)
		_ = s.blob.Delete(ctx, key)
		return fmt.Errorf("create node: %w", err)
	}

	return nil
}

// storeFileAsText creates a VFS text file node with ContentText populated.
// No blob storage is used; the content lives in the VFS database row and is
// readable by read_file / grep.
func (s *Service) storeFileAsText(ctx context.Context, filePath string, data []byte) error {
	node := &repository.VFSNode{
		AbsolutePath: filePath,
		Kind:         domain.KindFile,
		ContentText:  string(data),
		SizeBytes:    int64(len(data)),
		MIMEType:     detectMIMEType(filePath, data),
	}
	return s.repo.Create(ctx, node)
}

// storeExtractedFile determines the storage strategy for an extracted zip entry.
// Text content (valid UTF-8, no NUL bytes) is stored as ContentText for
// read_file/grep compatibility. Binary content is stored via blob.
// Binary document formats (pdf, docx, odt, rtf, xlsx) attempt text extraction
// via the converter sidecar and store both the original blob bytes and the
// extracted DB text. Text-based document formats (md, txt, html, csv, etc.)
// that are already valid UTF-8 stay on the text-only light path.
func (s *Service) storeExtractedFile(ctx context.Context, filePath string, data []byte) error {
	fmt := archiveEntryFormat(filePath)

	// Binary document formats always go through extraction (blob + text).
	// Their headers may appear valid as UTF-8 (e.g., %PDF, PK\x03\x04, {\rt)
	// but they are binary files that need extraction to produce readable text.
	if isBinaryDocFormat(fmt) {
		return s.storeExtractedDocument(ctx, filePath, data, fmt)
	}

	// All other files: text or regular binary path.
	if isTextContent(data) {
		return s.storeFileAsText(ctx, filePath, data)
	}
	return s.storeFileAsBlob(ctx, filePath, data)
}

// archiveEntryFormat returns the lowercased file extension from a file path.
func archiveEntryFormat(filePath string) string {
	ext := strings.TrimPrefix(path.Ext(filePath), ".")
	return strings.ToLower(ext)
}

// binaryDocFormats are document formats that are stored as binary blobs and
// whose text must be extracted via the converter sidecar (pdftotext/pandoc).
// These files may have headers that are technically valid UTF-8 but are not
// human-readable plain text.
var binaryDocFormats = map[string]bool{
	"pdf": true, "docx": true, "odt": true, "rtf": true, "xlsx": true,
}

func isBinaryDocFormat(fmt string) bool {
	return binaryDocFormats[fmt]
}

// storeExtractedDocument attempts text extraction via the converter sidecar
// for a binary document file. It always stores the original bytes in blob
// storage and persists extracted text in ContentText when extraction succeeds.
// If extraction fails or the converter is unavailable, the blob is still
// stored (the file remains downloadable), but ContentText stays empty.
func (s *Service) storeExtractedDocument(ctx context.Context, filePath string, data []byte, docFmt string) error {
	// Store blob first — original bytes must always be preserved.
	tempToken, err := s.blob.TempUpload(ctx, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("temp upload: %w", err)
	}

	key, err := s.blob.CommitTemp(ctx, tempToken)
	if err != nil {
		_ = s.blob.AbortTemp(ctx, tempToken)
		return fmt.Errorf("commit temp: %w", err)
	}

	mime := detectMIMEType(filePath, data)

	blobRec := &repository.BlobRecord{
		StorageKey: key,
		SizeBytes:  int64(len(data)),
		MIMEType:   mime,
	}
	if err := s.repo.CreateBlob(ctx, blobRec); err != nil {
		_ = s.blob.Delete(ctx, key)
		return fmt.Errorf("create blob: %w", err)
	}

	// Attempt text extraction.
	extractedText := ""
	conv := s.converterClient()
	if conv != nil {
		req := converter.ExtractTextRequest{
			SourceData:   data,
			SourceFormat: docFmt,
		}
		resp, err := conv.ExtractText(ctx, req)
		if err == nil && resp != nil && len(resp.Data) > 0 {
			// Validate extracted text before persisting: must be valid UTF-8
			// with no NUL bytes, same safety check as regular text ingestion.
			if isTextContent(resp.Data) {
				extractedText = string(resp.Data)
			} else {
				slog.Warn("archive: extracted text failed safety validation, dropping",
					"path", filePath, "format", docFmt)
			}
		} else if err != nil {
			// Log extraction failure but don't block — blob is already stored.
			slog.Warn("archive: text extraction failed, storing without text",
				"path", filePath, "format", docFmt, "error", err)
		}
	}

	node := &repository.VFSNode{
		AbsolutePath: filePath,
		Kind:         domain.KindFile,
		BlobID:       &blobRec.ID,
		ContentText:  extractedText,
		SizeBytes:    int64(len(data)),
		MIMEType:     mime,
	}
	if err := s.repo.Create(ctx, node); err != nil {
		_ = s.repo.DeleteBlob(ctx, blobRec.ID)
		_ = s.blob.Delete(ctx, key)
		return fmt.Errorf("create node: %w", err)
	}

	return nil
}

// detectMIMEType returns a MIME type based on file extension.
// Falls back to application/octet-stream for binary or unknown types.
func detectMIMEType(filePath string, data []byte) string {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(filePath), "."))
	switch ext {
	case "txt", "md", "markdown":
		return "text/plain"
	case "html", "htm":
		return "text/html"
	case "css":
		return "text/css"
	case "js":
		return "application/javascript"
	case "json":
		return "application/json"
	case "xml":
		return "application/xml"
	case "csv":
		return "text/csv"
	case "tsv":
		return "text/tab-separated-values"
	case "log":
		return "text/plain"
	case "yaml", "yml":
		return "application/x-yaml"
	case "toml":
		return "application/toml"
	case "ini", "cfg", "conf":
		return "text/plain"
	case "svg":
		return "image/svg+xml"
	case "pdf":
		return "application/pdf"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case "odt":
		return "application/vnd.oasis.opendocument.text"
	case "rtf":
		return "application/rtf"
	case "xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case "zip":
		return "application/zip"
	default:
		if isTextContent(data) {
			return "text/plain"
		}
		return "application/octet-stream"
	}
}

// isTextContent returns true if data is valid UTF-8 text without NUL bytes.
// This is a conservative heuristic that keeps binary files in blob storage.
func isTextContent(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if bytes.Contains(data, []byte{0}) {
		return false
	}
	return utf8.Valid(data)
}

// StageUploadedZipBlob validates and stages an uploaded zip file to blob storage
// as a temp object (no commit). Returns the temp token for job-payload storage.
// The caller MUST clean up with AbortTemp after use (typically the worker after
// extraction, or the handler if job creation fails).
//
// Temp tokens are isolated per upload — identical zips do not share a key.
func (s *Service) StageUploadedZipBlob(ctx context.Context, data []byte) (string, error) {
	// Validate: check it's a valid zip.
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		return "", NewCommandError(fmt.Sprintf("archive: invalid zip data: %v", err))
	}

	tempToken, err := s.blob.TempUpload(ctx, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("archive: temp upload: %w", err)
	}

	return tempToken, nil
}

// ExtractZipFromBlob reads a temp-staged zip blob by its temp token, extracts it,
// and aborts the temp object. Used by the worker for upload-extract jobs.
// stagingToken must be the trusted, job-owned token returned by StageUploadedZipBlob.
// Cleanup always uses a fresh context so caller cancellation cannot block it.
func (s *Service) ExtractZipFromBlob(ctx context.Context, stagingToken, destDir string) (*ArchiveJobResult, error) {
	// Take responsibility for the job's staging object even if authorization fails.
	// Registering cleanup does not open the archive or access the destination.
	defer s.abortTempBestEffort(stagingToken)

	if err := s.checkLegacy(ctx, true, destDir); err != nil {
		return nil, NewCommandError("managed namespace access denied")
	}

	normalizedDst, err := vfspath.Validate(destDir)
	if err != nil {
		return nil, NewCommandError("upload_extract: invalid destination: " + err.Error())
	}

	// Read from temp object.
	rc, err := s.blob.Open(ctx, stagingToken)
	if err != nil {
		// Still return error; cleanup runs via defer above.
		return nil, fmt.Errorf("archive: open staging blob: %w", err)
	}
	defer rc.Close()

	// ZIP needs random access. Spool the bounded stream instead of repeatedly
	// growing and copying an archive-sized heap buffer, including for rejection.
	zipFile, size, err := spoolStagedArchive(ctx, rc)
	if err != nil {
		return nil, err
	}
	defer removeArchiveTemp(zipFile)

	// Extract.
	result, err := s.extractZipReader(ctx, zipFile, size, normalizedDst)

	return result, err
}

// abortTempBestEffort cleans up a temp blob token with a background context
// so caller cancellation does not prevent cleanup.
func (s *Service) abortTempBestEffort(token string) {
	bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.blob.AbortTemp(bgCtx, token); err != nil {
		slog.Error("archive: failed to abort staging temp", "token", token, "error", err)
	}
}

// WorkerDeps exposes the minimum dependencies needed by the archive worker.
type WorkerDeps struct {
	Repo repository.Repository
	Blob blob.Store
	Svc  *Service
}
