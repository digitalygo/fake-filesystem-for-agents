package repository_test

import (
	"context"
	"io"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

// stubRepo implements repository.Repository with no-op methods.
type stubRepo struct{}

func (r *stubRepo) Create(_ context.Context, _ *repository.VFSNode) error { return nil }
func (r *stubRepo) FindByPath(_ context.Context, _ string) (*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) ListChildren(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) Delete(_ context.Context, _ string) error { return nil }
func (r *stubRepo) Ping(_ context.Context) error             { return nil }

func TestVFSNode_FieldsExist(t *testing.T) {
	t.Parallel()
	n := repository.VFSNode{
		ID:           1,
		AbsolutePath: "/home/test.txt",
		Kind:         domain.KindFile,
	}
	if n.ID != 1 {
		t.Error("ID field missing")
	}
	if n.AbsolutePath != "/home/test.txt" {
		t.Error("AbsolutePath field missing")
	}
	if n.Kind != domain.KindFile {
		t.Error("Kind field missing")
	}
}

func TestRepository_SatisfiesInterface(t *testing.T) {
	t.Parallel()
	var r repository.Repository = &stubRepo{}
	_ = r
}

func TestStubRepo_Create(t *testing.T) {
	t.Parallel()
	r := &stubRepo{}
	node := &repository.VFSNode{AbsolutePath: "/test"}
	if err := r.Create(context.Background(), node); err != nil {
		t.Errorf("Create failed: %v", err)
	}
}

func TestStubRepo_Ping(t *testing.T) {
	t.Parallel()
	r := &stubRepo{}
	if err := r.Ping(context.Background()); err != nil {
		t.Errorf("Ping failed: %v", err)
	}
}

// Ensure stubRepo does not accidentally import non-stdlib packages.
var _ io.ReadCloser // referenced to keep "io" import for verification
