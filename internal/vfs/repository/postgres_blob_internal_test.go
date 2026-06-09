package repository

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestCreateBlob_EmptyKey(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.CreateBlob(context.Background(), &BlobRecord{})
	if err == nil {
		t.Fatal("expected error for empty storage key")
	}
}

func TestCreateBlob_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"blob-1", testTime, testTime},
		},
	}
	r := makeRepo(q)
	b := blobRec("key123")
	err := r.CreateBlob(context.Background(), b)
	if err != nil {
		t.Fatalf("CreateBlob failed: %v", err)
	}
	if b.ID != "blob-1" {
		t.Errorf("expected blob-1, got %q", b.ID)
	}
}

func TestFindBlob_NotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{nil},
	}
	r := makeRepo(q)
	b, err := r.FindBlob(context.Background(), "missing")
	if err != nil {
		t.Fatalf("FindBlob returned error: %v", err)
	}
	if b != nil {
		t.Fatal("expected nil for not found")
	}
}

func TestFindBlob_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"blob-1", "key123", int64(42), "text/plain", nil, testTime, testTime},
		},
	}
	r := makeRepo(q)
	b, err := r.FindBlob(context.Background(), "blob-1")
	if err != nil {
		t.Fatalf("FindBlob failed: %v", err)
	}
	if b == nil {
		t.Fatal("expected blob record")
	}
	if b.StorageKey != "key123" {
		t.Errorf("expected key123, got %q", b.StorageKey)
	}
}

func TestFindBlob_WithChecksum(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"blob-1", "key123", int64(42), "text/plain", "abc123", testTime, testTime},
		},
	}
	r := makeRepo(q)
	b, err := r.FindBlob(context.Background(), "blob-1")
	if err != nil {
		t.Fatalf("FindBlob failed: %v", err)
	}
	if b.Checksum != "abc123" {
		t.Errorf("expected abc123 checksum, got %q", b.Checksum)
	}
}

func TestFindBlob_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{fmt.Errorf("db error")},
	}
	r := makeRepo(q)
	_, err := r.FindBlob(context.Background(), "blob-1")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestDeleteBlob_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("DELETE 1")},
	}
	r := makeRepo(q)
	err := r.DeleteBlob(context.Background(), "blob-1")
	if err != nil {
		t.Fatalf("DeleteBlob failed: %v", err)
	}
}

func TestDeleteBlob_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execErrs: []error{fmt.Errorf("db error")},
	}
	r := makeRepo(q)
	err := r.DeleteBlob(context.Background(), "blob-1")
	if err == nil {
		t.Fatal("expected db error")
	}
}
