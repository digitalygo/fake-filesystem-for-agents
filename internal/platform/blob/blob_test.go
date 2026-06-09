package blob_test

import (
	"context"
	"io"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

// nullStore implements blob.Store with no-op methods for testing.
type nullStore struct{}

func (n *nullStore) Put(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "key", nil
}
func (n *nullStore) Get(_ context.Context, _ string) (io.ReadCloser, error) {
	return nil, nil
}
func (n *nullStore) Delete(_ context.Context, _ string) error { return nil }
func (n *nullStore) Ping(_ context.Context) error             { return nil }

func TestNullStoreSatisfiesInterface(t *testing.T) {
	t.Parallel()
	var s blob.Store = &nullStore{}
	_ = s
}

func TestStoreInterfaceMethods(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &nullStore{}

	key, err := s.Put(ctx, nil, 0)
	if err != nil {
		t.Errorf("Put failed: %v", err)
	}
	if key != "key" {
		t.Errorf("expected key 'key', got %q", key)
	}

	if err := s.Delete(ctx, "k"); err != nil {
		t.Errorf("Delete failed: %v", err)
	}

	if err := s.Ping(ctx); err != nil {
		t.Errorf("Ping failed: %v", err)
	}
}
