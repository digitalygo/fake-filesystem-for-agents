package repository

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDeleteFile_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"uuid-1", string(domain.KindFile)},
			{false},
			{"uuid-1", "/dir/file.txt"},
		},
	}
	r := makeRepo(q)
	node, err := r.DeleteFile(context.Background(), "/dir/file.txt")
	if err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if node == nil || node.AbsolutePath != "/dir/file.txt" {
		t.Fatalf("deleted node = %+v", node)
	}
	if node.ID != "uuid-1" {
		t.Errorf("deleted ID = %q, want uuid-1", node.ID)
	}
	if !strings.Contains(q.lastQueryRowSQL, "node_kind = 'file'") {
		t.Errorf("DELETE SQL missing kind predicate: %s", q.lastQueryRowSQL)
	}
	if !strings.Contains(q.lastQueryRowSQL, "WHERE id = $1 AND absolute_path = $2") {
		t.Errorf("DELETE SQL missing absolute_path predicate: %s", q.lastQueryRowSQL)
	}
	if !strings.Contains(q.lastQueryRowSQL, "RETURNING id, absolute_path") {
		t.Errorf("DELETE SQL must use minimal RETURNING id, absolute_path: %s", q.lastQueryRowSQL)
	}
	if strings.Contains(q.lastQueryRowSQL, "content_text") {
		t.Errorf("DELETE SQL must not return content_text: %s", q.lastQueryRowSQL)
	}
	if strings.Contains(q.lastQueryRowSQL, "path_tree <@") {
		t.Errorf("DELETE SQL must not be a subtree delete: %s", q.lastQueryRowSQL)
	}
}

func TestDeleteFile_NotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{nil},
	}
	r := makeRepo(q)
	_, err := r.DeleteFile(context.Background(), "/dir/missing.txt")
	if !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("err = %v, want ErrFileNotFound", err)
	}
}

func TestDeleteFile_IsDirectory(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{{"uuid-dir", string(domain.KindDirectory)}},
	}
	r := makeRepo(q)
	_, err := r.DeleteFile(context.Background(), "/dir")
	if !errors.Is(err, ErrIsDirectory) {
		t.Fatalf("err = %v, want ErrIsDirectory", err)
	}
}

func TestDeleteFile_HasChildrenFailClosed(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"uuid-1", string(domain.KindFile)},
			{true},
		},
	}
	r := makeRepo(q)
	_, err := r.DeleteFile(context.Background(), "/dir/file.txt")
	if err == nil {
		t.Fatal("DeleteFile with linked children must fail closed")
	}
	if strings.Contains(q.lastQueryRowSQL, "DELETE FROM") {
		t.Errorf("DeleteFile must not execute DELETE when children exist: %s", q.lastQueryRowSQL)
	}
}

func TestDeleteFile_ManagedDenied(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{&pgconn.PgError{Code: "42501", Message: "managed namespace requires structured access"}},
	}
	r := makeRepo(q)
	_, err := r.DeleteFile(context.Background(), "/dir/file.txt")
	if !errors.Is(err, ErrManagedDenied) {
		t.Fatalf("err = %v, want ErrManagedDenied", err)
	}
}

func TestDeleteFile_Generic42501NotManagedDenied(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{&pgconn.PgError{Code: "42501", Message: "permission denied for table vfs_nodes"}},
	}
	r := makeRepo(q)
	_, err := r.DeleteFile(context.Background(), "/dir/file.txt")
	if err == nil {
		t.Fatal("expected error for generic 42501")
	}
	if errors.Is(err, ErrManagedDenied) {
		t.Fatalf("generic 42501 must not be classified as ErrManagedDenied: %v", err)
	}
}

func TestDeleteFile_RootRejected(t *testing.T) {
	t.Parallel()
	r := makeRepo(&fakeQuerier{})
	if _, err := r.DeleteFile(context.Background(), "/"); err == nil {
		t.Fatal("DeleteFile root must fail")
	}
}

func TestDeleteFile_BoundedAdvisoryLockCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path string
	}{
		{path: "/file.txt"},
		{path: "/a/b/c/d/file.txt"},
	} {
		q := &fakeQuerier{
			queryRowVals: [][]any{
				{"uuid-1", string(domain.KindFile)},
				{false},
				{"uuid-1", tc.path},
			},
		}
		r := makeRepo(q)
		node, err := r.DeleteFile(context.Background(), tc.path)
		if err != nil {
			t.Fatalf("DeleteFile(%s): %v", tc.path, err)
		}
		if node == nil || node.AbsolutePath != tc.path {
			t.Fatalf("DeleteFile(%s) node = %+v", tc.path, node)
		}
		if q.execCalls != 1 {
			t.Errorf("DeleteFile(%s) advisory execCalls = %d, want exactly 1", tc.path, q.execCalls)
		}
	}
}

