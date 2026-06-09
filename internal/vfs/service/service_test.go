package service_test

import (
	"context"
	"io"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

type stubRepo struct{}

func (r *stubRepo) Create(_ context.Context, _ *repository.VFSNode) error { return nil }
func (r *stubRepo) FindByPath(_ context.Context, _ string) (*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) Update(_ context.Context, _ *repository.VFSNode) error { return nil }
func (r *stubRepo) Delete(_ context.Context, _ string) error              { return nil }
func (r *stubRepo) MoveSubtree(_ context.Context, _, _ string) error      { return nil }
func (r *stubRepo) ListChildren(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	return nil, nil
}
func (r *stubRepo) ListDescendants(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	return nil, nil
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

type stubStore struct{}

func (s *stubStore) TempUpload(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "", nil
}
func (s *stubStore) CommitTemp(_ context.Context, _ string) (string, error) { return "", nil }
func (s *stubStore) AbortTemp(_ context.Context, _ string) error            { return nil }
func (s *stubStore) Open(_ context.Context, _ string) (io.ReadCloser, error) {
	return nil, nil
}
func (s *stubStore) Delete(_ context.Context, _ string) error { return nil }
func (s *stubStore) Ping(_ context.Context) error             { return nil }
func (s *stubStore) Put(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "", nil
}
func (s *stubStore) Get(_ context.Context, _ string) (io.ReadCloser, error) {
	return nil, nil
}

func TestNew_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	svc := service.New(&stubRepo{}, &stubStore{})
	if svc == nil {
		t.Fatal("New() returned nil")
	}
}

func TestStubSatisfiesBlobStore(t *testing.T) {
	t.Parallel()
	var s blob.Store = &stubStore{}
	_ = s
}

func TestStubSatisfiesRepository(t *testing.T) {
	t.Parallel()
	var r repository.Repository = &stubRepo{}
	_ = r
}
