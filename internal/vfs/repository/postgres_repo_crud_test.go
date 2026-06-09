package repository

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestCreate_EmptyPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Create(context.Background(), newNode("", domain.KindFile))
	if err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestCreate_InvalidKind(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Create(context.Background(), &VFSNode{AbsolutePath: "/test", Kind: "bad"})
	if err == nil {
		t.Fatal("expected error for invalid kind")
	}
}

func TestCreate_InvalidPath_DotSegment(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Create(context.Background(), newNode("/test/../file.txt", domain.KindFile))
	if err == nil {
		t.Fatal("expected error for path with ..")
	}
}

func TestCreate_InvalidPath_Relative(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Create(context.Background(), newNode("relative/path", domain.KindFile))
	if err == nil {
		t.Fatal("expected error for relative path")
	}
}

func TestCreate_SuccessRootLevel(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("", "/"),
			{"new-id", testTime, testTime},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	node := newNode("/newroot", domain.KindDirectory)
	err := r.Create(context.Background(), node)
	if err != nil {
		t.Fatalf("Create root-level node failed: %v", err)
	}
	if node.ID != "new-id" {
		t.Errorf("expected ID new-id, got %q", node.ID)
	}
}

func TestCreate_ParentNotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			nil,
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.Create(context.Background(), newNode("/a/file.txt", domain.KindFile))
	if err == nil {
		t.Fatal("expected error for missing parent")
	}
}

func TestCreate_ParentIsFile(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			fileScan("node", "/node"),
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.Create(context.Background(), newNode("/a/file.txt", domain.KindFile))
	if err == nil {
		t.Fatal("expected error for file parent")
	}
}

func TestCreate_FullSubdirTree(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("a", "/a"),
			{"child-id", testTime, testTime},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	node := newNode("/a/sub", domain.KindDirectory)
	err := r.Create(context.Background(), node)
	if err != nil {
		t.Fatalf("Create subdir failed: %v", err)
	}
	if node.ID != "child-id" {
		t.Errorf("expected child-id, got %q", node.ID)
	}
}

func TestCreate_DBErrorOnInsert(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("", "/"),
		},
		queryRowErrs: []error{nil, fmt.Errorf("insert failed")},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.Create(context.Background(), newNode("/a", domain.KindFile))
	if err == nil {
		t.Fatal("expected db error on insert")
	}
}

func TestCreate_LtreeError(t *testing.T) {
	t.Parallel()
	longSeg := "/" + strings.Repeat("x", 256)
	q := &fakeQuerier{}
	r := makeRepo(q)
	err := r.Create(context.Background(), newNode(longSeg, domain.KindFile))
	if err == nil {
		t.Fatal("expected ltree encoding error")
	}
}

func TestFindByPath_NotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{nil},
	}
	r := makeRepo(q)
	node, err := r.FindByPath(context.Background(), "/nonexistent")
	if err != nil {
		t.Fatalf("FindByPath returned error: %v", err)
	}
	if node != nil {
		t.Fatal("expected nil for not found")
	}
}

func TestFindByPath_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"uuid-1", "parent-id", "a", "/a", "root.s_61", "directory", "", nil, int64(0), "text/plain", nil, testTime, testTime},
		},
	}
	r := makeRepo(q)
	node, err := r.FindByPath(context.Background(), "/a")
	if err != nil {
		t.Fatalf("FindByPath failed: %v", err)
	}
	if node == nil {
		t.Fatal("expected node")
	}
	if node.AbsolutePath != "/a" {
		t.Errorf("expected /a, got %q", node.AbsolutePath)
	}
	if node.Kind != domain.KindDirectory {
		t.Errorf("expected directory, got %q", node.Kind)
	}
}

func TestFindByPath_InvalidPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	_, err := r.FindByPath(context.Background(), "not-absolute")
	if err == nil {
		t.Fatal("expected error for relative path")
	}
}

func TestFindByPath_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{fmt.Errorf("connection lost")},
	}
	r := makeRepo(q)
	_, err := r.FindByPath(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestFindByPath_DBErrorNonNoRows(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{fmt.Errorf("connection lost")},
	}
	r := makeRepo(q)
	_, err := r.FindByPath(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestFindByPath_WithChecksum(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"uuid-1", "parent-id", "a", "/a", "root.s_61", "file", "", nil, int64(0), "text/plain", "sha256hash", testTime, testTime},
		},
	}
	r := makeRepo(q)
	node, err := r.FindByPath(context.Background(), "/a")
	if err != nil {
		t.Fatalf("FindByPath failed: %v", err)
	}
	if node.Checksum != "sha256hash" {
		t.Errorf("expected sha256hash checksum, got %q", node.Checksum)
	}
}

