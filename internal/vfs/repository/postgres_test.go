package repository_test

import (
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestNewPostgres_SatisfiesInterface(t *testing.T) {
	t.Parallel()
	var r repository.Repository = repository.NewPostgres(nil)
	_ = r
}

func TestPostgresConstructor_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	r := repository.NewPostgres(nil)
	if r == nil {
		t.Fatal("NewPostgres returned nil")
	}
}

func TestVFSNode_ZeroValue(t *testing.T) {
	t.Parallel()
	n := repository.VFSNode{
		ID:           "",
		AbsolutePath: "/tmp",
		Kind:         domain.KindFile,
	}
	if n.ID != "" {
		t.Error("zero ID should be empty string")
	}
	if n.BlobID != nil {
		t.Error("zero BlobID should be nil")
	}
}

func TestBlobRecord_Creation(t *testing.T) {
	t.Parallel()
	b := &repository.BlobRecord{
		StorageKey: "abc123",
		SizeBytes:  1024,
		MIMEType:   "text/plain",
	}
	if b.StorageKey != "abc123" {
		t.Error("StorageKey mismatch")
	}
	if b.SizeBytes != 1024 {
		t.Error("SizeBytes mismatch")
	}
	if b.MIMEType != "text/plain" {
		t.Error("MIMEType mismatch")
	}
	if b.ID != "" {
		t.Error("ID should be empty before creation")
	}
}