func TestCreateBounded_NoAdvisoryLocks(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"new-uuid", testTime, testTime},
		},
	}
	tx := &postgresTx{q: q}
	node := newNode("/dir/file.txt", domain.KindFile)
	parentID := "dir-uuid"
	node.ParentID = &parentID
	if err := tx.CreateBounded(context.Background(), node); err != nil {
		t.Fatalf("CreateBounded: %v", err)
	}
	if node.ID != "new-uuid" {
		t.Errorf("node ID = %q, want new-uuid", node.ID)
	}
	if q.execCalls != 0 {
		t.Errorf("CreateBounded advisory execCalls = %d, want 0", q.execCalls)
	}
	if q.queryRowCalls != 1 {
		t.Errorf("CreateBounded queryRowCalls = %d, want 1 (direct INSERT using authoritative parent ID)", q.queryRowCalls)
	}
	if !strings.Contains(q.lastQueryRowSQL, "INSERT INTO vfs_nodes") {
		t.Errorf("CreateBounded last SQL missing INSERT: %s", q.lastQueryRowSQL)
	}
}

func TestCreateBounded_UniqueViolationMapsToFileExists(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowErrs: []error{&pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint"}},
	}
	tx := &postgresTx{q: q}
	node := newNode("/dir/file.txt", domain.KindFile)
	parentID := "dir-uuid"
	node.ParentID = &parentID
	err := tx.CreateBounded(context.Background(), node)
	if !errors.Is(err, ErrFileExists) {
		t.Fatalf("err = %v, want ErrFileExists", err)
	}
}

func TestCreateBounded_RequiresParentID(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{}
	tx := &postgresTx{q: q}
	node := newNode("/dir/file.txt", domain.KindFile)
	if err := tx.CreateBounded(context.Background(), node); err == nil {
		t.Fatal("CreateBounded without parent ID must fail")
	}
	if q.queryRowCalls != 0 {
		t.Errorf("queryRowCalls = %d, want 0", q.queryRowCalls)
	}
}

func TestCreateBounded_RejectsInvalidInputBeforeInsert(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"relative", "/dir/" + strings.Repeat("x", 256)} {
		q := &fakeQuerier{}
		tx := &postgresTx{q: q}
		node := newNode(p, domain.KindFile)
		parentID := "dir-uuid"
		node.ParentID = &parentID
		if err := tx.CreateBounded(context.Background(), node); err == nil {
			t.Errorf("CreateBounded(%q) accepted an invalid/unencodable path", p)
		}
		if q.queryRowCalls != 0 {
			t.Errorf("CreateBounded(%q) attempted an insert", p)
		}
	}
}

func TestCreateBounded_InsertFailures(t *testing.T) {
	t.Parallel()
	storageErr := errors.New("connection lost")
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"managed", &pgconn.PgError{Code: "42501", Message: managedDeniedMessage}, ErrManagedDenied},
		{"storage", storageErr, storageErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &fakeQuerier{queryRowErrs: []error{tc.err}}
			tx := &postgresTx{q: q}
			node := newNode("/dir/file.txt", domain.KindFile)
			parentID := "dir-uuid"
			node.ParentID = &parentID
			if err := tx.CreateBounded(context.Background(), node); !errors.Is(err, tc.want) || node.ID != "" {
				t.Fatalf("CreateBounded returned ID %q and error %v, want no ID and %v", node.ID, err, tc.want)
			}
		})
	}
}

func TestFindByPathForUpdate_ExactPredicate(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("dir", "/dir"),
		},
	}
	tx := &postgresTx{q: q}
	node, err := tx.FindByPathForUpdate(context.Background(), "/dir")
	if err != nil {
		t.Fatalf("FindByPathForUpdate: %v", err)
	}
	if node == nil || node.AbsolutePath != "/dir" {
		t.Fatalf("node = %+v", node)
	}
	if !strings.Contains(q.lastQueryRowSQL, "n.absolute_path = $1") {
		t.Errorf("SQL missing exact path predicate: %s", q.lastQueryRowSQL)
	}
	if !strings.Contains(q.lastQueryRowSQL, "FOR UPDATE OF n") {
		t.Errorf("SQL missing FOR UPDATE OF n: %s", q.lastQueryRowSQL)
	}
}

