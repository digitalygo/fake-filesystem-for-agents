package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
			fileScan("a", "/a"),
			{[]string{"uuid-1"}},
			{true, false},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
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
			dirScan("a", "/a"),
			dirScan("b", "/b"),
			{[]string{"uuid-1", "uuid-2"}},
			{true, false},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 1"),
		},
	}
	r := makeRepo(q)
	err := r.MoveSubtree(context.Background(), "/a", "/b/renamed")
	if err != nil {
		t.Fatalf("MoveSubtree failed: %v", err)
	}
}

func TestMoveSubtree_RejectsUnfencedNode(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil, dirScan("a", "/a"),
			{[]string{"uuid-1", "uuid-2"}},
			{true, true}, // The move returned its root and at least one unfenced row.
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("UPDATE 3"),
		},
	}
	err := makeRepo(q).MoveSubtree(context.Background(), "/a", "/dst")
	if err == nil || !strings.Contains(err.Error(), "unfenced") {
		t.Fatalf("MoveSubtree error = %v, want unfenced node error", err)
	}
	if q.execCalls != 2 {
		t.Errorf("executed %d commands, want only the two advisory locks", q.execCalls)
	}
	for _, clause := range []string{"RETURNING id", "node_kind = 'directory' OR path_tree = $3", "WHERE requires_fence AND NOT EXISTS", "WHERE fenced.id = moved.id::text"} {
		if !strings.Contains(q.lastQueryRowSQL, clause) {
			t.Errorf("move verification SQL missing %q", clause)
		}
	}
	if len(q.lastQueryRowArgs) != 6 {
		t.Fatalf("move verification args = %v, want six arguments including fenced IDs", q.lastQueryRowArgs)
	}
	if ids, ok := q.lastQueryRowArgs[5].([]string); !ok || !slices.Equal(ids, []string{"uuid-1", "uuid-2"}) {
		t.Errorf("move verification fenced IDs = %v, want both locked IDs", q.lastQueryRowArgs[5])
	}
}

func TestMoveSubtree_NoRowsAffected(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil, dirScan("a", "/a"), dirScan("b", "/b"),
			{nil}, {false, false},
		},
	}
	err := makeRepo(q).MoveSubtree(context.Background(), "/a", "/b/c")
	if err == nil || !strings.Contains(err.Error(), "source root not moved") {
		t.Fatalf("MoveSubtree error = %v, want source root not moved", err)
	}
}

func TestMoveSubtree_UpdateError(t *testing.T) {
	t.Parallel()
	updateErr := errors.New("db error")
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil, dirScan("a", "/a"), dirScan("b", "/b"), {[]string{"uuid-1"}},
		},
		queryRowErrs: []error{nil, nil, nil, nil, updateErr},
	}
	err := makeRepo(q).MoveSubtree(context.Background(), "/a", "/b/c")
	if !errors.Is(err, updateErr) {
		t.Fatalf("MoveSubtree error = %v, want %v", err, updateErr)
	}
}

func TestMoveSubtree_DestinationParentFenceError(t *testing.T) {
	t.Parallel()
	fenceErr := errors.New("parent row lock canceled")
	q := &fakeQuerier{
		queryRowVals: [][]any{nil, dirScan("a", "/a")},
		queryRowErrs: []error{nil, nil, fenceErr},
	}
	err := makeRepo(q).MoveSubtree(context.Background(), "/a", "/b/c")
	if !errors.Is(err, fenceErr) {
		t.Fatalf("MoveSubtree error = %v, want %v", err, fenceErr)
	}
	if !strings.Contains(q.lastQueryRowSQL, "n.absolute_path = $1") || !strings.Contains(q.lastQueryRowSQL, "FOR SHARE OF n") || len(q.lastQueryRowArgs) != 1 || q.lastQueryRowArgs[0] != "/b" {
		t.Fatalf("parent fence must share-lock the exact destination parent, got %q with args %v", q.lastQueryRowSQL, q.lastQueryRowArgs)
	}
}

func TestMoveSubtree_ParentUpdateError(t *testing.T) {
	t.Parallel()
	parentErr := fmt.Errorf("parent update failed")
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil, dirScan("a", "/a"), dirScan("b", "/b"),
			{[]string{"uuid-1"}}, {true, false},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
		execErrs: []error{nil, nil, nil, parentErr},
	}
	err := makeRepo(q).MoveSubtree(context.Background(), "/a", "/b/c")
	if !errors.Is(err, parentErr) || !strings.Contains(q.lastExecSQL, "SET parent_id") {
		t.Fatalf("MoveSubtree error = %v after %q, want parent update failure", err, q.lastExecSQL)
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
