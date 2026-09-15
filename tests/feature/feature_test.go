//go:build feature

package feature

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func newRepo(t *testing.T) repository.Repository {
	t.Helper()

	dsn := envOrDefault("POSTGRES_DSN", "postgres://vfs:vfs-dev-password@localhost:5432/vfs?sslmode=disable")
	if dsn == "" {
		t.Skip("POSTGRES_DSN not set")
	}

	cfg := db.DefaultConfig(dsn)
	cfg.MaxOpenConns = 5
	cfg.MaxIdleConns = 1

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := db.Connect(ctx, cfg)
	if err != nil {
		t.Fatalf("db connect: %v", err)
	}
	t.Cleanup(func() { pool.Close() })

	return repository.NewPostgres(pool)
}

func newBlobStore(t *testing.T) blob.Store {
	t.Helper()

	endpoint := envOrDefault("S3_ENDPOINT", "http://localhost:8333")
	bucket := envOrDefault("S3_BUCKET", "vfs-blobs")
	prefix := envOrDefault("S3_KEY_PREFIX", "vfs/local")

	cfg := blob.S3Config{
		Endpoint:     endpoint,
		AccessKeyID:  envOrDefault("S3_ACCESS_KEY_ID", "fake-api-key"),
		SecretKey:    envOrDefault("S3_SECRET_ACCESS_KEY", "fake-api-secret"),
		Bucket:       bucket,
		Region:       envOrDefault("S3_REGION", "us-east-1"),
		UsePathStyle: envOrDefault("S3_USE_PATH_STYLE", "true") == "true",
		Prefix:       prefix,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s, err := blob.NewS3Store(ctx, cfg)
	if err != nil {
		t.Fatalf("blob store connect: %v", err)
	}
	return s
}

func TestRootExists(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	root, err := repo.Root(ctx)
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	if root == nil {
		t.Fatal("root node not found")
	}
	if root.AbsolutePath != "/" {
		t.Errorf("root path = %q, want '/'", root.AbsolutePath)
	}
	if root.Kind != domain.KindDirectory {
		t.Errorf("root kind = %q, want directory", root.Kind)
	}
}

func TestCreateAndFindByPath(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	node := &repository.VFSNode{
		AbsolutePath: "/test-create-file.txt",
		Kind:         domain.KindFile,
		ContentText:  "hello",
	}
	if err := repo.Create(ctx, node); err != nil {
		t.Fatalf("Create: %v", err)
	}

	found, err := repo.FindByPath(ctx, "/test-create-file.txt")
	if err != nil {
		t.Fatalf("FindByPath: %v", err)
	}
	if found == nil {
		t.Fatal("FindByPath returned nil")
	}
	if found.ContentText != "hello" {
		t.Errorf("ContentText = %q, want 'hello'", found.ContentText)
	}
}

func TestCreateDirectoryAndListChildren(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := &repository.VFSNode{
		AbsolutePath: "/test-dir",
		Kind:         domain.KindDirectory,
	}
	if err := repo.Create(ctx, dir); err != nil {
		t.Fatalf("Create dir: %v", err)
	}

	child := &repository.VFSNode{
		AbsolutePath: "/test-dir/child.txt",
		Kind:         domain.KindFile,
		ContentText:  "child content",
	}
	if err := repo.Create(ctx, child); err != nil {
		t.Fatalf("Create child: %v", err)
	}

	children, err := repo.ListChildren(ctx, "/test-dir")
	if err != nil {
		t.Fatalf("ListChildren: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("ListChildren len = %d, want 1", len(children))
	}
	if children[0].AbsolutePath != "/test-dir/child.txt" {
		t.Errorf("child path = %q", children[0].AbsolutePath)
	}
}

func TestSubtreeListing(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := &repository.VFSNode{AbsolutePath: "/test-subtree", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, dir); err != nil {
		t.Fatalf("Create dir: %v", err)
	}

	a := &repository.VFSNode{AbsolutePath: "/test-subtree/a.txt", Kind: domain.KindFile, ContentText: "a"}
	if err := repo.Create(ctx, a); err != nil {
		t.Fatalf("Create a: %v", err)
	}

	b := &repository.VFSNode{AbsolutePath: "/test-subtree/nested", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("Create nested: %v", err)
	}

	c := &repository.VFSNode{AbsolutePath: "/test-subtree/nested/c.txt", Kind: domain.KindFile, ContentText: "c"}
	if err := repo.Create(ctx, c); err != nil {
		t.Fatalf("Create c: %v", err)
	}

	desc, err := repo.ListDescendants(ctx, "/test-subtree")
	if err != nil {
		t.Fatalf("ListDescendants: %v", err)
	}
	if len(desc) != 3 {
		t.Fatalf("ListDescendants len = %d, want 3", len(desc))
	}

	has, err := repo.HasAnyDescendant(ctx, "/test-subtree")
	if err != nil {
		t.Fatalf("HasAnyDescendant: %v", err)
	}
	if !has {
		t.Error("HasAnyDescendant should be true")
	}

	hasEmpty, err := repo.HasAnyDescendant(ctx, "/test-subtree/a.txt")
	if err != nil {
		t.Fatalf("HasAnyDescendant on file: %v", err)
	}
	if hasEmpty {
		t.Error("HasAnyDescendant on file should be false")
	}
}

func TestPathConflictDetected(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	node := &repository.VFSNode{
		AbsolutePath: "/test-conflict.txt",
		Kind:         domain.KindFile,
	}
	if err := repo.Create(ctx, node); err != nil {
		t.Fatalf("Create: %v", err)
	}

	dup := &repository.VFSNode{
		AbsolutePath: "/test-conflict.txt",
		Kind:         domain.KindFile,
	}
	err := repo.Create(ctx, dup)
	if err == nil {
		t.Fatal("second Create on same path should fail")
	}
}

func TestDeleteSubtree(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := &repository.VFSNode{AbsolutePath: "/test-delete-dir", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, dir); err != nil {
		t.Fatalf("Create dir: %v", err)
	}
	child := &repository.VFSNode{AbsolutePath: "/test-delete-dir/file.txt", Kind: domain.KindFile}
	if err := repo.Create(ctx, child); err != nil {
		t.Fatalf("Create child: %v", err)
	}

	if err := repo.Delete(ctx, "/test-delete-dir"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	found, err := repo.FindByPath(ctx, "/test-delete-dir")
	if err != nil {
		t.Fatalf("FindByPath after delete: %v", err)
	}
	if found != nil {
		t.Error("deleted directory should be gone")
	}

	foundChild, err := repo.FindByPath(ctx, "/test-delete-dir/file.txt")
	if err != nil {
		t.Fatalf("FindByPath child after delete: %v", err)
	}
	if foundChild != nil {
		t.Error("child of deleted directory should be gone")
	}
}

func TestUpdateContent(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	node := &repository.VFSNode{
		AbsolutePath: "/test-update.txt",
		Kind:         domain.KindFile,
		ContentText:  "original",
	}
	if err := repo.Create(ctx, node); err != nil {
		t.Fatalf("Create: %v", err)
	}

	node.ContentText = "updated"
	if err := repo.Update(ctx, node); err != nil {
		t.Fatalf("Update: %v", err)
	}

	found, err := repo.FindByPath(ctx, "/test-update.txt")
	if err != nil {
		t.Fatalf("FindByPath: %v", err)
	}
	if found.ContentText != "updated" {
		t.Errorf("ContentText = %q, want 'updated'", found.ContentText)
	}
}

func TestBlobCreateAndFind(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	blob := &repository.BlobRecord{
		StorageKey: "sk-test-blob-001",
		SizeBytes:  100,
		MIMEType:   "application/octet-stream",
	}
	if err := repo.CreateBlob(ctx, blob); err != nil {
		t.Fatalf("CreateBlob: %v", err)
	}
	if blob.ID == "" {
		t.Fatal("CreateBlob did not set ID")
	}

	found, err := repo.FindBlob(ctx, blob.ID)
	if err != nil {
		t.Fatalf("FindBlob: %v", err)
	}
	if found == nil {
		t.Fatal("FindBlob returned nil")
	}
	if found.StorageKey != "sk-test-blob-001" {
		t.Errorf("StorageKey = %q", found.StorageKey)
	}
}

func TestBlobDelete(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	blob := &repository.BlobRecord{
		StorageKey: "sk-test-blob-del",
		SizeBytes:  200,
	}
	if err := repo.CreateBlob(ctx, blob); err != nil {
		t.Fatalf("CreateBlob: %v", err)
	}

	if err := repo.DeleteBlob(ctx, blob.ID); err != nil {
		t.Fatalf("DeleteBlob: %v", err)
	}

	found, err := repo.FindBlob(ctx, blob.ID)
	if err != nil {
		t.Fatalf("FindBlob after delete: %v", err)
	}
	if found != nil {
		t.Error("deleted blob should be gone")
	}
}

func TestNodeWithBlobLink(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	blob := &repository.BlobRecord{
		StorageKey: "sk-node-blob",
		SizeBytes:  512,
		MIMEType:   "text/html",
	}
	if err := repo.CreateBlob(ctx, blob); err != nil {
		t.Fatalf("CreateBlob: %v", err)
	}

	node := &repository.VFSNode{
		AbsolutePath: "/test-blob-node.html",
		Kind:         domain.KindFile,
		BlobID:       &blob.ID,
		SizeBytes:    512,
		MIMEType:     "text/html",
	}
	if err := repo.Create(ctx, node); err != nil {
		t.Fatalf("Create node: %v", err)
	}

	found, err := repo.FindByPath(ctx, "/test-blob-node.html")
	if err != nil {
		t.Fatalf("FindByPath: %v", err)
	}
	if found.BlobID == nil || *found.BlobID != blob.ID {
		t.Errorf("BlobID = %v, want %s", found.BlobID, blob.ID)
	}
}

func TestS3BlobPutGetDelete(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	data := []byte("hello s3 world")
	key, err := store.Put(ctx, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if key == "" {
		t.Fatal("Put returned empty key")
	}

	rc, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer rc.Close()

	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(rc); err != nil {
		t.Fatalf("read from Get: %v", err)
	}
	if buf.String() != "hello s3 world" {
		t.Errorf("content = %q, want 'hello s3 world'", buf.String())
	}

	if err := store.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestS3BlobCleanupOnNonexistent(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := store.Delete(ctx, "nonexistent-key-xyz")
	if err != nil {
		t.Logf("Delete on nonexistent key (acceptable): %v", err)
	}
}

func TestTransactionCommit(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := repo.BeginTx(ctx)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}

	node := &repository.VFSNode{
		AbsolutePath: "/test-tx-commit.txt",
		Kind:         domain.KindFile,
		ContentText:  "tx content",
	}
	if err := tx.Create(ctx, node); err != nil {
		tx.Rollback(ctx)
		t.Fatalf("Tx Create: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Tx Commit: %v", err)
	}

	found, err := repo.FindByPath(ctx, "/test-tx-commit.txt")
	if err != nil {
		t.Fatalf("FindByPath after commit: %v", err)
	}
	if found == nil {
		t.Fatal("committed node should exist")
	}
}

func TestTransactionRollback(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := repo.BeginTx(ctx)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}

	node := &repository.VFSNode{
		AbsolutePath: "/test-tx-rollback.txt",
		Kind:         domain.KindFile,
	}
	if err := tx.Create(ctx, node); err != nil {
		tx.Rollback(ctx)
		t.Fatalf("Tx Create: %v", err)
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Tx Rollback: %v", err)
	}

	found, err := repo.FindByPath(ctx, "/test-tx-rollback.txt")
	if err != nil {
		t.Fatalf("FindByPath after rollback: %v", err)
	}
	if found != nil {
		t.Error("rolled-back node should not exist")
	}
}

func TestDelete_RootRejected(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := repo.Delete(ctx, "/")
	if err == nil {
		t.Fatal("Delete(\"/\") must fail")
	}

	root, err := repo.Root(ctx)
	if err != nil {
		t.Fatalf("Root after failed delete: %v", err)
	}
	if root == nil {
		t.Fatal("root must still exist")
	}
}

func TestMoveSubtree_DeepDescendantRejected(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := &repository.VFSNode{AbsolutePath: "/test-deep-desc", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, dir); err != nil {
		t.Fatalf("Create dir: %v", err)
	}
	nested := &repository.VFSNode{AbsolutePath: "/test-deep-desc/sub", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, nested); err != nil {
		t.Fatalf("Create nested: %v", err)
	}
	leaf := &repository.VFSNode{AbsolutePath: "/test-deep-desc/sub/leaf", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, leaf); err != nil {
		t.Fatalf("Create leaf: %v", err)
	}

	err := repo.MoveSubtree(ctx, "/test-deep-desc", "/test-deep-desc/sub/leaf/deep")
	if err == nil {
		t.Fatal("deep own-descendant move must be rejected")
	}

	src, err := repo.FindByPath(ctx, "/test-deep-desc")
	if err != nil {
		t.Fatalf("FindByPath src after reject: %v", err)
	}
	if src == nil {
		t.Fatal("src must still exist after rejected move")
	}
}

func TestMoveSubtree_TxAtomicity(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srcDir := &repository.VFSNode{AbsolutePath: "/test-atomic-src", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, srcDir); err != nil {
		t.Fatalf("Create src dir: %v", err)
	}
	child := &repository.VFSNode{AbsolutePath: "/test-atomic-src/a.txt", Kind: domain.KindFile, ContentText: "a"}
	if err := repo.Create(ctx, child); err != nil {
		t.Fatalf("Create src child: %v", err)
	}
	targetDir := &repository.VFSNode{AbsolutePath: "/test-atomic-target", Kind: domain.KindDirectory}
	if err := repo.Create(ctx, targetDir); err != nil {
		t.Fatalf("Create target dir: %v", err)
	}

	if err := repo.MoveSubtree(ctx, "/test-atomic-src", "/test-atomic-target/renamed"); err != nil {
		t.Fatalf("MoveSubtree: %v", err)
	}

	srcAfter, err := repo.FindByPath(ctx, "/test-atomic-src")
	if err != nil {
		t.Fatalf("FindByPath old src: %v", err)
	}
	if srcAfter != nil {
		t.Error("source path must not exist after move")
	}

	moved, err := repo.FindByPath(ctx, "/test-atomic-target/renamed")
	if err != nil {
		t.Fatalf("FindByPath new dst: %v", err)
	}
	if moved == nil {
		t.Fatal("destination must exist after move")
	}
	if moved.Kind != domain.KindDirectory {
		t.Errorf("destination kind = %q, want directory", moved.Kind)
	}

	movedChild, err := repo.FindByPath(ctx, "/test-atomic-target/renamed/a.txt")
	if err != nil {
		t.Fatalf("FindByPath moved child: %v", err)
	}
	if movedChild == nil {
		t.Fatal("moved child must exist")
	}
	if movedChild.ContentText != "a" {
		t.Errorf("moved child content = %q, want 'a'", movedChild.ContentText)
	}
}

func TestRepoPing(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := repo.Ping(ctx); err != nil {
		t.Fatalf("repo.Ping: %v", err)
	}
}

func TestTxPing(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := repo.BeginTx(ctx)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer tx.Rollback(ctx)

	if err := tx.Ping(ctx); err != nil {
		t.Fatalf("tx.Ping: %v", err)
	}
}

func TestTxLockScope(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tx, err := repo.BeginTx(ctx)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer tx.Rollback(ctx)

	if err := tx.LockScope(ctx, "/"); err != nil {
		t.Fatalf("tx.LockScope: %v", err)
	}

	if err := tx.LockScope(ctx, "bad"); err == nil {
		t.Fatal("tx.LockScope with invalid path should fail")
	}
}

func TestRepoLockScope(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := repo.LockScope(ctx, "/"); err != nil {
		t.Fatalf("repo.LockScope: %v", err)
	}

	if err := repo.LockScope(ctx, "bad"); err == nil {
		t.Fatal("repo.LockScope with invalid path should fail")
	}
}

func TestListDescendantsBounded(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dirPath := fmt.Sprintf("/bounded-test-%d", time.Now().UnixNano())
	dirNode := &repository.VFSNode{
		AbsolutePath: dirPath,
		Kind:         domain.KindDirectory,
	}
	if err := repo.Create(ctx, dirNode); err != nil {
		t.Fatalf("Create dir: %v", err)
	}
	for i := 0; i < 5; i++ {
		node := &repository.VFSNode{
			AbsolutePath: fmt.Sprintf("%s/f-%d", dirPath, i),
			Kind:         domain.KindFile,
		}
		if err := repo.Create(ctx, node); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	nodes, hasMore, err := repo.ListDescendantsBounded(ctx, dirPath, 2)
	if err != nil {
		t.Fatalf("ListDescendantsBounded: %v", err)
	}
	if len(nodes) != 2 {
		t.Errorf("expected 2, got %d", len(nodes))
	}
	if !hasMore {
		t.Error("expected hasMore with limit 2 and 5 nodes")
	}

	nodes2, hasMore2, _ := repo.ListDescendantsBounded(ctx, dirPath, 100)
	if len(nodes2) != 5 {
		t.Errorf("expected 5, got %d", len(nodes2))
	}
	if hasMore2 {
		t.Error("expected !hasMore")
	}
}