func TestFindByPathForShare_ExactPredicate(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("dir", "/dir"),
		},
	}
	tx := &postgresTx{q: q}
	node, err := tx.FindByPathForShare(context.Background(), "/dir")
	if err != nil {
		t.Fatalf("FindByPathForShare: %v", err)
	}
	if node == nil || node.AbsolutePath != "/dir" {
		t.Fatalf("node = %+v", node)
	}
	if !strings.Contains(q.lastQueryRowSQL, "n.absolute_path = $1") {
		t.Errorf("SQL missing exact path predicate: %s", q.lastQueryRowSQL)
	}
	if !strings.Contains(q.lastQueryRowSQL, "FOR SHARE OF n") {
		t.Errorf("SQL missing FOR SHARE OF n: %s", q.lastQueryRowSQL)
	}
	if strings.Contains(q.lastQueryRowSQL, "FOR UPDATE") {
		t.Errorf("SQL must not use FOR UPDATE: %s", q.lastQueryRowSQL)
	}
}

func TestLockSubtreeRows_FenceSQL(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{queryRowVals: [][]any{{[]string{"uuid-1", "uuid-2"}}}}
	ids, err := lockSubtreeRows(context.Background(), q, "root.s_61")
	if err != nil || len(ids) != 2 || ids[0] != "uuid-1" || ids[1] != "uuid-2" {
		t.Fatalf("lockSubtreeRows returned %v, %v; want both fenced IDs", ids, err)
	}
	for _, clause := range []string{"array_agg(id::text)", "path_tree <@ $1", "node_kind = 'directory' OR path_tree = $1", "ORDER BY absolute_path", "FOR UPDATE"} {
		if !strings.Contains(q.lastQueryRowSQL, clause) {
			t.Errorf("fence SQL missing %q", clause)
		}
	}
}

func TestMoveSubtree_SourceFenceError(t *testing.T) {
	t.Parallel()
	fenceErr := errors.New("source row lock canceled")
	q := &fakeQuerier{
		queryRowVals: [][]any{nil, dirScan("a", "/a")},
		queryRowErrs: []error{nil, nil, fenceErr},
	}
	err := makeRepo(q).MoveSubtree(context.Background(), "/a", "/dst")
	if !errors.Is(err, fenceErr) {
		t.Fatalf("MoveSubtree error = %v, want %v", err, fenceErr)
	}
	if q.queryRowCalls != 3 || q.execCalls != 2 {
		t.Fatalf("failing source fence must not attempt updates; QueryRow calls = %d, Exec calls = %d", q.queryRowCalls, q.execCalls)
	}
}

func TestUpdateFileAtPath_Success(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 1")},
	}
	r := makeRepo(q)
	node := newNode("/dir/file.txt", "file")
	node.ID = "uuid-1"
	if err := r.UpdateFileAtPath(context.Background(), node, "/dir/file.txt"); err != nil {
		t.Fatalf("UpdateFileAtPath: %v", err)
	}
	if !strings.Contains(q.lastExecSQL, "absolute_path") {
		t.Errorf("UPDATE SQL missing absolute_path predicate: %s", q.lastExecSQL)
	}
	if !strings.Contains(q.lastExecSQL, "node_kind = 'file'") {
		t.Errorf("UPDATE SQL missing kind predicate: %s", q.lastExecSQL)
	}
}

func TestUpdateFileAtPath_PathChanged(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 0")},
	}
	r := makeRepo(q)
	node := newNode("/dir/file.txt", "file")
	node.ID = "uuid-1"
	err := r.UpdateFileAtPath(context.Background(), node, "/dir/file.txt")
	if !errors.Is(err, ErrPathChanged) {
		t.Fatalf("err = %v, want ErrPathChanged", err)
	}
}

func TestUpdateFileAtPath_ManagedDenied(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execErrs: []error{&pgconn.PgError{Code: "42501", Message: "managed namespace requires structured access"}},
	}
	r := makeRepo(q)
	node := newNode("/dir/file.txt", "file")
	node.ID = "uuid-1"
	err := r.UpdateFileAtPath(context.Background(), node, "/dir/file.txt")
	if !errors.Is(err, ErrManagedDenied) {
		t.Fatalf("err = %v, want ErrManagedDenied", err)
	}
}
