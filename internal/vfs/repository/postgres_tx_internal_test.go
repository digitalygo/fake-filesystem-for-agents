package repository

import (
	"context"
	"fmt"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestBeginTx_NilPool(t *testing.T) {
	t.Parallel()
	r := &postgresRepo{q: &fakeQuerier{}}
	tx, err := r.BeginTx(context.Background())
	if err == nil {
		t.Fatal("expected error from nil pool BeginTx")
	}
	_ = tx
}

func TestPostgresTx_Root_FindByPath_Delete(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("", "/"),
			dirScan("a", "/a"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("DELETE 1"),
		},
	}
	tx := &postgresTx{q: q}

	node, err := tx.Root(context.Background())
	if err != nil {
		t.Fatalf("tx.Root failed: %v", err)
	}
	if node == nil {
		t.Fatal("tx.Root returned nil")
	}

	node2, err := tx.FindByPath(context.Background(), "/a")
	if err != nil {
		t.Fatalf("tx.FindByPath failed: %v", err)
	}
	if node2 == nil {
		t.Fatal("tx.FindByPath returned nil")
	}

	if err := tx.Delete(context.Background(), "/a"); err != nil {
		t.Fatalf("tx.Delete failed: %v", err)
	}
}

func TestPostgresTx_Create_Update(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("", "/"),
			{"new-id", testTime, testTime},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 1"),
		},
	}
	tx := &postgresTx{q: q}

	node := newNode("/newfile", domain.KindFile)
	if err := tx.Create(context.Background(), node); err != nil {
		t.Fatalf("tx.Create failed: %v", err)
	}

	if err := tx.Update(context.Background(), &VFSNode{ID: "id1", ContentText: "x"}); err != nil {
		t.Fatalf("tx.Update failed: %v", err)
	}
}

func TestPostgresTx_ListChildren_ListDescendants(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("a", "/a"),
		},
		queryRows: [][][]any{
			{
				{"uuid-1", "pid", "c1", "/a/c1", "root.s_61.s_6331", "file", "", nil, int64(0), "text/plain", nil, testTime, testTime},
			},
			{
				{"uuid-2", "pid", "c2", "/a/c2", "root.s_61.s_6332", "file", "", nil, int64(0), "text/plain", nil, testTime, testTime},
			},
		},
	}
	tx := &postgresTx{q: q}

	children, err := tx.ListChildren(context.Background(), "/a")
	if err != nil {
		t.Fatalf("tx.ListChildren failed: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("expected 1 child, got %d", len(children))
	}

	descendants, err := tx.ListDescendants(context.Background(), "/a")
	if err != nil {
		t.Fatalf("tx.ListDescendants failed: %v", err)
	}
	if len(descendants) != 1 {
		t.Fatalf("expected 1 descendant, got %d", len(descendants))
	}
}

func TestPostgresTx_HasAnyDescendant(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{{false}},
	}
	tx := &postgresTx{q: q}

	has, err := tx.HasAnyDescendant(context.Background(), "/a")
	if err != nil {
		t.Fatalf("tx.HasAnyDescendant failed: %v", err)
	}
	if has {
		t.Fatal("expected has=false")
	}
}

func TestPostgresTx_BeginTx_Nested(t *testing.T) {
	t.Parallel()
	tx := &postgresTx{}
	_, err := tx.BeginTx(context.Background())
	if err == nil {
		t.Fatal("expected nested tx error")
	}
}

func TestPostgresTx_CreateBlob_FindBlob_DeleteBlob(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"blob-tx", testTime, testTime},
			{"blob-1", "key123", int64(42), "text/plain", "abc123", testTime, testTime},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("DELETE 1"),
		},
	}
	tx := &postgresTx{q: q}

	b := blobRec("key-tx")
	if err := tx.CreateBlob(context.Background(), b); err != nil {
		t.Fatalf("tx.CreateBlob failed: %v", err)
	}
	if b.ID != "blob-tx" {
		t.Errorf("expected blob-tx, got %q", b.ID)
	}

	found, err := tx.FindBlob(context.Background(), "blob-1")
	if err != nil {
		t.Fatalf("tx.FindBlob failed: %v", err)
	}
	if found == nil {
		t.Fatal("expected blob record")
	}
	if found.Checksum != "abc123" {
		t.Errorf("expected abc123 checksum, got %q", found.Checksum)
	}

	if err := tx.DeleteBlob(context.Background(), "blob-1"); err != nil {
		t.Fatalf("tx.DeleteBlob failed: %v", err)
	}
}

func TestPostgresTx_MoveSubtree_LockScope(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("a", "/a"),
			{[]string{"uuid-1", "uuid-2"}},
			{true, false},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 1"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	tx := &postgresTx{q: q}

	if err := tx.MoveSubtree(context.Background(), "/a", "/dst"); err != nil {
		t.Fatalf("tx.MoveSubtree failed: %v", err)
	}

	if err := tx.LockScope(context.Background(), "/a"); err != nil {
		t.Fatalf("tx.LockScope failed: %v", err)
	}
}

func TestPostgresTx_Delete_RootRejected(t *testing.T) {
	t.Parallel()
	tx := &postgresTx{q: &fakeQuerier{}}
	err := tx.Delete(context.Background(), "/")
	if err == nil {
		t.Fatal("expected root delete rejection in tx")
	}
}

func TestPostgresTx_MoveSubtree_DeepOwnDescendant(t *testing.T) {
	t.Parallel()
	tx := &postgresTx{q: &fakeQuerier{}}
	err := tx.MoveSubtree(context.Background(), "/a", "/a/b/c")
	if err == nil {
		t.Fatal("expected deep descendant rejection in tx")
	}
}

func TestPostgresTx_ListDescendantsBounded(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRows: [][][]any{
			{
				{"uuid-1", "pid", "f1", "/a/f1", "root.s_61.s_6631", "file", "", nil, int64(0), "text/plain", nil, testTime, testTime},
			},
		},
	}
	tx := &postgresTx{q: q}

	nodes, truncated, err := tx.ListDescendantsBounded(context.Background(), "/a", 10)
	if err != nil {
		t.Fatalf("tx.ListDescendantsBounded failed: %v", err)
	}
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(nodes))
	}
	if truncated {
		t.Fatal("expected truncated=false")
	}
}

func TestPostgresTx_Create_InvalidPath(t *testing.T) {
	t.Parallel()
	tx := &postgresTx{q: &fakeQuerier{}}
	// Empty path should fail validation.
	err := tx.Create(context.Background(), newNode("", domain.KindFile))
	if err == nil {
		t.Fatal("expected error for empty path in tx.Create")
	}
}

func TestPostgresTx_Delete_EmptyPath(t *testing.T) {
	t.Parallel()
	tx := &postgresTx{q: &fakeQuerier{}}
	err := tx.Delete(context.Background(), "")
	if err == nil {
		t.Fatal("expected error for empty path in tx.Delete")
	}
}

func TestPostgresTx_LockScope_InvalidPath(t *testing.T) {
	t.Parallel()
	tx := &postgresTx{q: &fakeQuerier{}}
	err := tx.LockScope(context.Background(), "")
	if err == nil {
		t.Fatal("expected error for invalid path in tx.LockScope")
	}
}

func TestPostgresTx_MoveSubtree_LockError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execErrs: []error{fmt.Errorf("lock error")},
	}
	tx := &postgresTx{q: q}
	err := tx.MoveSubtree(context.Background(), "/a", "/b")
	if err == nil {
		t.Fatal("expected lock error in tx.MoveSubtree")
	}
}
