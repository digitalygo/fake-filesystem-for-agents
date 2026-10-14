package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type archiveFaultFile struct {
	file       *os.File
	writeErr   error
	closeErr   error
	closeCalls int
}

func (f *archiveFaultFile) Name() string { return f.file.Name() }
func (f *archiveFaultFile) ReadAt(p []byte, off int64) (int, error) {
	return f.file.ReadAt(p, off)
}
func (f *archiveFaultFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.file.Write(p)
}
func (f *archiveFaultFile) Close() error {
	f.closeCalls++
	err := f.file.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

type archiveFailureReader struct{ err error }

func (r archiveFailureReader) Read([]byte) (int, error) { return 0, r.err }

type archiveCancelReader struct{ cancel context.CancelFunc }

func (r archiveCancelReader) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "partial bytes"), nil
}

func TestSpoolArchiveFailuresRemovePrivateFile(t *testing.T) {
	for _, mode := range []string{"success", "read", "write", "close", "cancelled", "cancel_during_read"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			file, err := os.CreateTemp(dir, "archive-*")
			if err != nil {
				t.Fatal(err)
			}
			fault := errors.New("injected " + mode + " failure")
			temp := &archiveFaultFile{file: file}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var src io.Reader = strings.NewReader("archive bytes")
			switch mode {
			case "read":
				src = io.MultiReader(strings.NewReader("partial"), archiveFailureReader{fault})
			case "write":
				temp.writeErr = fault
			case "close":
				temp.closeErr = fault
			case "cancelled":
				cancel()
			case "cancel_during_read":
				src = archiveCancelReader{cancel}
			}
			out, size, err := spoolArchiveTo(ctx, src, func() (archiveTempFile, error) { return temp, nil })
			if mode == "success" || mode == "close" {
				if err != nil || size != int64(len("archive bytes")) || out != temp {
					t.Fatalf("spool: file=%v size=%d err=%v", out, size, err)
				}
				data := make([]byte, size)
				if _, err := out.ReadAt(data, 0); err != nil || string(data) != "archive bytes" {
					t.Fatalf("random-access content changed: %q %v", data, err)
				}
				info, err := os.Stat(out.Name())
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("spool is not private: info=%v err=%v", info, err)
				}
				removeArchiveTemp(out)
			} else {
				wantErr := fault
				if strings.HasPrefix(mode, "cancel") {
					wantErr = context.Canceled
				}
				if out != nil || size != 0 || !errors.Is(err, wantErr) {
					t.Fatalf("spool: file=%v size=%d err=%v, want %v", out, size, err, wantErr)
				}
			}
			if temp.closeCalls != 1 {
				t.Fatalf("close calls=%d, want 1", temp.closeCalls)
			}
			if _, err := os.Stat(file.Name()); !os.IsNotExist(err) {
				t.Fatalf("spool survived cleanup: %v", err)
			}
		})
	}
}

func TestSpoolArchiveCreateFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", dir)
	file, size, err := spoolStagedArchive(context.Background(), strings.NewReader("data"))
	if file != nil || size != 0 || err == nil || !strings.Contains(err.Error(), "create staging spool") {
		t.Fatalf("file=%v size=%d err=%v", file, size, err)
	}
}

type archiveZeroReader struct{ read int64 }

func (r *archiveZeroReader) Read(p []byte) (int, error) {
	clear(p)
	r.read += int64(len(p))
	return len(p), nil
}

func TestSpoolArchiveExactSizeBoundaries(t *testing.T) {
	// Exercise the actual 600 MiB production limit, without changing either
	// existing memory-heavy boundary fixture or the extraction size constants.
	for _, extra := range []int64{0, 1, 10} {
		t.Run(strings.Repeat("+", int(extra))+"limit", func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			reader := &archiveZeroReader{}
			file, size, err := spoolStagedArchive(context.Background(), io.LimitReader(reader, MaxZipTotalSizeBytes+extra))
			if extra == 0 {
				if err != nil || size != MaxZipTotalSizeBytes || file == nil {
					t.Fatalf("exact limit rejected: size=%d err=%v", size, err)
				}
				last := []byte{1}
				if _, err := file.ReadAt(last, MaxZipTotalSizeBytes-1); err != nil || !bytes.Equal(last, []byte{0}) {
					t.Fatalf("last byte changed: %v %v", last, err)
				}
				removeArchiveTemp(file)
			} else if file != nil || size != 0 || err == nil || err.Error() != "archive: staged zip exceeds size limit" {
				t.Fatalf("oversized spool: file=%v size=%d err=%v", file, size, err)
			}
			wantRead := int64(MaxZipTotalSizeBytes)
			if extra > 0 {
				wantRead++
			}
			if reader.read != wantRead {
				t.Fatalf("read %d bytes, want %d", reader.read, wantRead)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 0 {
				t.Fatalf("temporary files survived: %v %v", files, err)
			}
		})
	}
}
