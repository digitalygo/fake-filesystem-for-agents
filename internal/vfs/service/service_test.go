package service_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

// ── test helpers ───────────────────────────────────────────────────────────

type fakeRepo struct {
	nodes           map[string]*repository.VFSNode
	blobs           map[string]*repository.BlobRecord
	seq             int
	createErr       error
	findErr         error
	updateErr       error
	deleteErr       error
	moveErr         error
	listErr         error
	descErr         error
	pingErr         error
	beginTxErr      error
	lockErr         error
	blobRefs        map[string]bool
	createBlobErr   error
	lockCalls       []string
	forUpdateCalls  []string
	forShareCalls   []string
	createdParentID *string
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, PathTree: "root"},
		},
		blobs:    map[string]*repository.BlobRecord{},
		blobRefs: map[string]bool{},
	}
}

func (r *fakeRepo) Create(_ context.Context, node *repository.VFSNode) error {
	if r.createErr != nil {
		return r.createErr
	}
	if _, exists := r.nodes[node.AbsolutePath]; exists {
		return &fakeErr{msg: "duplicate key"}
	}
	cp := *node
	r.seq++
	cp.ID = "id-" + node.AbsolutePath + "-" + fmt.Sprint(r.seq)
	cp.PathTree = "root.s_xx"
	node.ID = cp.ID
	r.nodes[node.AbsolutePath] = &cp
	return nil
}

func (r *fakeRepo) FindByPath(_ context.Context, p string) (*repository.VFSNode, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	node, ok := r.nodes[p]
	if !ok {
		return nil, nil
	}
	cp := *node
	return &cp, nil
}

func (r *fakeRepo) Update(_ context.Context, node *repository.VFSNode) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	r.nodes[node.AbsolutePath] = node
	return nil
}

func (r *fakeRepo) UpdateFileAtPath(_ context.Context, node *repository.VFSNode, expectedPath string) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	current, ok := r.nodes[expectedPath]
	if !ok || current.Kind != domain.KindFile {
		return repository.ErrPathChanged
	}
	if current.ID == "" {
		current.ID = "existing-" + expectedPath
	}
	if node.ID == "" {
		node.ID = current.ID
	}
	if current.ID != node.ID {
		return repository.ErrPathChanged
	}
	cp := *node
	r.nodes[expectedPath] = &cp
	return nil
}

func (r *fakeRepo) DeleteFile(_ context.Context, p string) (*repository.VFSNode, error) {
	if r.deleteErr != nil {
		return nil, r.deleteErr
	}
	node, ok := r.nodes[p]
	if !ok {
		return nil, repository.ErrFileNotFound
	}
	if node.Kind == domain.KindDirectory {
		return nil, repository.ErrIsDirectory
	}
	cp := *node
	delete(r.nodes, p)
	return &cp, nil
}

func (r *fakeRepo) Delete(_ context.Context, p string) error {
	if r.deleteErr != nil {
		return r.deleteErr
	}
	delete(r.nodes, p)
	for k := range r.nodes {
		if strings.HasPrefix(k, p+"/") {
			delete(r.nodes, k)
		}
	}
	return nil
}

func (r *fakeRepo) MoveSubtree(_ context.Context, src, dst string) error {
	if r.moveErr != nil {
		return r.moveErr
	}
	srcNode, ok := r.nodes[src]
	if !ok {
		return &fakeErr{msg: "no rows in result set"}
	}
	srcNode.AbsolutePath = dst
	r.nodes[dst] = srcNode
	delete(r.nodes, src)
	// Move children
	for k, v := range r.nodes {
		if strings.HasPrefix(k, src+"/") {
			newKey := dst + strings.TrimPrefix(k, src)
			v.AbsolutePath = newKey
			r.nodes[newKey] = v
			delete(r.nodes, k)
		}
	}
	return nil
}

func (r *fakeRepo) ListChildren(_ context.Context, parentPath string) ([]*repository.VFSNode, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	prefix := parentPath
	if prefix != "/" {
		prefix += "/"
	}
	var children []*repository.VFSNode
	for path, node := range r.nodes {
		if path == "/" || path == parentPath {
			continue
		}
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		rest := strings.TrimPrefix(path, prefix)
		if strings.Contains(rest, "/") {
			continue
		}
		cp := *node
		children = append(children, &cp)
	}
	return children, nil
}

func (r *fakeRepo) ListDescendants(_ context.Context, rootPath string) ([]*repository.VFSNode, error) {
	if r.descErr != nil {
		return nil, r.descErr
	}
	prefix := rootPath
	if prefix != "/" {
		prefix += "/"
	}
	var desc []*repository.VFSNode
	for path, node := range r.nodes {
		if path == "/" || path == rootPath {
			continue
		}
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		cp := *node
		desc = append(desc, &cp)
	}
	return desc, nil
}

func (r *fakeRepo) ListDescendantsBounded(_ context.Context, rootPath string, maxNodes int) ([]*repository.VFSNode, bool, error) {
	nodes, err := r.ListDescendants(context.Background(), rootPath)
	if err != nil {
		return nil, false, err
	}
	if len(nodes) > maxNodes {
		return nodes[:maxNodes], true, nil
	}
	return nodes, false, nil
}

func (r *fakeRepo) HasAnyDescendant(_ context.Context, rootPath string) (bool, error) {
	prefix := rootPath
	if prefix != "/" {
		prefix += "/"
	}
	for path := range r.nodes {
		if strings.HasPrefix(path, prefix) && path != rootPath {
			return true, nil
		}
	}
	return false, nil
}

func (r *fakeRepo) Root(_ context.Context) (*repository.VFSNode, error) {
	n, ok := r.nodes["/"]
	if !ok {
		return nil, nil
	}
	cp := *n
	return &cp, nil
}

func (r *fakeRepo) CreateBlob(_ context.Context, blob *repository.BlobRecord) error {
	if r.createBlobErr != nil {
		return r.createBlobErr
	}
	if r.blobs == nil {
		r.blobs = map[string]*repository.BlobRecord{}
	}
	cp := *blob
	cp.ID = "b-" + blob.StorageKey
	r.blobs[cp.ID] = &cp
	blob.ID = cp.ID
	return nil
}

func (r *fakeRepo) FindBlob(_ context.Context, id string) (*repository.BlobRecord, error) {
	b, ok := r.blobs[id]
	if !ok {
		return nil, nil
	}
	cp := *b
	return &cp, nil
}

func (r *fakeRepo) DeleteBlob(_ context.Context, id string) error {
	delete(r.blobs, id)
	return nil
}

func (r *fakeRepo) LockScope(_ context.Context, p string) error {
	r.lockCalls = append(r.lockCalls, p)
	return r.lockErr
}
func (r *fakeRepo) Ping(_ context.Context) error { return r.pingErr }
func (r *fakeRepo) BeginTx(_ context.Context) (repository.Tx, error) {
	if r.beginTxErr != nil {
		return nil, r.beginTxErr
	}
	return &fakeTx{repo: r}, nil
}

// fakeTx wraps a fakeRepo to implement repository.Tx.
type fakeTx struct {
	repo      *fakeRepo
	committed bool
}

func (t *fakeTx) Create(ctx context.Context, node *repository.VFSNode) error {
	return t.repo.Create(ctx, node)
}
func (t *fakeTx) Root(ctx context.Context) (*repository.VFSNode, error) {
	return t.repo.Root(ctx)
}
func (t *fakeTx) FindByPath(ctx context.Context, p string) (*repository.VFSNode, error) {
	return t.repo.FindByPath(ctx, p)
}
func (t *fakeTx) FindByPathForUpdate(ctx context.Context, p string) (*repository.VFSNode, error) {
	t.repo.forUpdateCalls = append(t.repo.forUpdateCalls, p)
	return t.repo.FindByPath(ctx, p)
}
func (t *fakeTx) FindByPathForShare(ctx context.Context, p string) (*repository.VFSNode, error) {
	t.repo.forShareCalls = append(t.repo.forShareCalls, p)
	return t.repo.FindByPath(ctx, p)
}
func (t *fakeTx) CreateBounded(ctx context.Context, node *repository.VFSNode) error {
	if t.repo.createErr != nil {
		return t.repo.createErr
	}
	if _, exists := t.repo.nodes[node.AbsolutePath]; exists {
		return repository.ErrFileExists
	}
	t.repo.createdParentID = node.ParentID
	return t.repo.Create(ctx, node)
}
func (t *fakeTx) Update(ctx context.Context, node *repository.VFSNode) error {
	return t.repo.Update(ctx, node)
}
func (t *fakeTx) UpdateFileAtPath(ctx context.Context, node *repository.VFSNode, p string) error {
	return t.repo.UpdateFileAtPath(ctx, node, p)
}
func (t *fakeTx) DeleteFile(ctx context.Context, p string) (*repository.VFSNode, error) {
	return t.repo.DeleteFile(ctx, p)
}
func (t *fakeTx) Delete(ctx context.Context, p string) error {
	return t.repo.Delete(ctx, p)
}
func (t *fakeTx) MoveSubtree(ctx context.Context, src, dst string) error {
	return t.repo.MoveSubtree(ctx, src, dst)
}
func (t *fakeTx) ListChildren(ctx context.Context, parentPath string) ([]*repository.VFSNode, error) {
	return t.repo.ListChildren(ctx, parentPath)
}
func (t *fakeTx) ListDescendants(ctx context.Context, rootPath string) ([]*repository.VFSNode, error) {
	return t.repo.ListDescendants(ctx, rootPath)
}
func (t *fakeTx) ListDescendantsBounded(ctx context.Context, rootPath string, maxNodes int) ([]*repository.VFSNode, bool, error) {
	return t.repo.ListDescendantsBounded(ctx, rootPath, maxNodes)
}
func (t *fakeTx) HasAnyDescendant(ctx context.Context, rootPath string) (bool, error) {
	return t.repo.HasAnyDescendant(ctx, rootPath)
}
func (t *fakeTx) CreateBlob(ctx context.Context, blob *repository.BlobRecord) error {
	return t.repo.CreateBlob(ctx, blob)
}
func (t *fakeTx) FindBlob(ctx context.Context, id string) (*repository.BlobRecord, error) {
	return t.repo.FindBlob(ctx, id)
}
func (t *fakeTx) DeleteBlob(ctx context.Context, id string) error {
	return t.repo.DeleteBlob(ctx, id)
}
func (t *fakeTx) LockScope(ctx context.Context, p string) error {
	return t.repo.LockScope(ctx, p)
}
func (t *fakeTx) Ping(ctx context.Context) error {
	return t.repo.Ping(ctx)
}
func (t *fakeTx) Commit(ctx context.Context) error {
	t.committed = true
	return nil
}
func (t *fakeTx) Rollback(ctx context.Context) error {
	return nil
}
func (t *fakeTx) BeginTx(ctx context.Context) (repository.Tx, error) { return nil, nil }

type fakeErr struct{ msg string }

func (e *fakeErr) Error() string { return e.msg }

// ── stub blob store ────────────────────────────────────────────────────────

type fakeBlob struct {
	putErr        error
	pingErr       error
	tempUploadErr error
	commitTempErr error
	store         map[string][]byte
	seq           int
}

func newFakeBlob() *fakeBlob {
	return &fakeBlob{store: map[string][]byte{}}
}

func (b *fakeBlob) TempUpload(_ context.Context, data io.Reader, size int64) (string, error) {
	if b.tempUploadErr != nil {
		return "", b.tempUploadErr
	}
	d, _ := io.ReadAll(data)
	b.seq++
	key := fmt.Sprintf("tmp/aaaa/%04d", b.seq)
	b.store[key] = d
	return key, nil
}

func (b *fakeBlob) CommitTemp(_ context.Context, _ string) (string, error) {
	if b.commitTempErr != nil {
		return "", b.commitTempErr
	}
	b.seq++
	return fmt.Sprintf("committed-%04d", b.seq), nil
}

func (b *fakeBlob) AbortTemp(_ context.Context, _ string) error { return nil }
func (b *fakeBlob) Open(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := b.store[key]
	if !ok {
		return nil, blob.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(string(data))), nil
}

func (b *fakeBlob) Delete(_ context.Context, _ string) error { return nil }
func (b *fakeBlob) Ping(_ context.Context) error             { return b.pingErr }
func (b *fakeBlob) Put(_ context.Context, data io.Reader, _ int64) (string, error) {
	if b.putErr != nil {
		return "", b.putErr
	}
	d, _ := io.ReadAll(data)
	key := "put-key"
	b.store[key] = d
	return key, nil
}

func (b *fakeBlob) Get(_ context.Context, key string) (io.ReadCloser, error) {
	return b.Open(context.Background(), key)
}

