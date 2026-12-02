package repository_test

import (
	"context"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

type stubRepo struct{}

func (r *stubRepo) Create(_ context.Context, _ *repository.VFSNode) error { return nil }
func (r *stubRepo) FindByPath(_ context.Context, _ string) (*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) Update(_ context.Context, _ *repository.VFSNode) error { return nil }
func (r *stubRepo) UpdateFileAtPath(_ context.Context, _ *repository.VFSNode, _ string) error {
	return nil
}
func (r *stubRepo) Delete(_ context.Context, _ string) error { return nil }
func (r *stubRepo) DeleteFile(_ context.Context, _ string) (*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) MoveSubtree(_ context.Context, _, _ string) error { return nil }
func (r *stubRepo) ListChildren(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) ListDescendants(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) ListDescendantsBounded(_ context.Context, _ string, _ int) ([]*repository.VFSNode, bool, error) {
	return nil, false, nil
}
func (r *stubRepo) HasAnyDescendant(_ context.Context, _ string) (bool, error) { return false, nil }
func (r *stubRepo) Root(_ context.Context) (*repository.VFSNode, error)        { return nil, nil }
func (r *stubRepo) CreateBlob(_ context.Context, _ *repository.BlobRecord) error {
	return nil
}
func (r *stubRepo) FindBlob(_ context.Context, _ string) (*repository.BlobRecord, error) {
	return nil, nil
}
func (r *stubRepo) DeleteBlob(_ context.Context, _ string) error { return nil }
func (r *stubRepo) LockScope(_ context.Context, _ string) error  { return nil }
func (r *stubRepo) Ping(_ context.Context) error                 { return nil }
func (r *stubRepo) BeginTx(_ context.Context) (repository.Tx, error) {
	return nil, nil
}

func TestVFSNode_FieldsExist(t *testing.T) {
	t.Parallel()
	n := repository.VFSNode{
		ID:           "abc",
		AbsolutePath: "/home/test.txt",
		Kind:         domain.KindFile,
	}
	if n.ID != "abc" {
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
	node := &repository.VFSNode{AbsolutePath: "/test", Kind: domain.KindFile}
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

func TestBlobRecord_FieldsExist(t *testing.T) {
	t.Parallel()
	b := repository.BlobRecord{
		ID:         "abc",
		StorageKey: "key123",
		SizeBytes:  42,
	}
	if b.ID != "abc" {
		t.Error("ID field missing")
	}
	if b.StorageKey != "key123" {
		t.Error("StorageKey field missing")
	}
	if b.SizeBytes != 42 {
		t.Error("SizeBytes field missing")
	}
}
