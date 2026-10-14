package service

import (
	"context"
	"fmt"
	"io"
	"os"
)

// spoolStagedArchive retains at most the archive limit plus one sentinel byte
// on disk, using a fixed-size copy buffer. The caller owns cleanup on success.
// os.CreateTemp creates a private (0600), unique file in the configured temp dir.
func spoolStagedArchive(ctx context.Context, src io.Reader) (archiveTempFile, int64, error) {
	return spoolArchiveTo(ctx, src, func() (archiveTempFile, error) {
		return os.CreateTemp("", "ffs-archive-*")
	})
}

// The per-call factory keeps storage failures testable without mutable globals.
func spoolArchiveTo(ctx context.Context, src io.Reader, create func() (archiveTempFile, error)) (archiveTempFile, int64, error) {
	file, err := create()
	if err != nil {
		return nil, 0, fmt.Errorf("archive: create staging spool: %w", err)
	}
	size, err := io.Copy(file, io.LimitReader(archiveContextReader{ctx, src}, MaxZipTotalSizeBytes+1))
	if err != nil {
		removeArchiveTemp(file)
		return nil, 0, fmt.Errorf("archive: read staging blob: %w", err)
	}
	if size > MaxZipTotalSizeBytes {
		removeArchiveTemp(file)
		return nil, 0, NewCommandError("archive: staged zip exceeds size limit")
	}
	return file, size, nil
}

type archiveTempFile interface {
	io.ReaderAt
	io.Writer
	io.Closer
	Name() string
}

func removeArchiveTemp(file archiveTempFile) {
	_ = file.Close()
	_ = os.Remove(file.Name())
}

type archiveContextReader struct {
	ctx context.Context
	src io.Reader
}

func (r archiveContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}