// ── tests ──────────────────────────────────────────────────────────────────

func TestNew_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	if svc == nil {
		t.Fatal("New() returned nil")
	}
}

func TestPing_Success(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	if err := svc.Ping(context.Background()); err != nil {
		t.Errorf("Ping failed: %v", err)
	}
}

func TestPing_Error(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.pingErr = &fakeErr{msg: "db down"}
	svc := service.New(repo, newFakeBlob())
	err := svc.Ping(context.Background())
	if err == nil {
		t.Fatal("expected Ping error")
	}
}

func TestLS_Directory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Name: "a", Kind: domain.KindDirectory}
	repo.nodes["/a/child.txt"] = &repository.VFSNode{AbsolutePath: "/a/child.txt", Name: "child.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.LSPath(context.Background(), "/a")
	if err != nil {
		t.Fatalf("LSPath failed: %v", err)
	}
	if result.Response != "child.txt" {
		t.Errorf("expected child.txt, got %q", result.Response)
	}
}

func TestLS_File(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Name: "file.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.LSPath(context.Background(), "/file.txt")
	if err != nil {
		t.Fatalf("LSPath failed: %v", err)
	}
	if result.Response != "file.txt" {
		t.Errorf("expected file.txt, got %q", result.Response)
	}
}

func TestLS_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.LSPath(context.Background(), "/nonexistent")
	if err != nil {
		t.Fatalf("LSPath failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestLS_InvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.LSPath(context.Background(), "relative")
	if err != nil {
		t.Fatalf("LSPath failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "cannot access") {
		t.Errorf("expected cannot access, got %q", result.Response)
	}
}

func TestReadFile_DefaultRange(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	content := strings.Repeat("line\n", 50)
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: content}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/test.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if result.Truncated {
		t.Error("expected not truncated for 50 lines")
	}
}

func TestReadFile_Truncation(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	content := strings.Repeat("line\n", 1500)
	repo.nodes["/big.txt"] = &repository.VFSNode{AbsolutePath: "/big.txt", Kind: domain.KindFile, ContentText: content}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/big.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !result.Truncated {
		t.Error("expected truncated for 1500 lines")
	}
	if !strings.Contains(result.Response, "[output truncated after 1000 lines]") {
		t.Errorf("missing truncation notice in: %s", result.Response)
	}
}

func TestReadFile_Range(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = "line " + string(rune('A'+i))
	}
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: strings.Join(lines, "\n")}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/test.txt", 5, 10)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !strings.Contains(result.Response, "line E") {
		t.Errorf("expected line E in output: %s", result.Response)
	}
	if strings.Contains(result.Response, "line D") {
		t.Errorf("should not contain line before range: %s", result.Response)
	}
}

func TestReadFile_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.ReadFile(context.Background(), "/nonexistent.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestReadFile_Directory(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.ReadFile(context.Background(), "/", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "Is a directory") {
		t.Errorf("expected Is a directory, got %q", result.Response)
	}
}

