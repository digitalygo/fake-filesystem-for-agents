package managed

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

// Unexpected blob operations fail the managed denial test. Only staging and
// cleanup are allowed; the staged ZIP must never be opened for extraction.
type legacyArchiveBlob struct {
	blob.Store
	t          *testing.T
	staged     map[string][]byte
	sequence   int
	abortCalls int
}

func newLegacyArchiveBlob(t *testing.T) *legacyArchiveBlob {
	return &legacyArchiveBlob{t: t, staged: make(map[string][]byte)}
}

func (b *legacyArchiveBlob) TempUpload(_ context.Context, data io.Reader, size int64) (string, error) {
	content, err := io.ReadAll(data)
	if err != nil {
		return "", err
	}
	if int64(len(content)) != size {
		b.t.Fatal("staging size mismatch")
	}
	b.sequence++
	token := fmt.Sprintf("tmp/%x/%x", sha256.Sum256(content), b.sequence)
	b.staged[token] = content
	return token, nil
}

func (b *legacyArchiveBlob) Open(context.Context, string) (io.ReadCloser, error) {
	b.t.Fatal("managed denial opened the staged archive")
	return nil, nil
}

func (b *legacyArchiveBlob) AbortTemp(ctx context.Context, token string) error {
	if err := ctx.Err(); err != nil {
		b.t.Fatalf("staging cleanup inherited cancellation: %v", err)
	}
	if _, ok := b.staged[token]; !ok {
		b.t.Fatal("cleanup targeted an unknown staging token")
	}
	b.abortCalls++
	delete(b.staged, token)
	return nil
}

func stageLegacyArchive(t *testing.T, svc *service.Service) string {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	entry, err := writer.Create("denied.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = entry.Write([]byte("must not enter the managed namespace")); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	token, err := svc.StageUploadedZipBlob(ctx, data.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return token
}
