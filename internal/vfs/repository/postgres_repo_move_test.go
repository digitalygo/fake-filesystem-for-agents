package repository

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestMoveSubtree_InvalidSrc(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.MoveSubtree(context.Background(), "bad", "/dst")
	if err == nil {
		t.Fatal("expected error for invalid src")
	}
}

func TestMoveSubtree_InvalidDst(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.MoveSubtree(context.Background(), "/a", "bad")
	if err == nil {
		t.Fatal("expected error for invalid dst")
	}
}

func TestMoveSubtree_Root(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.MoveSubtree(context.Background(), "/", "/dst")
	if err == nil {
		t.Fatal("expected error for moving root")
	}
}

func TestMoveSubtree_SamePath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.MoveSubtree(context.Background(), "/a", "/a")
	if err == nil {
		t.Fatal("expected error for same src/dst")
	}
}

func TestMoveSubtree_DstInsideSrc(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.MoveSubtree(context.Background(), "/a", "/a/b")
	if err == nil {
		t.Fatal("expected error for dst inside src")
	}
}

func TestMoveSubtree_DeepOwnDescendant(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.MoveSubtree(context.Background(), "/a", "/a/b/c/d")
	if err == nil {
		t.Fatal("expected error for deep descendant inside src")
	}
}

func TestMoveSubtree_DstInsideSrc_NonRootParent(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a/b", "/a/b/sub")
	if err == nil {
		t.Fatal("expected dst inside src error")
	}
}

func TestMoveSubtree_DstExists(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/dst")
	if err == nil {
		t.Fatal("expected error for existing dst")
	}
}

func TestMoveSubtree_SrcNotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil, nil,
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/dst")
	if err == nil {
		t.Fatal("expected error for missing src")
	}
}

func TestMoveSubtree_DstParentNotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
			nil,
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/c")
	if err == nil {
		t.Fatal("expected error for missing dst parent")
	}
}

func TestMoveSubtree_DstParentIsFile(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
			fileScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/c")
	if err == nil {
		t.Fatal("expected error for file parent")
	}
}

func TestMoveSubtree_SuccessRootParent(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 3"),
			pgconn.NewCommandTag("UPDATE 1"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/dst")
	if err != nil {
		t.Fatalf("MoveSubtree failed: %v", err)
	}
}

func TestMoveSubtree_SuccessToSubdir(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
			dirScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 5"),
			pgconn.NewCommandTag("UPDATE 1"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/renamed")
	if err != nil {
		t.Fatalf("MoveSubtree failed: %v", err)
	}
}

func TestMoveSubtree_NoRowsAffected(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
			dirScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 0"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/c")
	if err == nil {
		t.Fatal("expected error for no rows moved")
	}
}

func TestMoveSubtree_ExecError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
			dirScan("node", "/node"),
		},
		execErrs: []error{nil, nil, nil, fmt.Errorf("db error")},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/c")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestMoveSubtree_SecondExecError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
			dirScan("node", "/node"),
			dirScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 5"),
		},
		execErrs: []error{nil, nil, nil, nil, fmt.Errorf("parent update failed")},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/c")
	if err == nil {
		t.Fatal("expected error on second exec")
	}
}

func TestMoveSubtree_LtreeErrorSrc(t *testing.T) {
	t.Parallel()
	longSeg := "/" + strings.Repeat("x", 256)
	q := &fakeQuerier{}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), longSeg, "/dst")
	if err == nil {
		t.Fatal("expected ltree encoding error for src")
	}
}

func TestMoveSubtree_LtreeErrorDst(t *testing.T) {
	t.Parallel()
	longSeg := "/" + strings.Repeat("x", 256)
	q := &fakeQuerier{}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/src", longSeg)
	if err == nil {
		t.Fatal("expected ltree encoding error for dst")
	}
}