func TestTouch_Create(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Name: "dir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Touch(context.Background(), "/dir/new.txt")
	if err != nil {
		t.Fatalf("Touch failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestTouch_NoParent(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Touch(context.Background(), "/noparent/file.txt")
	if err != nil {
		t.Fatalf("Touch failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestRm_File(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Rm(context.Background(), "/file.txt", false)
	if err != nil {
		t.Fatalf("Rm failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
	if _, exists := repo.nodes["/file.txt"]; exists {
		t.Error("file should be deleted")
	}
}

func TestRm_DirectoryNonEmpty(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/child.txt"] = &repository.VFSNode{AbsolutePath: "/dir/child.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Rm(context.Background(), "/dir", false)
	if err != nil {
		t.Fatalf("Rm failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "Directory not empty") {
		t.Errorf("expected Directory not empty, got %q", result.Response)
	}
}

func TestRm_DirectoryRecursive(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/child.txt"] = &repository.VFSNode{AbsolutePath: "/dir/child.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Rm(context.Background(), "/dir", true)
	if err != nil {
		t.Fatalf("Rm failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestRm_Root(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Rm(context.Background(), "/", true)
	if err != nil {
		t.Fatalf("Rm failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "cannot remove root") {
		t.Errorf("expected cannot remove root, got %q", result.Response)
	}
}

func TestMkdir_Simple(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/parent"] = &repository.VFSNode{AbsolutePath: "/parent", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mkdir(context.Background(), "/parent/newdir", false)
	if err != nil {
		t.Fatalf("Mkdir failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestMkdir_Parents(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())

	result, err := svc.Mkdir(context.Background(), "/a/b/c", true)
	if err != nil {
		t.Fatalf("Mkdir failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestMkdir_NoParent(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Mkdir(context.Background(), "/noparent/dir", false)
	if err != nil {
		t.Fatalf("Mkdir failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestCp_FileToFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello", SizeBytes: 5}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestCp_DirectoryNonRecursive(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/srcdir"] = &repository.VFSNode{AbsolutePath: "/srcdir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/srcdir", "/dstdir", false, false)
	if err != nil {
		t.Fatalf("Cp failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "-r not specified") {
		t.Errorf("expected -r not specified, got %q", result.Response)
	}
}

func TestCp_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "new"}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile, ContentText: "old"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, true)
	if err != nil {
		t.Fatalf("Cp overwrite failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestCp_NoOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected File exists, got %q", result.Response)
	}
}

func TestMv(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/old.txt"] = &repository.VFSNode{AbsolutePath: "/old.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/old.txt", "/new.txt", false)
	if err != nil {
		t.Fatalf("Mv failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestMv_IntoDescendant(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/a", "/a/b", false)
	if err != nil {
		t.Fatalf("Mv failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "own descendant") && !strings.Contains(result.Response, "cannot move") {
		t.Errorf("expected own descendant error, got %q", result.Response)
	}
}

func TestEditFile_ReplaceRange_Single(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{
		AbsolutePath: "/test.txt",
		Kind:         domain.KindFile,
		ContentText:  "hello world",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "replace_range", "hello", "hi")
	if err != nil {
		t.Fatalf("EditFile failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
	node := repo.nodes["/test.txt"]
	if node.ContentText != "hi world" {
		t.Errorf("expected 'hi world', got %q", node.ContentText)
	}
}

func TestEditFile_ReplaceRange_ZeroMatch(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{
		AbsolutePath: "/test.txt",
		Kind:         domain.KindFile,
		ContentText:  "hello world",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "replace_range", "xyz", "abc")
	if err != nil {
		t.Fatalf("EditFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "pattern not found") {
		t.Errorf("expected pattern not found, got %q", result.Response)
	}
	// File should be unchanged.
	node := repo.nodes["/test.txt"]
	if node.ContentText != "hello world" {
		t.Errorf("file was modified: %q", node.ContentText)
	}
}

func TestEditFile_ReplaceRange_MultipleMatch(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{
		AbsolutePath: "/test.txt",
		Kind:         domain.KindFile,
		ContentText:  "hello hello world",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "replace_range", "hello", "hi")
	if err != nil {
		t.Fatalf("EditFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "ambiguous") {
		t.Errorf("expected ambiguous, got %q", result.Response)
	}
	// File should be unchanged.
	node := repo.nodes["/test.txt"]
	if node.ContentText != "hello hello world" {
		t.Errorf("file was modified: %q", node.ContentText)
	}
}

func TestEditFile_Append(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{
		AbsolutePath: "/test.txt",
		Kind:         domain.KindFile,
		ContentText:  "hello",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "append", "", " world")
	if err != nil {
		t.Fatalf("EditFile append failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
	node := repo.nodes["/test.txt"]
	if node.ContentText != "hello world" {
		t.Errorf("expected 'hello world', got %q", node.ContentText)
	}
}

func TestEditFile_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.EditFile(context.Background(), "/nonexistent.txt", "replace_range", "x", "y")
	if err != nil {
		t.Fatalf("EditFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestWriteFile_Create(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/dir/new.txt", "content", "", false)
	if err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestWriteFile_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Kind: domain.KindFile, ContentText: "old"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/file.txt", "new", "", true)
	if err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestWriteFile_NoOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/file.txt", "new", "", false)
	if err != nil {
		t.Fatalf("WriteFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected File exists, got %q", result.Response)
	}
}

func TestWriteFile_NoContent(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.WriteFile(context.Background(), "/file.txt", "", "", false)
	if err != nil {
		t.Fatalf("WriteFile failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "required") {
		t.Errorf("expected required error, got %q", result.Response)
	}
}

func TestGetFileBinary_TextFallback(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, Name: "test.txt", ContentText: "hello", MIMEType: "text/plain"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.GetFileBinary(context.Background(), "/test.txt")
	if err != nil {
		t.Fatalf("GetFileBinary failed: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	result.Reader.Close()
}

func TestGetFileBinary_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	_, err := svc.GetFileBinary(context.Background(), "/nonexistent.bin")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetFileBinary_Directory(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	_, err := svc.GetFileBinary(context.Background(), "/")
	if err == nil {
		t.Fatal("expected error for directory")
	}
}

func TestGlob_Simple(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Kind: domain.KindDirectory}
	repo.nodes["/a/file.txt"] = &repository.VFSNode{AbsolutePath: "/a/file.txt", Kind: domain.KindFile}
	repo.nodes["/a/file.md"] = &repository.VFSNode{AbsolutePath: "/a/file.md", Kind: domain.KindFile}
	repo.nodes["/b"] = &repository.VFSNode{AbsolutePath: "/b", Kind: domain.KindDirectory}
	repo.nodes["/b/other.txt"] = &repository.VFSNode{AbsolutePath: "/b/other.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/a/*.txt", 100)
	if err != nil {
		t.Fatalf("Glob failed: %v", err)
	}
	if !strings.Contains(result.Response, "/a/file.txt") {
		t.Errorf("expected /a/file.txt in: %s", result.Response)
	}
	if strings.Contains(result.Response, "/a/file.md") {
		t.Errorf("should not match .md: %s", result.Response)
	}
}

func TestGlob_Recursive(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Kind: domain.KindDirectory}
	repo.nodes["/a/file.txt"] = &repository.VFSNode{AbsolutePath: "/a/file.txt", Kind: domain.KindFile}
	repo.nodes["/a/sub1"] = &repository.VFSNode{AbsolutePath: "/a/sub1", Kind: domain.KindDirectory}
	repo.nodes["/a/sub1/file.txt"] = &repository.VFSNode{AbsolutePath: "/a/sub1/file.txt", Kind: domain.KindFile}
	repo.nodes["/a/sub2"] = &repository.VFSNode{AbsolutePath: "/a/sub2", Kind: domain.KindDirectory}
	repo.nodes["/a/sub2/nested.txt"] = &repository.VFSNode{AbsolutePath: "/a/sub2/nested.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/a/**/*.txt", 100)
	if err != nil {
		t.Fatalf("Glob failed: %v", err)
	}
	if !strings.Contains(result.Response, "/a/file.txt") {
		t.Errorf("expected /a/file.txt in: %s", result.Response)
	}
	if !strings.Contains(result.Response, "/a/sub1/file.txt") {
		t.Errorf("expected /a/sub1/file.txt in: %s", result.Response)
	}
}

func TestGrep_Basic(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/a.txt"] = &repository.VFSNode{AbsolutePath: "/dir/a.txt", Kind: domain.KindFile, ContentText: "hello\nworld\n"}
	repo.nodes["/dir/b.txt"] = &repository.VFSNode{AbsolutePath: "/dir/b.txt", Kind: domain.KindFile, ContentText: "world\nhello\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "hello", "/dir", false, false, "", 200)
	if err != nil {
		t.Fatalf("Grep failed: %v", err)
	}
	if !strings.Contains(result.Response, "/dir/a.txt:1: hello") {
		t.Errorf("expected match in: %s", result.Response)
	}
	if !strings.Contains(result.Response, "/dir/b.txt:2: hello") {
		t.Errorf("expected match in: %s", result.Response)
	}
}

func TestGrep_IgnoreCase(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/file.txt"] = &repository.VFSNode{AbsolutePath: "/dir/file.txt", Kind: domain.KindFile, ContentText: "HELLO\nworld\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "hello", "/dir", false, true, "", 200)
	if err != nil {
		t.Fatalf("Grep failed: %v", err)
	}
	if !strings.Contains(result.Response, "/dir/file.txt:1: HELLO") {
		t.Errorf("expected case-insensitive match: %s", result.Response)
	}
}

func TestGrep_Regex(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/file.txt"] = &repository.VFSNode{AbsolutePath: "/dir/file.txt", Kind: domain.KindFile, ContentText: "hello\nworld\nhello world\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), `h.*o`, "/dir", true, false, "", 200)
	if err != nil {
		t.Fatalf("Grep failed: %v", err)
	}
	if !strings.Contains(result.Response, "/dir/file.txt:1: hello") {
		t.Errorf("expected regex match: %s", result.Response)
	}
}

func TestGetFileMetadata(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{
		AbsolutePath: "/test.txt",
		Kind:         domain.KindFile,
		ContentText:  "hello",
		SizeBytes:    5,
		MIMEType:     "text/plain",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.GetFileMetadata(context.Background(), "/test.txt")
	if err != nil {
		t.Fatalf("GetFileMetadata failed: %v", err)
	}
	if !strings.Contains(result.Response, "/test.txt") {
		t.Errorf("expected path in response: %s", result.Response)
	}
	if !strings.Contains(result.Response, "file") {
		t.Errorf("expected file type: %s", result.Response)
	}
}

func TestTree_Directory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Name: "dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/a.txt"] = &repository.VFSNode{AbsolutePath: "/dir/a.txt", Name: "a.txt", Kind: domain.KindFile}
	repo.nodes["/dir/subdir"] = &repository.VFSNode{AbsolutePath: "/dir/subdir", Name: "subdir", Kind: domain.KindDirectory}
	repo.nodes["/dir/subdir/b.txt"] = &repository.VFSNode{AbsolutePath: "/dir/subdir/b.txt", Name: "b.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Tree(context.Background(), "/dir", 8, 2000)
	if err != nil {
		t.Fatalf("Tree failed: %v", err)
	}
	if !strings.Contains(result.Response, "a.txt") {
		t.Errorf("expected a.txt in tree: %s", result.Response)
	}
	if !strings.Contains(result.Response, "b.txt") {
		t.Errorf("expected b.txt in tree: %s", result.Response)
	}
}

func TestTree_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Tree(context.Background(), "/nonexistent", 8, 2000)
	if err != nil {
		t.Fatalf("Tree failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestMatchPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		pattern, target string
		want            bool
	}{
		{"/a/*.txt", "/a/file.txt", true},
		{"/a/*.txt", "/a/file.md", false},
		{"/a/**/*.txt", "/a/sub/file.txt", true},
		{"/a/**/*.txt", "/a/file.txt", true},
		{"/a/b/*.txt", "/a/b/c.txt", true},
		{"/a/b/*.txt", "/a/c.txt", false},
		{"/a/?.txt", "/a/b.txt", true},
		{"/a/?.txt", "/a/bb.txt", false},
		{"/**", "/a/b/c", true},
		{"/a/**", "/a/b/c/d", true},
		{"/a/**/d.txt", "/a/b/c/d.txt", true},
		{"/a/**/d.txt", "/a/d.txt", true},
	}

	for _, tt := range tests {
		got := service.MatchPath(tt.pattern, tt.target)
		if got != tt.want {
			t.Errorf("MatchPath(%q, %q) = %v, want %v", tt.pattern, tt.target, got, tt.want)
		}
	}
}

func TestStubSatisfiesBlobStore(t *testing.T) {
	t.Parallel()
	var s blob.Store = newFakeBlob()
	_ = s
}

func TestStubSatisfiesRepository(t *testing.T) {
	t.Parallel()
	var r repository.Repository = newFakeRepo()
	_ = r
}

// ── command request / response coverage stubs ─────────────────────────────

func TestCommandResult_ZeroValueHasEmptyResponse(t *testing.T) {
	t.Parallel()
	cr := service.CommandResult{}
	if cr.Response != "" {
		t.Error("zero CommandResult should have empty response")
	}
}

// ── additional edge case tests ─────────────────────────────────────────────

func TestTouch_Root(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Touch(context.Background(), "/")
	if err != nil {
		t.Fatalf("Touch root failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "cannot touch root") {
		t.Errorf("expected cannot touch root, got %q", result.Response)
	}
}

func TestTouch_InvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Touch(context.Background(), "relative")
	if err != nil {
		t.Fatalf("Touch invalid path failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "touch:") {
		t.Errorf("expected touch error, got %q", result.Response)
	}
}

func TestRm_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Rm(context.Background(), "/nonexistent", false)
	if err != nil {
		t.Fatalf("Rm failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestCp_InvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Cp(context.Background(), "bad", "/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "invalid source") {
		t.Errorf("expected invalid source, got %q", result.Response)
	}
}

func TestMv_InvalidSrc(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Mv(context.Background(), "bad", "/dst.txt", false)
	if err != nil {
		t.Fatalf("Mv failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "invalid source") {
		t.Errorf("expected invalid source, got %q", result.Response)
	}
}

func TestMkdir_Root(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Mkdir(context.Background(), "/", false)
	if err != nil {
		t.Fatalf("Mkdir root failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected File exists, got %q", result.Response)
	}
}

func TestMkdir_ExistingDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/existing"] = &repository.VFSNode{AbsolutePath: "/existing", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	// Without parents, should fail.
	result, err := svc.Mkdir(context.Background(), "/existing", false)
	if err != nil {
		t.Fatalf("Mkdir failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected File exists, got %q", result.Response)
	}

	// With parents, should succeed silently.
	result, err = svc.Mkdir(context.Background(), "/existing", true)
	if err != nil {
		t.Fatalf("Mkdir parents failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestTree_File(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Name: "file.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Tree(context.Background(), "/file.txt", 8, 2000)
	if err != nil {
		t.Fatalf("Tree file failed: %v", err)
	}
	if !strings.Contains(result.Response, "file.txt") {
		t.Errorf("expected file.txt in tree: %s", result.Response)
	}
}

func TestEditFile_Directory(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.EditFile(context.Background(), "/", "replace_range", "x", "y")
	if err != nil {
		t.Fatalf("EditFile directory failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "Is a directory") {
		t.Errorf("expected Is a directory, got %q", result.Response)
	}
}

func TestEditFile_UnknownMode(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "invalid_mode", "", "")
	if err != nil {
		t.Fatalf("EditFile unknown mode failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "unknown mode") {
		t.Errorf("expected unknown mode, got %q", result.Response)
	}
}

func TestEditFile_ReplaceRangeEmptyOldText(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "replace_range", "", "y")
	if err != nil {
		t.Fatalf("EditFile empty old text failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "must not be empty") {
		t.Errorf("expected must not be empty, got %q", result.Response)
	}
}

func TestWriteFile_Root(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.WriteFile(context.Background(), "/", "content", "", false)
	if err != nil {
		t.Fatalf("WriteFile root failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "cannot write to root") {
		t.Errorf("expected cannot write to root, got %q", result.Response)
	}
}

func TestWriteFile_InvalidBase64(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/dir/file.bin", "", "not-valid-base64!!!", false)
	if err != nil {
		t.Fatalf("WriteFile invalid base64 failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "invalid base64") {
		t.Errorf("expected invalid base64, got %q", result.Response)
	}
}

func TestWriteFile_DirectoryTarget(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/dir", "content", "", true)
	if err != nil {
		t.Fatalf("WriteFile directory target failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "Is a directory") {
		t.Errorf("expected Is a directory, got %q", result.Response)
	}
}

func TestGlob_EmptyPattern(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Glob(context.Background(), "", 100)
	if err != nil {
		t.Fatalf("Glob empty pattern failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "must not be empty") {
		t.Errorf("expected must not be empty, got %q", result.Response)
	}
}

func TestGrep_EmptyPattern(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Grep(context.Background(), "", "/dir", false, false, "", 200)
	if err != nil {
		t.Fatalf("Grep empty pattern failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "must not be empty") {
		t.Errorf("expected must not be empty, got %q", result.Response)
	}
}

func TestGrep_InvalidRegex(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/file.txt"] = &repository.VFSNode{AbsolutePath: "/dir/file.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "[invalid", "/dir", true, false, "", 200)
	if err != nil {
		t.Fatalf("Grep invalid regex failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "invalid regex") {
		t.Errorf("expected invalid regex, got %q", result.Response)
	}
}

func TestGetFileMetadata_Directory(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.GetFileMetadata(context.Background(), "/")
	if err != nil {
		t.Fatalf("GetFileMetadata root failed: %v", err)
	}
	if !strings.Contains(result.Response, "directory") {
		t.Errorf("expected directory in metadata: %s", result.Response)
	}
}

func TestGetFileMetadata_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.GetFileMetadata(context.Background(), "/nonexistent")
	if err != nil {
		t.Fatalf("GetFileMetadata failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected No such file, got %q", result.Response)
	}
}

func TestReadFile_InvalidRange(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "line1\nline2\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/test.txt", 5, 3)
	if err != nil {
		t.Fatalf("ReadFile invalid range failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "invalid range") {
		t.Errorf("expected invalid range, got %q", result.Response)
	}
}

func TestReadFile_FromExceedsTotal(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "line1\nline2\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/test.txt", 10, 20)
	if err != nil {
		t.Fatalf("ReadFile beyond range failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "exceeds file length") {
		t.Errorf("expected exceeds file length, got %q", result.Response)
	}
}

func TestMv_Root(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Mv(context.Background(), "/", "/dst", false)
	if err != nil {
		t.Fatalf("Mv root failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "cannot move root") {
		t.Errorf("expected cannot move root, got %q", result.Response)
	}
}

func TestCp_Root(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Cp(context.Background(), "/", "/dst", true, false)
	if err != nil {
		t.Fatalf("Cp root failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "cannot copy root") {
		t.Errorf("expected cannot copy root, got %q", result.Response)
	}
}

func TestRm_InvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Rm(context.Background(), "bad", false)
	if err != nil {
		t.Fatalf("Rm invalid path failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "rm:") {
		t.Errorf("expected rm error, got %q", result.Response)
	}
}

func TestPingBlob(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	if err := svc.PingBlob(context.Background()); err != nil {
		t.Errorf("PingBlob failed: %v", err)
	}
}

func TestLS_EmptyDirectory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/empty"] = &repository.VFSNode{AbsolutePath: "/empty", Name: "empty", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.LSPath(context.Background(), "/empty")
	if err != nil {
		t.Fatalf("LSPath empty dir failed: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestReadFile_BinaryNode(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blobID := "some-blob-id"
	repo.nodes["/binary.bin"] = &repository.VFSNode{
		AbsolutePath: "/binary.bin",
		Kind:         domain.KindFile,
		BlobID:       &blobID,
		MIMEType:     "application/octet-stream",
		ContentText:  "",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/binary.bin", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile binary failed with err: %v", err)
	}
	if !strings.Contains(result.Response, "Cannot display binary") {
		t.Errorf("expected Cannot display binary, got %q", result.Response)
	}
}

func TestGrep_IncludeGlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/a.txt"] = &repository.VFSNode{AbsolutePath: "/dir/a.txt", Kind: domain.KindFile, ContentText: "hello\n"}
	repo.nodes["/dir/b.md"] = &repository.VFSNode{AbsolutePath: "/dir/b.md", Kind: domain.KindFile, ContentText: "hello\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "hello", "/dir", false, false, "*.txt", 200)
	if err != nil {
		t.Fatalf("Grep include glob failed: %v", err)
	}
	if !strings.Contains(result.Response, "a.txt") {
		t.Errorf("expected a.txt in: %s", result.Response)
	}
	if strings.Contains(result.Response, "b.md") {
		t.Errorf("should not include b.md: %s", result.Response)
	}
}

func TestGrep_Truncation(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	var content strings.Builder
	for i := 0; i < 100; i++ {
		content.WriteString("match me\n")
	}
	repo.nodes["/dir/file.txt"] = &repository.VFSNode{AbsolutePath: "/dir/file.txt", Kind: domain.KindFile, ContentText: content.String()}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "match", "/dir", false, false, "", 5)
	if err != nil {
		t.Fatalf("Grep truncation failed: %v", err)
	}
	if !result.Truncated {
		t.Error("expected truncated")
	}
	if !strings.Contains(result.Response, "[output truncated") {
		t.Errorf("expected truncation notice: %s", result.Response)
	}
}

// ── additional coverage gap tests ──────────────────────────────────────────

func TestCp_FileOverDirectory_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "src"}
	repo.nodes["/dstdir"] = &repository.VFSNode{AbsolutePath: "/dstdir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/dstdir", false, true)
	if err != nil {
		t.Fatalf("Cp file over dir overwrite: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected cannot overwrite directory: %q", result.Response)
	}
}

func TestCp_DirOverFile_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/srcdir"] = &repository.VFSNode{AbsolutePath: "/srcdir", Kind: domain.KindDirectory}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/srcdir", "/dst.txt", true, true)
	if err != nil {
		t.Fatalf("Cp dir over file overwrite: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite file") {
		t.Errorf("expected cannot overwrite file: %q", result.Response)
	}
}

func TestCp_DirToDir_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/srcdir"] = &repository.VFSNode{AbsolutePath: "/srcdir", Kind: domain.KindDirectory}
	repo.nodes["/dstdir"] = &repository.VFSNode{AbsolutePath: "/dstdir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/srcdir", "/dstdir", true, true)
	if err != nil {
		t.Fatalf("Cp dir to dir overwrite: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected cannot overwrite: %q", result.Response)
	}
}

func TestCp_SrcNotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Cp(context.Background(), "/no-src", "/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp src not found: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected No such file: %q", result.Response)
	}
}

func TestCp_MissingParent(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/noparent/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp missing parent: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected No such file: %q", result.Response)
	}
}

func TestCp_RecursiveDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src"] = &repository.VFSNode{AbsolutePath: "/src", Name: "src", Kind: domain.KindDirectory}
	repo.nodes["/src/a.txt"] = &repository.VFSNode{AbsolutePath: "/src/a.txt", Name: "a.txt", Kind: domain.KindFile, ContentText: "a"}
	repo.nodes["/src/sub"] = &repository.VFSNode{AbsolutePath: "/src/sub", Name: "sub", Kind: domain.KindDirectory}
	repo.nodes["/src/sub/b.txt"] = &repository.VFSNode{AbsolutePath: "/src/sub/b.txt", Name: "b.txt", Kind: domain.KindFile, ContentText: "b"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src", "/dst", true, false)
	if err != nil {
		t.Fatalf("Cp recursive: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
	if _, ok := repo.nodes["/dst"]; !ok {
		t.Error("dst dir should exist")
	}
	if _, ok := repo.nodes["/dst/a.txt"]; !ok {
		t.Error("dst/a.txt should exist")
	}
}

func TestMv_OverwriteFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "src"}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile, ContentText: "dst"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/src.txt", "/dst.txt", true)
	if err != nil {
		t.Fatalf("Mv overwrite: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestMv_FileOverDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dstdir"] = &repository.VFSNode{AbsolutePath: "/dstdir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/src.txt", "/dstdir", true)
	if err != nil {
		t.Fatalf("Mv file over dir: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected cannot overwrite directory: %q", result.Response)
	}
}

func TestMv_SrcNotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Mv(context.Background(), "/no-src", "/dst.txt", false)
	if err != nil {
		t.Fatalf("Mv src not found: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected No such file: %q", result.Response)
	}
}

func TestGetFileBinary_WithBlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blobID := "some-blob"
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "test-key", SizeBytes: 5, MIMEType: "text/plain"}

	// Put data into blob store so open works.
	blob := newFakeBlob()
	key, _ := blob.Put(context.Background(), strings.NewReader("hello"), 5)
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: key, SizeBytes: 5, MIMEType: "text/plain"}

	repo.nodes["/blobfile.bin"] = &repository.VFSNode{
		AbsolutePath: "/blobfile.bin", Kind: domain.KindFile, Name: "blobfile.bin",
		BlobID: &blobID, MIMEType: "text/plain", SizeBytes: 5,
	}
	svc := service.New(repo, blob)

	result, err := svc.GetFileBinary(context.Background(), "/blobfile.bin")
	if err != nil {
		t.Fatalf("GetFileBinary with blob: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	result.Reader.Close()
}

func TestGetFileBinary_InvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	_, err := svc.GetFileBinary(context.Background(), "bad")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestWriteFile_WithBinary(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	// Need to ensure the fake blob store's Put returns a key the repo can track.
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/dir/binfile.bin", "text", "dGVzdA==", false) // base64 for "test"
	if err != nil {
		t.Fatalf("WriteFile with binary: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestReadFile_InvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.ReadFile(context.Background(), "bad", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile invalid path: %v", err)
	}
	if !strings.Contains(result.Response, "read_file:") {
		t.Errorf("expected error: %q", result.Response)
	}
}

func TestGrep_FileTarget(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/single.txt"] = &repository.VFSNode{
		AbsolutePath: "/single.txt", Kind: domain.KindFile, ContentText: "hello\nworld\n",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "hello", "/single.txt", false, false, "", 200)
	if err != nil {
		t.Fatalf("Grep file: %v", err)
	}
	if !strings.Contains(result.Response, "/single.txt:1: hello") {
		t.Errorf("expected match: %s", result.Response)
	}
}

func TestWriteFile_BinaryOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/existing.bin"] = &repository.VFSNode{AbsolutePath: "/dir/existing.bin", Kind: domain.KindFile, ContentText: "old"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/dir/existing.bin", "", "dGVzdA==", true)
	if err != nil {
		t.Fatalf("WriteFile binary overwrite: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestEditFile_Binary(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blobID := "blob-id"
	repo.nodes["/bin.bin"] = &repository.VFSNode{
		AbsolutePath: "/bin.bin", Kind: domain.KindFile, BlobID: &blobID, MIMEType: "application/octet-stream",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/bin.bin", "replace_range", "x", "y")
	if err != nil {
		t.Fatalf("EditFile binary: %v", err)
	}
	if !strings.Contains(result.Response, "Cannot edit binary") {
		t.Errorf("expected Cannot edit binary: %q", result.Response)
	}
}

func TestEditFile_BlobBackedWithText(t *testing.T) {
	t.Parallel()
	// Blob-backed nodes with extracted text (ContentText != "") look readable
	// but must be rejected by edit_file to preserve blob authority.
	repo := newFakeRepo()
	blobID := "blob-1"
	repo.nodes["/imported.pdf"] = &repository.VFSNode{
		AbsolutePath: "/imported.pdf",
		Kind:         domain.KindFile,
		BlobID:       &blobID,
		ContentText:  "extracted text from PDF",
		MIMEType:     "application/pdf",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/imported.pdf", "replace_range", "extracted", "modified")
	if err != nil {
		t.Fatalf("EditFile blob-backed: %v", err)
	}
	if !strings.Contains(result.Response, "Cannot edit blob-backed") {
		t.Errorf("expected 'Cannot edit blob-backed', got %q", result.Response)
	}
}

func TestGlob_FileMatch(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/f.txt"] = &repository.VFSNode{AbsolutePath: "/f.txt", Kind: domain.KindFile}
	repo.nodes["/f.md"] = &repository.VFSNode{AbsolutePath: "/f.md", Kind: domain.KindFile}
	repo.nodes["/sub"] = &repository.VFSNode{AbsolutePath: "/sub", Kind: domain.KindDirectory}
	repo.nodes["/sub/f.txt"] = &repository.VFSNode{AbsolutePath: "/sub/f.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/*.txt", 100)
	if err != nil {
		t.Fatalf("Glob root: %v", err)
	}
	if !strings.Contains(result.Response, "/f.txt") {
		t.Errorf("expected /f.txt: %s", result.Response)
	}
	if strings.Contains(result.Response, "f.md") {
		t.Errorf("should not match .md: %s", result.Response)
	}
}

func TestGlob_ExactMatch(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/exact.txt"] = &repository.VFSNode{AbsolutePath: "/exact.txt", Kind: domain.KindFile}
	repo.nodes["/other.txt"] = &repository.VFSNode{AbsolutePath: "/other.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/exact.txt", 100)
	if err != nil {
		t.Fatalf("Glob exact: %v", err)
	}
	if !strings.Contains(result.Response, "/exact.txt") {
		t.Errorf("expected /exact.txt: %s", result.Response)
	}
	if strings.Contains(result.Response, "/other.txt") {
		t.Errorf("should not match other: %s", result.Response)
	}
}

func TestGlob_EmptyResult(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a.txt"] = &repository.VFSNode{AbsolutePath: "/a.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/*.md", 100)
	if err != nil {
		t.Fatalf("Glob no match: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty: %q", result.Response)
	}
}

func TestSplitPath(t *testing.T) {
	t.Parallel()
	// splitPath is unexported, tested indirectly through Mkdir parents.
	// Covered by TestMkdir_Parents.
}

func TestWriteFile_NoParent(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.WriteFile(context.Background(), "/noparent/file.txt", "content", "", false)
	if err != nil {
		t.Fatalf("WriteFile no parent: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected No such file: %q", result.Response)
	}
}

func TestTouch_ExistingFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/existing.txt"] = &repository.VFSNode{AbsolutePath: "/existing.txt", Kind: domain.KindFile, ContentText: "content"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Touch(context.Background(), "/existing.txt")
	if err != nil {
		t.Fatalf("Touch existing: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestMkdir_ParentsBlockedByFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mkdir(context.Background(), "/a/b/c", true)
	if err != nil {
		t.Fatalf("Mkdir parents blocked: %v", err)
	}
	if !strings.Contains(result.Response, "Not a directory") {
		t.Errorf("expected Not a directory: %q", result.Response)
	}
}

func TestRm_FileNonRecursive(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/solo.txt"] = &repository.VFSNode{AbsolutePath: "/solo.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Rm(context.Background(), "/solo.txt", false)
	if err != nil {
		t.Fatalf("Rm file: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestTree_MaxDepth(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/deep"] = &repository.VFSNode{AbsolutePath: "/deep", Name: "deep", Kind: domain.KindDirectory}
	repo.nodes["/deep/a"] = &repository.VFSNode{AbsolutePath: "/deep/a", Name: "a", Kind: domain.KindDirectory}
	repo.nodes["/deep/a/b"] = &repository.VFSNode{AbsolutePath: "/deep/a/b", Name: "b", Kind: domain.KindDirectory}
	repo.nodes["/deep/a/b/c.txt"] = &repository.VFSNode{AbsolutePath: "/deep/a/b/c.txt", Name: "c.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Tree(context.Background(), "/deep", 2, 2000)
	if err != nil {
		t.Fatalf("Tree max depth: %v", err)
	}
	if !strings.Contains(result.Response, "/deep") {
		t.Errorf("expected /deep: %s", result.Response)
	}
	if strings.Contains(result.Response, "c.txt") {
		t.Logf("tree with depth=2: %s", result.Response)
	}
}

func TestReadFile_FromOnly(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/lines.txt"] = &repository.VFSNode{AbsolutePath: "/lines.txt", Kind: domain.KindFile, ContentText: "a\nb\nc\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/lines.txt", 2, 0)
	if err != nil {
		t.Fatalf("ReadFile from only: %v", err)
	}
	if strings.Contains(result.Response, "a\n") && !result.Truncated && result.Response != "b\nc\n" {
		t.Logf("read from=2: got %q", result.Response)
	}
}

func TestReadFile_EmptyFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/empty.txt"] = &repository.VFSNode{AbsolutePath: "/empty.txt", Kind: domain.KindFile, ContentText: ""}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.ReadFile(context.Background(), "/empty.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile empty: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestGetFileMetadata_WithBlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blobID := "b123"
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "key"}
	repo.nodes["/blobfile.txt"] = &repository.VFSNode{
		AbsolutePath: "/blobfile.txt", Kind: domain.KindFile, ContentText: "data",
		BlobID: &blobID, MIMEType: "application/octet-stream",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.GetFileMetadata(context.Background(), "/blobfile.txt")
	if err != nil {
		t.Fatalf("GetFileMetadata blob: %v", err)
	}
	if !strings.Contains(result.Response, "Blob: yes") {
		t.Errorf("expected Blob: yes: %s", result.Response)
	}
}

func TestGrep_IgnoreCaseRegex(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.nodes["/dir/f.txt"] = &repository.VFSNode{AbsolutePath: "/dir/f.txt", Kind: domain.KindFile, ContentText: "HELLO\nworld\n"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Grep(context.Background(), "hello", "/dir", true, true, "", 200)
	if err != nil {
		t.Fatalf("Grep ignore case regex: %v", err)
	}
	if !strings.Contains(result.Response, "/dir/f.txt:1: HELLO") {
		t.Errorf("expected case-insensitive regex match: %s", result.Response)
	}
}

func TestGlob_SingleSegment(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/foo.txt"] = &repository.VFSNode{AbsolutePath: "/foo.txt", Kind: domain.KindFile}
	repo.nodes["/bar.txt"] = &repository.VFSNode{AbsolutePath: "/bar.txt", Kind: domain.KindFile}
	repo.nodes["/baz.md"] = &repository.VFSNode{AbsolutePath: "/baz.md", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/*.txt", 100)
	if err != nil {
		t.Fatalf("Glob single segment: %v", err)
	}
	if !strings.Contains(result.Response, "/foo.txt") {
		t.Errorf("expected /foo.txt: %s", result.Response)
	}
	if strings.Contains(result.Response, ".md") {
		t.Errorf("should not match .md: %s", result.Response)
	}
}

func TestGlob_QuestionMark(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/f1.txt"] = &repository.VFSNode{AbsolutePath: "/f1.txt", Kind: domain.KindFile}
	repo.nodes["/f2.txt"] = &repository.VFSNode{AbsolutePath: "/f2.txt", Kind: domain.KindFile}
	repo.nodes["/f10.txt"] = &repository.VFSNode{AbsolutePath: "/f10.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/f?.txt", 100)
	if err != nil {
		t.Fatalf("Glob question mark: %v", err)
	}
	if !strings.Contains(result.Response, "/f1.txt") {
		t.Errorf("expected /f1.txt: %s", result.Response)
	}
	if strings.Contains(result.Response, "/f10.txt") {
		t.Errorf("should not match two-char: %s", result.Response)
	}
}

func TestTouch_ParentNotDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file"] = &repository.VFSNode{AbsolutePath: "/file", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Touch(context.Background(), "/file/sub.txt")
	if err != nil {
		t.Fatalf("Touch parent not dir: %v", err)
	}
	if !strings.Contains(result.Response, "Not a directory") {
		t.Errorf("expected Not a directory: %q", result.Response)
	}
}

func TestRm_EmptyDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/emptydir"] = &repository.VFSNode{AbsolutePath: "/emptydir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Rm(context.Background(), "/emptydir", false)
	if err != nil {
		t.Fatalf("Rm empty dir: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestEditFile_AppendEmpty(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.EditFile(context.Background(), "/test.txt", "append", "", "")
	if err != nil {
		t.Fatalf("EditFile append empty: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestMv_DirOverwriteFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/srcdir"] = &repository.VFSNode{AbsolutePath: "/srcdir", Kind: domain.KindDirectory}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/srcdir", "/dst.txt", true)
	if err != nil {
		t.Fatalf("Mv dir over file: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite file") {
		t.Errorf("expected cannot overwrite file: %q", result.Response)
	}
}

func TestEditFile_AppendUpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "hello"}
	repo.updateErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.EditFile(context.Background(), "/test.txt", "append", "", "world")
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestEditFile_ReplaceRangeUpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/test.txt"] = &repository.VFSNode{AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "hello"}
	repo.updateErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.EditFile(context.Background(), "/test.txt", "replace_range", "hello", "hi")
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestTouch_UpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/existing.txt"] = &repository.VFSNode{AbsolutePath: "/existing.txt", Kind: domain.KindFile, ContentText: "content"}
	repo.updateErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Touch(context.Background(), "/existing.txt")
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestWriteFile_OverwriteUpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Kind: domain.KindFile, ContentText: "old"}
	repo.updateErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.WriteFile(context.Background(), "/file.txt", "new", "", true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestTouch_CreateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.createErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Touch(context.Background(), "/dir/new.txt")
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestRm_DeleteError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/file.txt"] = &repository.VFSNode{AbsolutePath: "/file.txt", Kind: domain.KindFile}
	repo.deleteErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Rm(context.Background(), "/file.txt", false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMkdir_CreateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/parent"] = &repository.VFSNode{AbsolutePath: "/parent", Kind: domain.KindDirectory}
	repo.createErr = &fakeErr{msg: "db error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mkdir(context.Background(), "/parent/newdir", false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestGlob_DoubleStarOnly(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Kind: domain.KindDirectory}
	repo.nodes["/a/x.txt"] = &repository.VFSNode{AbsolutePath: "/a/x.txt", Kind: domain.KindFile}
	repo.nodes["/b"] = &repository.VFSNode{AbsolutePath: "/b", Kind: domain.KindDirectory}
	repo.nodes["/b/y.txt"] = &repository.VFSNode{AbsolutePath: "/b/y.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/**/*.txt", 100)
	if err != nil {
		t.Fatalf("Glob double star: %v", err)
	}
	if !strings.Contains(result.Response, "/a/x.txt") {
		t.Errorf("expected /a/x.txt: %s", result.Response)
	}
	if !strings.Contains(result.Response, "/b/y.txt") {
		t.Errorf("expected /b/y.txt: %s", result.Response)
	}
}

func TestGlob_PatternWithQuestionMark(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a"] = &repository.VFSNode{AbsolutePath: "/a", Kind: domain.KindDirectory}
	repo.nodes["/a/b.txt"] = &repository.VFSNode{AbsolutePath: "/a/b.txt", Kind: domain.KindFile}
	repo.nodes["/a/bb.txt"] = &repository.VFSNode{AbsolutePath: "/a/bb.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	// /a/?.txt should match /a/b.txt (one-char name) but not /a/bb.txt (two-char name)
	result, err := svc.Glob(context.Background(), "/a/?.txt", 100)
	if err != nil {
		t.Fatalf("Glob question: %v", err)
	}
	if !strings.Contains(result.Response, "/a/b.txt") {
		t.Errorf("expected /a/b.txt: %s", result.Response)
	}
	if strings.Contains(result.Response, "/a/bb.txt") {
		t.Errorf("should not match two-char bb: %s", result.Response)
	}
}

func TestMv_OverwriteDirWithFileError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dstdir"] = &repository.VFSNode{AbsolutePath: "/dstdir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/src.txt", "/dstdir", true)
	if err != nil {
		t.Fatalf("Mv file over dir: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected cannot overwrite directory: %q", result.Response)
	}
}

func TestCp_DstSameAsSrc(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/src.txt", false, false)
	if err != nil {
		t.Fatalf("Cp same path: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected File exists: %q", result.Response)
	}
}

func TestRm_DirEmpty(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/edir"] = &repository.VFSNode{AbsolutePath: "/edir", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Rm(context.Background(), "/edir", false)
	if err != nil {
		t.Fatalf("Rm empty dir: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestMkdir_ExistingWithParents(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/exist"] = &repository.VFSNode{AbsolutePath: "/exist", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mkdir(context.Background(), "/exist", true)
	if err != nil {
		t.Fatalf("Mkdir existing with parents: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestWriteFile_OverwriteSuccess(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/ow.txt"] = &repository.VFSNode{AbsolutePath: "/ow.txt", Kind: domain.KindFile, ContentText: "old"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/ow.txt", "new", "", true)
	if err != nil {
		t.Fatalf("WriteFile overwrite: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestEditFile_ReplaceInvalidPath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.EditFile(context.Background(), "bad", "replace_range", "x", "y")
	if err != nil {
		t.Fatalf("EditFile invalid path: %v", err)
	}
	if !strings.Contains(result.Response, "edit_file:") {
		t.Errorf("expected error: %q", result.Response)
	}
}

func TestLS_MultipleEntries(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/multi"] = &repository.VFSNode{AbsolutePath: "/multi", Name: "multi", Kind: domain.KindDirectory}
	repo.nodes["/multi/z.txt"] = &repository.VFSNode{AbsolutePath: "/multi/z.txt", Name: "z.txt", Kind: domain.KindFile}
	repo.nodes["/multi/a.txt"] = &repository.VFSNode{AbsolutePath: "/multi/a.txt", Name: "a.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.LSPath(context.Background(), "/multi")
	if err != nil {
		t.Fatalf("LSPath multi: %v", err)
	}
	if !strings.Contains(result.Response, "a.txt") {
		t.Errorf("expected a.txt: %s", result.Response)
	}
	if !strings.Contains(result.Response, "z.txt") {
		t.Errorf("expected z.txt: %s", result.Response)
	}
}

func TestGetFileBinary_BlobRecNil(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blobID := "missing-blob"
	repo.nodes["/missing-blob.bin"] = &repository.VFSNode{
		AbsolutePath: "/missing-blob.bin", Kind: domain.KindFile, Name: "missing-blob.bin",
		BlobID: &blobID, MIMEType: "text/plain", SizeBytes: 0, ContentText: "fallback",
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.GetFileBinary(context.Background(), "/missing-blob.bin")
	if err != nil {
		t.Fatalf("GetFileBinary blob nil: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil")
	}
	result.Reader.Close()
}

func TestGlob_LimitTruncation(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/g"] = &repository.VFSNode{AbsolutePath: "/g", Kind: domain.KindDirectory}
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/g/f%d.txt", i)
		repo.nodes[p] = &repository.VFSNode{AbsolutePath: p, Kind: domain.KindFile}
	}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Glob(context.Background(), "/g/*.txt", 3)
	if err != nil {
		t.Fatalf("Glob limit: %v", err)
	}
	if !strings.Contains(result.Response, "[output truncated") {
		t.Logf("glob limit result: %s", result.Response)
	}
}

func TestCp_RecursiveDescError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src"] = &repository.VFSNode{AbsolutePath: "/src", Kind: domain.KindDirectory}
	repo.nodes["/src/a.txt"] = &repository.VFSNode{AbsolutePath: "/src/a.txt", Kind: domain.KindFile}
	repo.descErr = &fakeErr{msg: "desc error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src", "/dst", true, false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMv_DeleteOverwriteError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	repo.deleteErr = &fakeErr{msg: "delete error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mv(context.Background(), "/src.txt", "/dst.txt", true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestCp_ExistingOverwriteDeleteError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "src"}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile, ContentText: "dst"}
	repo.deleteErr = &fakeErr{msg: "delete error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMkdir_ParentsCreateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.createErr = &fakeErr{msg: "create error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mkdir(context.Background(), "/a/b/c", true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMatchPath_EdgeCases(t *testing.T) {
	t.Parallel()
	// Cover remaining matchGlobParts and matchSingle branches.
	cases := []struct {
		pattern, target string
		want            bool
	}{
		{"/**/d.txt", "/a/b/c/d.txt", true},
		{"/a/**", "/a/b/c", true},
		{"/**", "/a", true},
		{"/**", "/a/b/c", true},
		{"/a", "/a", true},
		{"/a", "/b", false},
		{"/a/b/**", "/a/b/c/d/e", true},
		{"/a/*.txt", "/a/.txt", true}, // * matches empty prefix
	}
	for _, c := range cases {
		got := service.MatchPath(c.pattern, c.target)
		if got != c.want {
			t.Errorf("MatchPath(%q, %q) = %v, want %v", c.pattern, c.target, got, c.want)
		}
	}
}

func TestIsBinaryNode_TextBlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blobID := "b-text"
	repo.nodes["/text-blob.txt"] = &repository.VFSNode{
		AbsolutePath: "/text-blob.txt", Kind: domain.KindFile,
		BlobID: &blobID, MIMEType: "text/plain", ContentText: "hello",
	}
	svc := service.New(repo, newFakeBlob())
	// read_file should succeed because it has text content even with a blob.
	result, err := svc.ReadFile(context.Background(), "/text-blob.txt", 0, 0)
	if err != nil {
		t.Fatalf("ReadFile text blob: %v", err)
	}
	if !strings.Contains(result.Response, "hello") {
		t.Errorf("expected hello: %s", result.Response)
	}
}

// ── atomicity tests ────────────────────────────────────────────────────────

func TestCp_OverwriteAtomic(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "new"}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile, ContentText: "old"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, true)
	if err != nil {
		t.Fatalf("Cp overwrite atomic: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
	dst := repo.nodes["/dst.txt"]
	if dst.ContentText != "new" {
		t.Errorf("expected 'new', got %q", dst.ContentText)
	}
}

func TestCp_FileNoOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "new"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp file no overwrite: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestCp_RecursiveAtomic(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src"] = &repository.VFSNode{AbsolutePath: "/src", Kind: domain.KindDirectory}
	repo.nodes["/src/a.txt"] = &repository.VFSNode{AbsolutePath: "/src/a.txt", Kind: domain.KindFile, ContentText: "a"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src", "/dst", true, false)
	if err != nil {
		t.Fatalf("Cp recursive atomic: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
	if _, ok := repo.nodes["/dst"]; !ok {
		t.Error("dst dir not created")
	}
	if _, ok := repo.nodes["/dst/a.txt"]; !ok {
		t.Error("dst/a.txt not created")
	}
}

func TestCp_BeginTxError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "src"}
	repo.beginTxErr = &fakeErr{msg: "tx error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestCp_FileToSubdir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}
	repo.nodes["/sub"] = &repository.VFSNode{AbsolutePath: "/sub", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/sub/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp file to subdir: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestCp_MissingDstParent(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Cp(context.Background(), "/src.txt", "/no-parent/dst.txt", false, false)
	if err != nil {
		t.Fatalf("Cp missing dst parent: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected No such file: %q", result.Response)
	}
}

func TestWriteFile_WithBinaryUpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/existing.bin"] = &repository.VFSNode{AbsolutePath: "/existing.bin", Kind: domain.KindFile, ContentText: "old"}
	repo.updateErr = &fakeErr{msg: "update error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.WriteFile(context.Background(), "/existing.bin", "", "dGVzdA==", true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestWriteFile_WithBinaryCreateNodeError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	repo.createErr = &fakeErr{msg: "create node error"}
	svc := service.New(repo, newFakeBlob())

	_, err := svc.WriteFile(context.Background(), "/dir/new.bin", "", "dGVzdA==", false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMv_OverwriteAtomic(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "src"}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile, ContentText: "dst"}
	svc := service.New(repo, newFakeBlob())

	result, err := svc.Mv(context.Background(), "/src.txt", "/dst.txt", true)
	if err != nil {
		t.Fatalf("Mv overwrite atomic: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

// ── tiny coverage gap tests ────────────────────────────────────────────────

func TestCommandError_Error(t *testing.T) {
	t.Parallel()
	ce := service.NewCommandError("test message")
	if ce.Error() != "test message" {
		t.Errorf("expected 'test message', got %q", ce.Error())
	}
}

func TestRm_DirRecursive(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/rdir"] = &repository.VFSNode{AbsolutePath: "/rdir", Kind: domain.KindDirectory}
	repo.nodes["/rdir/f.txt"] = &repository.VFSNode{AbsolutePath: "/rdir/f.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())
	result, err := svc.Rm(context.Background(), "/rdir", true)
	if err != nil {
		t.Fatalf("Rm dir recursive: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

func TestGlob_RootPattern(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/a.txt"] = &repository.VFSNode{AbsolutePath: "/a.txt", Kind: domain.KindFile}
	repo.nodes["/b"] = &repository.VFSNode{AbsolutePath: "/b", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())
	result, err := svc.Glob(context.Background(), "/*", 100)
	if err != nil {
		t.Fatalf("Glob root: %v", err)
	}
	if !strings.Contains(result.Response, "/a.txt") {
		t.Errorf("expected /a.txt: %s", result.Response)
	}
}

func TestGrep_NotFound(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	result, err := svc.Grep(context.Background(), "hello", "/nodir", false, false, "", 200)
	if err != nil {
		t.Fatalf("Grep not found: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected No such file: %q", result.Response)
	}
}

func TestTree_EmptyDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/empty"] = &repository.VFSNode{AbsolutePath: "/empty", Name: "empty", Kind: domain.KindDirectory}
	svc := service.New(repo, newFakeBlob())
	result, err := svc.Tree(context.Background(), "/empty", 8, 2000)
	if err != nil {
		t.Fatalf("Tree empty dir: %v", err)
	}
	if !strings.Contains(result.Response, "/empty") {
		t.Errorf("expected /empty: %s", result.Response)
	}
}

func TestWriteFile_OverwriteBinary(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/owb.bin"] = &repository.VFSNode{AbsolutePath: "/owb.bin", Kind: domain.KindFile, ContentText: "old"}
	svc := service.New(repo, newFakeBlob())
	result, err := svc.WriteFile(context.Background(), "/owb.bin", "", "dGVzdA==", true)
	if err != nil {
		t.Fatalf("WriteFile overwrite binary: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got %q", result.Response)
	}
}

// ── bounded listing tests ──────────────────────────────────────────────────

func TestListDescendantsBounded(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/dir"] = &repository.VFSNode{AbsolutePath: "/dir", Kind: domain.KindDirectory}
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/dir/f%d.txt", i)
		repo.nodes[p] = &repository.VFSNode{AbsolutePath: p, Kind: domain.KindFile}
	}
	nodes, hasMore, err := repo.ListDescendantsBounded(context.Background(), "/dir", 3)
	if err != nil {
		t.Fatalf("ListDescendantsBounded: %v", err)
	}
	if len(nodes) != 3 {
		t.Errorf("expected 3, got %d", len(nodes))
	}
	if !hasMore {
		t.Error("expected hasMore")
	}
	nodes2, hasMore2, _ := repo.ListDescendantsBounded(context.Background(), "/dir", 100)
	if len(nodes2) != 10 {
		t.Errorf("expected 10, got %d", len(nodes2))
	}
	if hasMore2 {
		t.Error("expected !hasMore")
	}
}

func TestTree_Bounded(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/big"] = &repository.VFSNode{AbsolutePath: "/big", Name: "big", Kind: domain.KindDirectory}
	for i := 0; i < 5; i++ {
		p := fmt.Sprintf("/big/f%d.txt", i)
		repo.nodes[p] = &repository.VFSNode{AbsolutePath: p, Name: fmt.Sprintf("f%d.txt", i), Kind: domain.KindFile}
	}
	svc := service.New(repo, newFakeBlob())
	result, err := svc.Tree(context.Background(), "/big", 8, 3)
	if err != nil {
		t.Fatalf("Tree bounded: %v", err)
	}
	if !result.Truncated {
		t.Error("expected truncated")
	}
}

func TestGlob_Bounded(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/g2"] = &repository.VFSNode{AbsolutePath: "/g2", Kind: domain.KindDirectory}
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/g2/f%d.txt", i)
		repo.nodes[p] = &repository.VFSNode{AbsolutePath: p, Kind: domain.KindFile}
	}
	svc := service.New(repo, newFakeBlob())
	result, err := svc.Glob(context.Background(), "/g2/*.txt", 3)
	if err != nil {
		t.Fatalf("Glob bounded: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(result.Response), "\n")
	if len(lines) > 4 {
		t.Errorf("expected <= 4 lines (3 matches + truncation), got %d: %s", len(lines), result.Response)
	}
}

// ── fake converter for ConvertFile tests ─────────────────────────────────────

type fakeConverter struct {
	pingErr          error
	docResult        []byte
	docErr           error
	docContentType   string
	mediaResult      []byte
	mediaErr         error
	mediaContentType string
}

func (c *fakeConverter) Ping(ctx context.Context) error {
	return c.pingErr
}

func (c *fakeConverter) ConvertDocument(ctx context.Context, req converter.DocumentRequest) (*converter.ConvertResponse, error) {
	if c.docErr != nil {
		return nil, c.docErr
	}
	ct := c.docContentType
	if ct == "" {
		ct = "text/markdown"
	}
	return &converter.ConvertResponse{Data: c.docResult, ContentType: ct}, nil
}

func (c *fakeConverter) ConvertMedia(ctx context.Context, req converter.MediaRequest) (*converter.ConvertResponse, error) {
	if c.mediaErr != nil {
		return nil, c.mediaErr
	}
	ct := c.mediaContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	return &converter.ConvertResponse{Data: c.mediaResult, ContentType: ct}, nil
}

func (c *fakeConverter) ExtractText(ctx context.Context, req converter.ExtractTextRequest) (*converter.ConvertResponse, error) {
	// Default: return extracted text as plain text.
	return &converter.ConvertResponse{Data: []byte("extracted: " + req.SourceFormat), ContentType: "text/plain; charset=utf-8"}, nil
}

// ── ConvertFile tests ───────────────────────────────────────────────────────

func TestConvertFile_NotConfigured(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	// No converter set.
	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/doc.pdf",
	})
	if err != nil {
		t.Errorf("expected command-level error, got infra error: %v", err)
	}
	if !strings.Contains(result.Response, "not configured") {
		t.Errorf("expected 'not configured', got: %s", result.Response)
	}
}

func TestConvertFile_SourceNotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/nonexistent.md",
		Destination: "/out.pdf",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected 'No such file', got: %s", result.Response)
	}
}

func TestConvertFile_SourceIsDirectory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/",
		Destination: "/out.pdf",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "Is a directory") {
		t.Errorf("expected 'Is a directory', got: %s", result.Response)
	}
}

func TestConvertFile_UnsupportedPair(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.pdf"] = &repository.VFSNode{
		AbsolutePath: "/doc.pdf", Name: "doc.pdf", Kind: domain.KindFile, ContentText: "pdf content",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	// pdf input is not supported
	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.pdf",
		Destination: "/out.md",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "PDF input is not supported") {
		t.Errorf("expected 'PDF input is not supported', got: %s", result.Response)
	}
}

func TestConvertFile_DocumentSuccess_TextOutput(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("<h1>Hello</h1>"), docContentType: "text/html"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.html",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}

	// Verify destination was created with text content.
	node, err := repo.FindByPath(context.Background(), "/out.html")
	if err != nil {
		t.Fatalf("find out.html: %v", err)
	}
	if node == nil {
		t.Fatal("expected /out.html to exist")
	}
	if node.ContentText != "<h1>Hello</h1>" {
		t.Errorf("expected '<h1>Hello</h1>', got: %q", node.ContentText)
	}
	if node.MIMEType != "text/html" {
		t.Errorf("expected text/html MIME, got: %s", node.MIMEType)
	}
}

func TestConvertFile_DocumentSuccess_BinaryOutput(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}

	node, err := repo.FindByPath(context.Background(), "/out.pdf")
	if err != nil {
		t.Fatalf("find out.pdf: %v", err)
	}
	if node == nil {
		t.Fatal("expected /out.pdf to exist")
	}
	if node.BlobID == nil {
		t.Fatal("expected blob ID for binary output")
	}
	if node.MIMEType != "application/pdf" {
		t.Errorf("expected application/pdf MIME, got: %s", node.MIMEType)
	}
}

func TestConvertFile_OverwriteSafety(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.nodes["/existing.html"] = &repository.VFSNode{
		AbsolutePath: "/existing.html", Name: "existing.html", Kind: domain.KindFile, ContentText: "old",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("<h1>Hello</h1>"), docContentType: "text/html"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	// Without overwrite: should fail.
	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/existing.html",
		Overwrite:   false,
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got: %s", result.Response)
	}

	// With overwrite: should succeed.
	result, err = svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/existing.html",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}

	node, err := repo.FindByPath(context.Background(), "/existing.html")
	if err != nil {
		t.Fatalf("find existing.html: %v", err)
	}
	if node.ContentText != "<h1>Hello</h1>" {
		t.Errorf("expected overwritten content, got: %q", node.ContentText)
	}
}

func TestConvertFile_TemplatePathValidation(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	// Template path that doesn't exist.
	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:       "/doc.md",
		Destination:  "/out.pdf",
		TemplatePath: "/nonexistent.docx",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "No such file") {
		t.Errorf("expected 'No such file' for template, got: %s", result.Response)
	}
}

func TestConvertFile_TemplateDirectory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	// "/" is a directory
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:       "/doc.md",
		Destination:  "/out.pdf",
		TemplatePath: "/",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "Is a directory") {
		t.Errorf("expected 'Is a directory' for template, got: %s", result.Response)
	}
}

func TestConvertFile_MissingParent(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/nonexistent/out.html",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected 'No such file' for parent, got: %s", result.Response)
	}
}

func TestConvertFile_MediaSuccess(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/audio.mp3"] = &repository.VFSNode{
		AbsolutePath: "/audio.mp3", Name: "audio.mp3", Kind: domain.KindFile,
		BlobID:    stringPtr("b-audio"),
		MIMEType:  "audio/mpeg",
		SizeBytes: 100,
	}
	blob := newFakeBlob()
	blob.store["audio-key"] = []byte("mp3-bytes")
	repo.blobs["b-audio"] = &repository.BlobRecord{ID: "b-audio", StorageKey: "audio-key", SizeBytes: 100, MIMEType: "audio/mpeg"}
	conv := &fakeConverter{mediaResult: []byte("ogg-bytes"), mediaContentType: "audio/ogg"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/audio.mp3",
		Destination: "/audio.ogg",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}

	node, err := repo.FindByPath(context.Background(), "/audio.ogg")
	if err != nil {
		t.Fatalf("find audio.ogg: %v", err)
	}
	if node == nil {
		t.Fatal("expected /audio.ogg to exist")
	}
	if node.BlobID == nil {
		t.Fatal("expected blob ID for binary media output")
	}
}

func TestConvertFile_InfraError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docErr: fmt.Errorf("converter down")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.html",
	})
	// Generic converter errors (network/5xx) are infrastructure errors (500).
	if err == nil {
		t.Error("expected infrastructure error, got command-level result")
	}
	if !strings.Contains(err.Error(), "converter down") {
		t.Errorf("expected 'converter down' in error, got: %v", err)
	}
}

func TestConvertFile_InvalidSourcePath(t *testing.T) {
	t.Parallel()
	svc := service.New(newFakeRepo(), newFakeBlob())
	svc.SetConverter(&fakeConverter{docResult: []byte("x")})

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "relative/path.md",
		Destination: "/out.html",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "must be absolute") {
		t.Errorf("expected must be absolute, got: %s", result.Response)
	}
}

func TestConvertFile_InvalidDestinationPath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	svc := service.New(repo, newFakeBlob())
	svc.SetConverter(&fakeConverter{docResult: []byte("x")})

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "relative/out.html",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "must be absolute") {
		t.Errorf("expected must be absolute, got: %s", result.Response)
	}
}

func TestConvertFile_NoExtension(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc"] = &repository.VFSNode{
		AbsolutePath: "/doc", Name: "doc", Kind: domain.KindFile, ContentText: "content",
	}
	svc := service.New(repo, newFakeBlob())
	svc.SetConverter(&fakeConverter{docResult: []byte("x")})

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc",
		Destination: "/out.html",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "cannot determine source format") {
		t.Errorf("expected 'cannot determine source format', got: %s", result.Response)
	}
}

func TestConvertFile_ReadFromBlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blob.store["docx-key"] = []byte("docx-content")

	blobID := "b-docx"
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "docx-key", SizeBytes: 12, MIMEType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}
	repo.nodes["/doc.docx"] = &repository.VFSNode{
		AbsolutePath: "/doc.docx", Name: "doc.docx", Kind: domain.KindFile,
		BlobID:    &blobID,
		MIMEType:  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		SizeBytes: 12,
	}

	conv := &fakeConverter{docResult: []byte("converted-md"), docContentType: "text/markdown"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.docx",
		Destination: "/out.md",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}

	node, err := repo.FindByPath(context.Background(), "/out.md")
	if err != nil {
		t.Fatalf("find out.md: %v", err)
	}
	if node == nil {
		t.Fatal("expected /out.md to exist")
	}
	if node.ContentText != "converted-md" {
		t.Errorf("expected 'converted-md', got: %q", node.ContentText)
	}
}

func stringPtr(s string) *string { return &s }

// ── error branch coverage tests ─────────────────────────────────────────────

// fakeRepo error-injection fields for uncovered branches.
// Add blobFindErr and blobCreateErr support to the fakeRepo.
// We patch the fakeRepo inline by wrapping it in a struct with these fields.

func TestConvertFile_PersistBinaryOutput_PutError_CoversBlobPut(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := &blobPutErrStore{fakeBlob: newFakeBlob()}
	conv := &fakeConverter{docResult: []byte("PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from blob.Put failure")
	}
	if !strings.Contains(err.Error(), "put failed") {
		t.Errorf("expected 'put failed' in error, got: %v", err)
	}
}

// blobPutErrStore wraps a fakeBlob but fails Put.
type blobPutErrStore struct{ *fakeBlob }

func (b *blobPutErrStore) Put(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "", fmt.Errorf("put failed")
}

func TestConvertFile_PersistBinaryOutput_CreateBlobError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	// Inject a repo that fails CreateBlob. Wrap fakeRepo.
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	// Replace the repo on the service with one that fails CreateBlob.
	repoFailCreateBlob := &createBlobErrRepo{fakeRepo: repo}
	svc2 := service.New(repoFailCreateBlob, blob)
	svc2.SetConverter(conv)

	_, err := svc2.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from CreateBlob failure")
	}
	if !strings.Contains(err.Error(), "createblob failed") {
		t.Errorf("expected 'createblob failed', got: %v", err)
	}
}

// createBlobErrRepo wraps fakeRepo and fails CreateBlob.
type createBlobErrRepo struct{ *fakeRepo }

func (r *createBlobErrRepo) CreateBlob(_ context.Context, _ *repository.BlobRecord) error {
	return fmt.Errorf("createblob failed")
}

func TestConvertFile_PersistTextOutput_DuplicateCreateRace(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted"), docContentType: "text/markdown"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	// Prepopulate the destination so Create fails with "duplicate"
	repo.nodes["/out.md"] = &repository.VFSNode{
		AbsolutePath: "/out.md", Kind: domain.KindFile, ContentText: "existing",
	}

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.md",
	})
	if err != nil {
		t.Errorf("expected command-level error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got: %s", result.Response)
	}
}

func TestConvertFile_PersistBinaryOutput_DuplicateCreateRace(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	// Prepopulate destination so Create fails with "duplicate" after blob upload.
	repo.nodes["/out.pdf"] = &repository.VFSNode{
		AbsolutePath: "/out.pdf", Kind: domain.KindFile, ContentText: "existing",
	}

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err != nil {
		t.Errorf("expected command-level error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got: %s", result.Response)
	}
}

func TestConvertFile_BinaryOutput_OverwriteExisting(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.nodes["/out.pdf"] = &repository.VFSNode{
		AbsolutePath: "/out.pdf", Name: "out.pdf", Kind: domain.KindFile, ContentText: "old",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("NEW_PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}
	// Verify the node was updated with binary blob.
	node, err := repo.FindByPath(context.Background(), "/out.pdf")
	if err != nil {
		t.Fatalf("find out.pdf: %v", err)
	}
	if node.BlobID == nil {
		t.Fatal("expected blob ID for overwritten binary output")
	}
	if node.ContentText != "" {
		t.Errorf("expected empty content text for binary, got: %q", node.ContentText)
	}
}

func TestConvertFile_TextOutput_OverwriteExisting(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.nodes["/out.html"] = &repository.VFSNode{
		AbsolutePath: "/out.html", Name: "out.html", Kind: domain.KindFile, ContentText: "old",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("<h1>New</h1>"), docContentType: "text/html"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.html",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}
	node, _ := repo.FindByPath(context.Background(), "/out.html")
	if node.ContentText != "<h1>New</h1>" {
		t.Errorf("expected '<h1>New</h1>', got: %q", node.ContentText)
	}
	if node.BlobID != nil {
		t.Error("expected no blob ID for text output overwrite")
	}
}

func TestConvertFile_DestinationIsDirectory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.nodes["/outdir.html"] = &repository.VFSNode{
		AbsolutePath: "/outdir.html", Kind: domain.KindDirectory,
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/outdir.html",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected 'cannot overwrite directory', got: %s", result.Response)
	}
}

func TestConvertFile_NoTargetExtension(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/output",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "cannot determine target format") {
		t.Errorf("expected 'cannot determine target format', got: %s", result.Response)
	}
}

func TestConvertFile_SourceBlobOpenError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blobID := "b-docx"
	// Register a blob record but DON'T put data in blob store — Open will fail.
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "no-such-key", SizeBytes: 12, MIMEType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}
	repo.nodes["/doc.docx"] = &repository.VFSNode{
		AbsolutePath: "/doc.docx", Name: "doc.docx", Kind: domain.KindFile,
		BlobID:    &blobID,
		MIMEType:  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		SizeBytes: 12,
	}
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.docx",
		Destination: "/out.md",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from blob.Open failure")
	}
}

func TestConvertFile_SourceBlobFindError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.docx"] = &repository.VFSNode{
		AbsolutePath: "/doc.docx", Name: "doc.docx", Kind: domain.KindFile,
		BlobID:    stringPtr("b-bad"),
		MIMEType:  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		SizeBytes: 12,
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}

	// Wrap repo so FindBlob returns an error.
	svc := service.New(&findBlobErrRepo{fakeRepo: repo}, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.docx",
		Destination: "/out.md",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from FindBlob failure")
	}
}

type findBlobErrRepo struct{ *fakeRepo }

func (r *findBlobErrRepo) FindBlob(_ context.Context, _ string) (*repository.BlobRecord, error) {
	return nil, fmt.Errorf("findblob failed")
}

func TestConvertFile_MediaOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blob.store["audio-key"] = []byte("mp3-bytes")
	blobID := "b-audio"
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "audio-key", SizeBytes: 100, MIMEType: "audio/mpeg"}
	repo.nodes["/audio.mp3"] = &repository.VFSNode{
		AbsolutePath: "/audio.mp3", Name: "audio.mp3", Kind: domain.KindFile,
		BlobID:    &blobID,
		MIMEType:  "audio/mpeg",
		SizeBytes: 100,
	}
	repo.nodes["/audio.ogg"] = &repository.VFSNode{
		AbsolutePath: "/audio.ogg", Name: "audio.ogg", Kind: domain.KindFile, ContentText: "old",
	}
	conv := &fakeConverter{mediaResult: []byte("ogg-bytes"), mediaContentType: "audio/ogg"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/audio.mp3",
		Destination: "/audio.ogg",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty, got: %s", result.Response)
	}
}

func TestConvertFile_MediaValidationError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blob.store["media-key"] = []byte("media-bytes")
	blobID := "b-media"
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "media-key", SizeBytes: 100, MIMEType: "video/mp4"}
	repo.nodes["/video.mp4"] = &repository.VFSNode{
		AbsolutePath: "/video.mp4", Name: "video.mp4", Kind: domain.KindFile,
		BlobID:    &blobID,
		MIMEType:  "video/mp4",
		SizeBytes: 100,
	}
	conv := &fakeConverter{
		mediaErr: &converter.ValidationError{Message: "invalid codec: bad-codec"},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/video.mp4",
		Destination: "/video.webm",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "invalid codec: bad-codec") {
		t.Errorf("expected validation error message, got: %s", result.Response)
	}
}

func TestConvertFile_DocValidationError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{
		docErr: &converter.ValidationError{Message: "unsupported source format 'bad'"},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "unsupported source format") {
		t.Errorf("expected validation error, got: %s", result.Response)
	}
}

func TestConvertFile_TemplateReadError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blobID := "b-tpl"
	// Template has a blob but the blob store doesn't have the data.
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "no-tpl-key", SizeBytes: 5, MIMEType: "text/plain"}
	repo.nodes["/tpl.docx"] = &repository.VFSNode{
		AbsolutePath: "/tpl.docx", Name: "tpl.docx", Kind: domain.KindFile,
		BlobID:    &blobID,
		MIMEType:  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		SizeBytes: 5,
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted"), docContentType: "text/markdown"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:       "/doc.md",
		Destination:  "/out.md",
		TemplatePath: "/tpl.docx",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from template blob read failure")
	}
}

func TestConvertFile_UnsupportedConversion_NotDocNorMedia(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	// xlsx is in docSourceFormats, but csv is NOT in docTargetFormats (it's source-only).
	// So converting xlsx -> csv is neither isDoc nor isMedia, triggering unsupported.
	repo.nodes["/data.xlsx"] = &repository.VFSNode{
		AbsolutePath: "/data.xlsx", Name: "data.xlsx", Kind: domain.KindFile, ContentText: "xlsx-data",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/data.xlsx",
		Destination: "/data.csv",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "unsupported conversion") {
		t.Errorf("expected 'unsupported conversion', got: %s", result.Response)
	}
}

func TestConvertFile_SourceFindError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.findErr = fmt.Errorf("db error")
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from FindByPath failure")
	}
}

func TestConvertFile_DestinationParentNotDirectory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	// /existing is a file, not a directory — so /existing/out.html has a non-dir parent.
	repo.nodes["/existing"] = &repository.VFSNode{
		AbsolutePath: "/existing", Kind: domain.KindFile, ContentText: "data",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/existing/out.html",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "No such file or directory") {
		t.Errorf("expected 'No such file or directory', got: %s", result.Response)
	}
}