func TestUpdate_EmptyID(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Update(context.Background(), &VFSNode{})
	if err == nil {
		t.Fatal("expected error for empty ID")
	}
}

func TestUpdate_NotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 0")},
	}
	r := makeRepo(q)
	err := r.Update(context.Background(), &VFSNode{ID: "missing", ContentText: "x"})
	if err == nil {
		t.Fatal("expected error for update not found")
	}
}

func TestUpdate_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 1")},
	}
	r := makeRepo(q)
	err := r.Update(context.Background(), &VFSNode{ID: "id1", ContentText: "updated", SizeBytes: 10})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
}

func TestUpdate_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execErrs: []error{fmt.Errorf("connection lost")},
	}
	r := makeRepo(q)
	err := r.Update(context.Background(), &VFSNode{ID: "id1", ContentText: "x"})
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestDelete_InvalidPath(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Delete(context.Background(), "relative")
	if err == nil {
		t.Fatal("expected error for relative path")
	}
}

func TestDelete_RootRejected(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	err := r.Delete(context.Background(), "/")
	if err == nil {
		t.Fatal("expected error for root deletion")
	}
}

func TestDelete_NotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("DELETE 0"),
		},
	}
	r := makeRepo(q)
	err := r.Delete(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected error for delete not found")
	}
}

func TestDelete_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("DELETE 3"),
		},
	}
	r := makeRepo(q)
	err := r.Delete(context.Background(), "/a")
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
}

func TestDelete_DBError(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execErrs: []error{fmt.Errorf("connection lost")},
	}
	r := makeRepo(q)
	err := r.Delete(context.Background(), "/a")
	if err == nil {
		t.Fatal("expected db error")
	}
}

func TestDelete_LtreeError(t *testing.T) {
	t.Parallel()
	longSeg := "/" + strings.Repeat("x", 256)
	q := &fakeQuerier{}
	r := makeRepo(q)
	err := r.Delete(context.Background(), longSeg)
	if err == nil {
		t.Fatal("expected ltree encoding error")
	}
}

func TestCreate_LocksPathAndAncestors(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("b", "/a/b"),
			{"new-id", testTime, testTime},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	node := newNode("/a/b/c/leaf.txt", domain.KindFile)
	err := r.Create(context.Background(), node)
	if err != nil {
		t.Fatalf("Create deep path failed: %v", err)
	}
	if q.execCalls != 4 {
		t.Errorf("expected 4 lock execs (path+3 ancestors), got %d", q.execCalls)
	}
}

func TestCreate_LocksRootLevelOnly(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("", "/"),
			{"new-id", testTime, testTime},
		},
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("SELECT 0"),
		},
	}
	r := makeRepo(q)
	err := r.Create(context.Background(), newNode("/top.txt", domain.KindFile))
	if err != nil {
		t.Fatalf("Create root-level failed: %v", err)
	}
	if q.execCalls != 1 {
		t.Errorf("expected 1 lock exec for root-level, got %d", q.execCalls)
	}
}

func TestValidateCreateInput_EmptyPath(t *testing.T) {
	t.Parallel()
	_, err := validateCreateInput(&VFSNode{})
	if err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestValidateCreateInput_InvalidKind(t *testing.T) {
	t.Parallel()
	_, err := validateCreateInput(&VFSNode{AbsolutePath: "/test", Kind: "bad"})
	if err == nil {
		t.Fatal("expected error for invalid kind")
	}
}

func TestValidateCreateInput_Valid(t *testing.T) {
	t.Parallel()
	normalized, err := validateCreateInput(newNode("/test/path", domain.KindFile))
	if err != nil {
		t.Fatalf("validateCreateInput failed: %v", err)
	}
	if normalized != "/test/path" {
		t.Errorf("expected /test/path, got %q", normalized)
	}
}

func TestAncestors_RootLevel(t *testing.T) {
	t.Parallel()
	a := ancestors("/file.txt")
	if len(a) != 0 {
		t.Errorf("expected 0 ancestors for root-level, got %d", len(a))
	}
}

func TestAncestors_Deep(t *testing.T) {
	t.Parallel()
	a := ancestors("/a/b/c/file.txt")
	expected := []string{"/a/b/c", "/a/b", "/a"}
	if len(a) != len(expected) {
		t.Fatalf("expected %d ancestors, got %d", len(expected), len(a))
	}
	for i, want := range expected {
		if a[i] != want {
			t.Errorf("ancestor[%d] = %q, want %q", i, a[i], want)
		}
	}
}
