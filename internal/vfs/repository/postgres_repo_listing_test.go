package repository

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestLockScope_InvalidPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.LockScope(context.Background(), "bad")
	if err == nil {
		t.Fatal("expected error for invalid path")
	}
}

func TestLockScope_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("SELECT 0")},
	}
	r := makeRepo(q)
	err := r.LockScope(context.Background(), "/a")
	if err != nil {
		t.Fatalf("LockScope failed: %v", err)
	}
}

func TestLockScope_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execErrs: []error{fmt.Errorf("db error")},
	}
	r := makeRepo(q)
	err := r.LockScope(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestListChildren_ParentNotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{nil},
	}
	r := makeRepo(q)
	_, err := r.ListChildren(context.Background(), "/nonexistent")
	if err == nil {
		t.Fatal("expected error for missing parent")
	}
}

func TestListChildren_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("node", "/node"),
		},
		queryRows: [][][]any{
			{
				{"uuid-1", "parent-id", "f1", "/a/f1", "root.s_61.s_6631", "file", "c1", nil, int64(3), "text/plain", nil, testTime, testTime},
				{"uuid-2", "parent-id", "f2", "/a/f2", "root.s_61.s_6632", "file", "c2", nil, int64(3), "text/plain", nil, testTime, testTime},
			},
		},
	}
	r := makeRepo(q)
	nodes, err := r.ListChildren(context.Background(), "/a")
	if err != nil {
		t.Fatalf("ListChildren failed: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 children, got %d", len(nodes))
	}
	if nodes[0].Name != "f1" {
		t.Errorf("expected f1, got %q", nodes[0].Name)
	}
}

func TestListChildren_QueryError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("node", "/node"),
		},
		queryErrs: []error{fmt.Errorf("query failed")},
	}
	r := makeRepo(q)
	_, err := r.ListChildren(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected query error")
	}
}

func TestListChildren_RowsIterationError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("a", "/a"),
		},
		queryRowsErr: fmt.Errorf("iteration error"),
	}
	r := makeRepo(q)
	_, err := r.ListChildren(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected rows iteration error")
	}
}

func TestListChildren_ScanRowError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("a", "/a"),
		},
		queryRows: [][][]any{
			{
				{int64(1), "pid", "a", "/a", "ltree", "file", "content", nil, int64(0), "text/plain", nil, testTime, testTime},
			},
		},
	}
	r := makeRepo(q)
	assertPanic(t, func() {
		r.ListChildren(context.Background(), "/a")
	})
}

func TestListDescendants_InvalidPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	_, err := r.ListDescendants(context.Background(), "bad")
	if err == nil {
		t.Fatal("expected error for invalid path")
	}
}

func TestListDescendants_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRows: [][][]any{
			{
				{"uuid-1", "parent-id", "c1", "/a/c1", "root.s_61.s_6331", "file", "", nil, int64(0), "text/plain", nil, testTime, testTime},
			},
		},
	}
	r := makeRepo(q)
	nodes, err := r.ListDescendants(context.Background(), "/a")
	if err != nil {
		t.Fatalf("ListDescendants failed: %v", err)
	}
	if len(nodes) != 1 {
		t.Fatalf("expected 1 descendant, got %d", len(nodes))
	}
}

func TestListDescendants_QueryError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryErrs: []error{fmt.Errorf("query failed")},
	}
	r := makeRepo(q)
	_, err := r.ListDescendants(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected query error")
	}
}

func TestListDescendants_IterationError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowsErr: fmt.Errorf("iteration error"),
	}
	r := makeRepo(q)
	_, err := r.ListDescendants(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected rows iteration error")
	}
}

func TestHasAnyDescendant_InvalidPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	_, err := r.HasAnyDescendant(context.Background(), "bad")
	if err == nil {
		t.Fatal("expected error for invalid path")
	}
}

func TestHasAnyDescendant_True(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{{true}},
	}
	r := makeRepo(q)
	exists, err := r.HasAnyDescendant(context.Background(), "/a")
	if err != nil {
		t.Fatalf("HasAnyDescendant failed: %v", err)
	}
	if !exists {
		t.Fatal("expected true for HasAnyDescendant")
	}
}

func TestHasAnyDescendant_False(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{{false}},
	}
	r := makeRepo(q)
	exists, err := r.HasAnyDescendant(context.Background(), "/a")
	if err != nil {
		t.Fatalf("HasAnyDescendant failed: %v", err)
	}
	if exists {
		t.Fatal("expected false for HasAnyDescendant")
	}
}

func TestHasAnyDescendant_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{fmt.Errorf("db error")},
	}
	r := makeRepo(q)
	_, err := r.HasAnyDescendant(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestListDescendantsBounded_InvalidPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	_, _, err := r.ListDescendantsBounded(context.Background(), "bad", 10)
	if err == nil {
		t.Fatal("expected error for invalid path")
	}
}