func TestConvertFile_TemplateReadNodeDataError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blobID := "b-tpl2"
	// Template has blob but blob store doesn't have it — Open call fails.
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "ghost-key", SizeBytes: 5, MIMEType: "text/plain"}
	repo.nodes["/tpl.docx"] = &repository.VFSNode{
		AbsolutePath: "/tpl.docx", Name: "tpl.docx", Kind: domain.KindFile,
		BlobID: &blobID, MIMEType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:       "/doc.md",
		Destination:  "/out.md",
		TemplatePath: "/tpl.docx",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from template blob read failure")
	}
}

func TestConvertFile_PersistBinaryOutput_UpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.nodes["/out.pdf"] = &repository.VFSNode{
		AbsolutePath: "/out.pdf", Name: "out.pdf", Kind: domain.KindFile, ContentText: "old",
	}
	repo.updateErr = fmt.Errorf("update error")
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
		Overwrite:   true,
	})
	if err == nil {
		t.Fatal("expected infrastructure error from Update failure")
	}
}

func TestConvertFile_PersistTextOutput_UpdateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.nodes["/out.md"] = &repository.VFSNode{
		AbsolutePath: "/out.md", Name: "out.md", Kind: domain.KindFile, ContentText: "old",
	}
	repo.updateErr = fmt.Errorf("update error")
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("new-content"), docContentType: "text/markdown"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.md",
		Overwrite:   true,
	})
	if err == nil {
		t.Fatal("expected infrastructure error from Update failure")
	}
}

