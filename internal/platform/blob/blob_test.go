package blob_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

type nullStore struct{}

func (n *nullStore) TempUpload(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "tmp/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/abc123", nil
}
func (n *nullStore) CommitTemp(ctx context.Context, token string) (string, error) {
	if err := n.AbortTemp(ctx, token); err != nil {
		return "", err
	}
	return "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil
}
func (n *nullStore) AbortTemp(_ context.Context, token string) error {
	if token == "" {
		return blob.ErrInvalidArgument
	}
	return nil
}
func (n *nullStore) Open(_ context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(nil)), nil
}
func (n *nullStore) Delete(_ context.Context, _ string) error { return nil }
func (n *nullStore) Ping(_ context.Context) error             { return nil }
func (n *nullStore) Put(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "key", nil
}
func (n *nullStore) Get(_ context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func TestNullStoreSatisfiesInterface(t *testing.T) {
	t.Parallel()
	var s blob.Store = &nullStore{}
	_ = s
}

func TestStoreInterfaceMethods(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &nullStore{}

	token, err := s.TempUpload(ctx, nil, 0)
	if err != nil {
		t.Errorf("TempUpload failed: %v", err)
	}
	if token != "tmp/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/abc123" {
		t.Errorf("unexpected token got %q", token)
	}

	key, err := s.CommitTemp(ctx, token)
	if err != nil {
		t.Errorf("CommitTemp failed: %v", err)
	}
	if key != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Errorf("unexpected key got %q", key)
	}

	if err := s.AbortTemp(ctx, token); err != nil {
		t.Errorf("AbortTemp failed: %v", err)
	}

	rc, err := s.Open(ctx, "k")
	if err != nil {
		t.Errorf("Open failed: %v", err)
	}
	if rc != nil {
		rc.Close()
	}

	if err := s.Delete(ctx, "k"); err != nil {
		t.Errorf("Delete failed: %v", err)
	}

	if err := s.Ping(ctx); err != nil {
		t.Errorf("Ping failed: %v", err)
	}

	pk, err := s.Put(ctx, nil, 0)
	if err != nil {
		t.Errorf("Put failed: %v", err)
	}
	if pk != "key" {
		t.Errorf("unexpected Put key got %q", pk)
	}

	grc, err := s.Get(ctx, "k")
	if err != nil {
		t.Errorf("Get failed: %v", err)
	}
	if grc != nil {
		grc.Close()
	}
}