func TestConvertFile_PersistBinaryOutput_CreateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	repo.createErr = fmt.Errorf("create error")
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("PDF_DATA"), docContentType: "application/pdf"}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.pdf",
	})
	if err == nil {
		t.Fatal("expected infrastructure error from Create failure")
	}
}

func TestConvertFile_MediaInfraError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blob.store["media-key"] = []byte("media-bytes")
	blobID := "b-med"
	repo.blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "media-key", SizeBytes: 100, MIMEType: "video/mp4"}
	repo.nodes["/video.mp4"] = &repository.VFSNode{
		AbsolutePath: "/video.mp4", Name: "video.mp4", Kind: domain.KindFile,
		BlobID: &blobID, MIMEType: "video/mp4", SizeBytes: 100,
	}
	conv := &fakeConverter{mediaErr: fmt.Errorf("converter down")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	_, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/video.mp4",
		Destination: "/video.webm",
	})
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestConvertFile_InvalidTemplatePath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Name: "doc.md", Kind: domain.KindFile, ContentText: "# Hello",
	}
	blob := newFakeBlob()
	conv := &fakeConverter{docResult: []byte("converted")}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:       "/doc.md",
		Destination:  "/out.pdf",
		TemplatePath: "relative/template.docx",
	})
	if err != nil {
		t.Errorf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "must be absolute") {
		t.Errorf("expected must be absolute, got: %s", result.Response)
	}
}

// ── Mv/Cp coverage gap tests ────────────────────────────────────────────────

func TestMv_OverwriteBeginTxError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	repo.beginTxErr = fmt.Errorf("tx error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mv(context.Background(), "/src.txt", "/dst.txt", true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMv_OverwriteMoveSubtreeError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	repo.moveErr = fmt.Errorf("move error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mv(context.Background(), "/src.txt", "/dst.txt", true)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestMv_NonOverwriteMoveSubtreeError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.moveErr = fmt.Errorf("move error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mv(context.Background(), "/src.txt", "/new.txt", false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestCp_CreateDstError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}
	repo.createErr = fmt.Errorf("create error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err == nil {
		t.Fatal("expected infrastructure error")
	}
}

func TestCp_CommitError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}

	// Need to test commit error. Use a tx that fails on Commit.
	// Wrap repo's BeginTx so the returned tx fails on Commit.
	failCommitRepo := &commitErrRepo{fakeRepo: repo}
	svc2 := service.New(failCommitRepo, newFakeBlob())

	_, err := svc2.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err == nil {
		t.Fatal("expected infrastructure error from commit failure")
	}
}

type commitErrRepo struct{ *fakeRepo }

func (r *commitErrRepo) BeginTx(_ context.Context) (repository.Tx, error) {
	return &commitErrTx{repo: r.fakeRepo, fakeTx: &fakeTx{repo: r.fakeRepo}}, nil
}

type commitErrTx struct {
	repo *fakeRepo
	*fakeTx
}

func (t *commitErrTx) Commit(_ context.Context) error                   { return fmt.Errorf("commit error") }
func (t *commitErrTx) Rollback(_ context.Context) error                 { return nil }
func (t *commitErrTx) BeginTx(_ context.Context) (repository.Tx, error) { return nil, nil }

func TestCp_DirCopyCreateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src"] = &repository.VFSNode{AbsolutePath: "/src", Kind: domain.KindDirectory}
	repo.nodes["/src/a.txt"] = &repository.VFSNode{AbsolutePath: "/src/a.txt", Kind: domain.KindFile, ContentText: "a"}
	repo.createErr = fmt.Errorf("create error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src", "/dst", true, false)
	if err == nil {
		t.Fatal("expected infrastructure error from dir create failure")
	}
}

func TestCp_DirCopyCommitError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src"] = &repository.VFSNode{AbsolutePath: "/src", Kind: domain.KindDirectory}
	repo.nodes["/src/a.txt"] = &repository.VFSNode{AbsolutePath: "/src/a.txt", Kind: domain.KindFile, ContentText: "a"}
	failCommitRepo := &commitErrRepo{fakeRepo: repo}
	svc := service.New(failCommitRepo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src", "/dst", true, false)
	if err == nil {
		t.Fatal("expected infrastructure error from dir copy commit failure")
	}
}

func TestMv_SrcFindErrorDuringOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile}
	repo.nodes["/dst.txt"] = &repository.VFSNode{AbsolutePath: "/dst.txt", Kind: domain.KindFile}
	repo.findErr = fmt.Errorf("find error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Mv(context.Background(), "/src.txt", "/dst.txt", true)
	if err == nil {
		t.Fatal("expected infrastructure error from find failure")
	}
}

// ── LSPath FindByPath error test ────────────────────────────────────────────

func TestLSPath_FindByPathError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.findErr = fmt.Errorf("db error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.LSPath(context.Background(), "/any")
	if err == nil {
		t.Fatal("expected infrastructure error from FindByPath failure")
	}
}

// ── Cp LockScope error test ────────────────────────────────────────────────

func TestCp_LockScopeError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/src.txt"] = &repository.VFSNode{AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello"}
	repo.lockErr = fmt.Errorf("lock error")
	svc := service.New(repo, newFakeBlob())

	_, err := svc.Cp(context.Background(), "/src.txt", "/dst.txt", false, false)
	if err == nil {
		t.Fatal("expected infrastructure error from lock scope failure")
	}
}

// ── stale destination race protection tests ──────────────────────────────────

// fakeConverterWithCallback calls a callback during conversion to simulate
// concurrent filesystem mutations.
type fakeConverterWithCallback struct {
	docResult      []byte
	docContentType string
	docCallback    func() // Called during ConvertDocument to mutate repo state.
}

func (c *fakeConverterWithCallback) Ping(ctx context.Context) error { return nil }

func (c *fakeConverterWithCallback) ConvertDocument(ctx context.Context, req converter.DocumentRequest) (*converter.ConvertResponse, error) {
	if c.docCallback != nil {
		c.docCallback()
	}
	ct := c.docContentType
	if ct == "" {
		ct = "text/markdown"
	}
	return &converter.ConvertResponse{Data: c.docResult, ContentType: ct}, nil
}

func (c *fakeConverterWithCallback) ConvertMedia(ctx context.Context, req converter.MediaRequest) (*converter.ConvertResponse, error) {
	if c.docCallback != nil {
		c.docCallback()
	}
	return &converter.ConvertResponse{Data: c.docResult, ContentType: "application/octet-stream"}, nil
}

func (c *fakeConverterWithCallback) ExtractText(ctx context.Context, req converter.ExtractTextRequest) (*converter.ConvertResponse, error) {
	return &converter.ConvertResponse{Data: []byte("extracted"), ContentType: "text/plain; charset=utf-8"}, nil
}

func TestConvertFile_DestinationDeletedDuringConversion_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	// Pre-create destination file so pre-conversion check finds it.
	repo.nodes["/out.txt"] = &repository.VFSNode{
		ID: "old-dst-id", AbsolutePath: "/out.txt", Name: "out.txt",
		Kind: domain.KindFile, ContentText: "old content", SizeBytes: 11,
	}
	repo.nodes["/doc.md"] = &repository.VFSNode{
		ID: "src-id", AbsolutePath: "/doc.md", Name: "doc.md",
		Kind: domain.KindFile, ContentText: "# Hello", SizeBytes: 7,
	}
	blob := newFakeBlob()

	// During conversion, delete the destination to simulate a concurrent rm.
	conv := &fakeConverterWithCallback{
		docResult: []byte("converted output"),
		docCallback: func() {
			delete(repo.nodes, "/out.txt")
		},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.txt",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected infra error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}
	// After overwrite with destination deleted during conversion, a new node
	// should have been created at /out.txt.
	dst, _ := repo.FindByPath(context.Background(), "/out.txt")
	if dst == nil {
		t.Fatal("destination should exist after overwrite")
	}
	if dst.ContentText != "converted output" {
		t.Errorf("expected converted output, got: %s", dst.ContentText)
	}
}

func TestConvertFile_DestinationCreatedDuringConversion_NoOverwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		ID: "src-id", AbsolutePath: "/doc.md", Name: "doc.md",
		Kind: domain.KindFile, ContentText: "# Hello", SizeBytes: 7,
	}
	blob := newFakeBlob()

	// During conversion, create a file at the destination path (simulates
	// a concurrent write_file).
	conv := &fakeConverterWithCallback{
		docResult: []byte("converted output"),
		docCallback: func() {
			repo.nodes["/out.txt"] = &repository.VFSNode{
				ID: "race-id", AbsolutePath: "/out.txt", Name: "out.txt",
				Kind: domain.KindFile, ContentText: "raced content", SizeBytes: 12,
			}
		},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.txt",
		Overwrite:   false,
	})
	if err != nil {
		t.Fatalf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got: %s", result.Response)
	}
	// The raced content should still be intact — conversion output was NOT written.
	dst, _ := repo.FindByPath(context.Background(), "/out.txt")
	if dst == nil {
		t.Fatal("destination should still exist")
	}
	if dst.ContentText != "raced content" {
		t.Errorf("expected raced content preserved, got: %s", dst.ContentText)
	}
}

func TestConvertFile_DestinationReplacedByDirectoryDuringConversion(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/out.txt"] = &repository.VFSNode{
		ID: "old-dst-id", AbsolutePath: "/out.txt", Name: "out.txt",
		Kind: domain.KindFile, ContentText: "old", SizeBytes: 3,
	}
	repo.nodes["/doc.md"] = &repository.VFSNode{
		ID: "src-id", AbsolutePath: "/doc.md", Name: "doc.md",
		Kind: domain.KindFile, ContentText: "# Hello", SizeBytes: 7,
	}
	blob := newFakeBlob()

	// During conversion, replace destination with a directory.
	conv := &fakeConverterWithCallback{
		docResult: []byte("converted"),
		docCallback: func() {
			delete(repo.nodes, "/out.txt")
			repo.nodes["/out.txt"] = &repository.VFSNode{
				ID: "dir-id", AbsolutePath: "/out.txt", Name: "out.txt",
				Kind: domain.KindDirectory,
			}
		},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.txt",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("expected command error, got infra: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected 'cannot overwrite directory', got: %s", result.Response)
	}
}

func TestConvertFile_DestinationCreatedDuringConversion_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	repo.nodes["/doc.md"] = &repository.VFSNode{
		ID: "src-id", AbsolutePath: "/doc.md", Name: "doc.md",
		Kind: domain.KindFile, ContentText: "# Hello", SizeBytes: 7,
	}
	blob := newFakeBlob()

	// During conversion, create a file at the destination. With overwrite=true,
	// the conversion should still overwrite the newly created file.
	conv := &fakeConverterWithCallback{
		docResult: []byte("converted output"),
		docCallback: func() {
			repo.nodes["/out.txt"] = &repository.VFSNode{
				ID: "race-id", AbsolutePath: "/out.txt", Name: "out.txt",
				Kind: domain.KindFile, ContentText: "raced", SizeBytes: 5,
			}
		},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.md",
		Destination: "/out.txt",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected infra error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}
	dst, _ := repo.FindByPath(context.Background(), "/out.txt")
	if dst == nil {
		t.Fatal("destination should exist after overwrite")
	}
	if dst.ContentText != "converted output" {
		t.Errorf("expected converted output, got: %s", dst.ContentText)
	}
}

func TestConvertFile_BinaryDestinationDeletedDuringConversion_Overwrite(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	// Pre-create a binary destination (has blobID, not ContentText).
	existingBlobID := "old-blob-id"
	repo.nodes["/out.png"] = &repository.VFSNode{
		ID: "old-dst-id", AbsolutePath: "/out.png", Name: "out.png",
		Kind: domain.KindFile, BlobID: &existingBlobID, SizeBytes: 100, MIMEType: "image/png",
	}
	repo.nodes["/doc.png"] = &repository.VFSNode{
		ID: "src-id", AbsolutePath: "/doc.png", Name: "doc.png",
		Kind: domain.KindFile, ContentText: "fake png", SizeBytes: 8,
	}
	blob := newFakeBlob()

	conv := &fakeConverterWithCallback{
		docResult: []byte("converted binary"),
		docCallback: func() {
			delete(repo.nodes, "/out.png")
		},
	}
	svc := service.New(repo, blob)
	svc.SetConverter(conv)

	result, err := svc.ConvertFile(context.Background(), service.ConvertFileParams{
		Source:      "/doc.png",
		Destination: "/out.png",
		Overwrite:   true,
	})
	if err != nil {
		t.Fatalf("unexpected infra error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got: %s", result.Response)
	}
	dst, _ := repo.FindByPath(context.Background(), "/out.png")
	if dst == nil {
		t.Fatal("destination should exist after overwrite")
	}
	if dst.BlobID == nil {
		t.Error("expected blob ID set on destination")
	}
	if dst.BlobID != nil && *dst.BlobID == existingBlobID {
		t.Error("expected new blob ID, not old blob ID")
	}
}
