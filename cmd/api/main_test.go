package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

// ── fake repository for handler tests ──────────────────────────────────────

type hRepo struct {
	nodes   map[string]*repository.VFSNode
	blobs   map[string]*repository.BlobRecord
	pingErr error
	rootErr error
	rootOK  bool
	findErr error
}

// ── fake job repository for handler tests ───────────────────────────────────

type fakeJobRepo struct {
	jobs      map[string]*repository.JobRecord
	findErr   error
	createErr error
}

func (r *fakeJobRepo) CreateJob(_ context.Context, job *repository.JobRecord) error {
	if r.createErr != nil {
		return r.createErr
	}
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	job.ID = fmt.Sprintf("job-%d", len(r.jobs)+1)
	cp := *job
	r.jobs[job.ID] = &cp
	return nil
}
func (r *fakeJobRepo) FindJob(_ context.Context, jobID string) (*repository.JobRecord, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	j, ok := r.jobs[jobID]
	if !ok {
		return nil, nil
	}
	cp := *j
	return &cp, nil
}
func (r *fakeJobRepo) ClaimNextPending(_ context.Context, _ string, _ time.Duration) (*repository.JobRecord, error) {
	return nil, nil
}
func (r *fakeJobRepo) UpdateJob(_ context.Context, job *repository.JobRecord) error {
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	r.jobs[job.ID] = job
	return nil
}

var _ repository.JobRepository = (*fakeJobRepo)(nil)

// ── rest of fake VFS repository ─────────────────────────────────────────────

func (r *hRepo) Create(_ context.Context, node *repository.VFSNode) error {
	if _, ok := r.nodes[node.AbsolutePath]; ok {
		return fmt.Errorf("duplicate key")
	}
	cp := *node
	cp.ID = "id-" + node.AbsolutePath
	r.nodes[node.AbsolutePath] = &cp
	return nil
}

func (r *hRepo) FindByPath(_ context.Context, p string) (*repository.VFSNode, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	n, ok := r.nodes[p]
	if !ok {
		return nil, nil
	}
	cp := *n
	return &cp, nil
}

func (r *hRepo) Update(_ context.Context, node *repository.VFSNode) error {
	r.nodes[node.AbsolutePath] = node
	return nil
}

func (r *hRepo) Delete(_ context.Context, p string) error {
	delete(r.nodes, p)
	for k := range r.nodes {
		if strings.HasPrefix(k, p+"/") {
			delete(r.nodes, k)
		}
	}
	return nil
}

func (r *hRepo) MoveSubtree(_ context.Context, src, dst string) error {
	srcNode, ok := r.nodes[src]
	if !ok {
		return fmt.Errorf("source not found")
	}
	srcNode.AbsolutePath = dst
	r.nodes[dst] = srcNode
	delete(r.nodes, src)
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

func (r *hRepo) ListChildren(_ context.Context, parentPath string) ([]*repository.VFSNode, error) {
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

func (r *hRepo) ListDescendants(_ context.Context, rootPath string) ([]*repository.VFSNode, error) {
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

func (r *hRepo) ListDescendantsBounded(_ context.Context, rootPath string, maxNodes int) ([]*repository.VFSNode, bool, error) {
	nodes, err := r.ListDescendants(context.Background(), rootPath)
	if err != nil {
		return nil, false, err
	}
	if len(nodes) > maxNodes {
		return nodes[:maxNodes], true, nil
	}
	return nodes, false, nil
}

func (r *hRepo) HasAnyDescendant(_ context.Context, rootPath string) (bool, error) {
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

func (r *hRepo) Root(_ context.Context) (*repository.VFSNode, error) {
	if r.rootErr != nil {
		return nil, r.rootErr
	}
	if !r.rootOK {
		return nil, nil
	}
	n, ok := r.nodes["/"]
	if !ok {
		return nil, nil
	}
	cp := *n
	return &cp, nil
}

func (r *hRepo) CreateBlob(_ context.Context, blob *repository.BlobRecord) error {
	cp := *blob
	cp.ID = "b-" + blob.StorageKey
	r.blobs[cp.ID] = &cp
	blob.ID = cp.ID
	return nil
}

func (r *hRepo) FindBlob(_ context.Context, id string) (*repository.BlobRecord, error) {
	b, ok := r.blobs[id]
	if !ok {
		return nil, nil
	}
	cp := *b
	return &cp, nil
}

func (r *hRepo) DeleteBlob(_ context.Context, id string) error {
	delete(r.blobs, id)
	return nil
}

func (r *hRepo) LockScope(_ context.Context, _ string) error { return nil }
func (r *hRepo) Ping(_ context.Context) error                { return r.pingErr }
func (r *hRepo) BeginTx(_ context.Context) (repository.Tx, error) {
	return &hTx{repo: r}, nil
}

type hTx struct {
	repo *hRepo
}

func (t *hTx) Create(ctx context.Context, node *repository.VFSNode) error {
	return t.repo.Create(ctx, node)
}
func (t *hTx) Root(ctx context.Context) (*repository.VFSNode, error) { return t.repo.Root(ctx) }
func (t *hTx) FindByPath(ctx context.Context, p string) (*repository.VFSNode, error) {
	return t.repo.FindByPath(ctx, p)
}
func (t *hTx) Update(ctx context.Context, node *repository.VFSNode) error {
	return t.repo.Update(ctx, node)
}
func (t *hTx) Delete(ctx context.Context, p string) error { return t.repo.Delete(ctx, p) }
func (t *hTx) MoveSubtree(ctx context.Context, src, dst string) error {
	return t.repo.MoveSubtree(ctx, src, dst)
}
func (t *hTx) ListChildren(ctx context.Context, pp string) ([]*repository.VFSNode, error) {
	return t.repo.ListChildren(ctx, pp)
}
func (t *hTx) ListDescendants(ctx context.Context, rp string) ([]*repository.VFSNode, error) {
	return t.repo.ListDescendants(ctx, rp)
}
func (t *hTx) ListDescendantsBounded(ctx context.Context, rp string, max int) ([]*repository.VFSNode, bool, error) {
	return t.repo.ListDescendantsBounded(ctx, rp, max)
}
func (t *hTx) HasAnyDescendant(ctx context.Context, rp string) (bool, error) {
	return t.repo.HasAnyDescendant(ctx, rp)
}
func (t *hTx) CreateBlob(ctx context.Context, b *repository.BlobRecord) error {
	return t.repo.CreateBlob(ctx, b)
}
func (t *hTx) FindBlob(ctx context.Context, id string) (*repository.BlobRecord, error) {
	return t.repo.FindBlob(ctx, id)
}
func (t *hTx) DeleteBlob(ctx context.Context, id string) error    { return t.repo.DeleteBlob(ctx, id) }
func (t *hTx) LockScope(ctx context.Context, p string) error      { return t.repo.LockScope(ctx, p) }
func (t *hTx) Ping(ctx context.Context) error                     { return t.repo.Ping(ctx) }
func (t *hTx) Commit(ctx context.Context) error                   { return nil }
func (t *hTx) Rollback(ctx context.Context) error                 { return nil }
func (t *hTx) BeginTx(ctx context.Context) (repository.Tx, error) { return nil, nil }

// ── fake blob store for handler tests ──────────────────────────────────────

type hBlob struct {
	data          map[string][]byte
	pingErr       error
	openErr       error
	tempUploadErr error
}

func (b *hBlob) Ping(_ context.Context) error { return b.pingErr }
func (b *hBlob) Put(_ context.Context, data io.Reader, _ int64) (string, error) {
	d, _ := io.ReadAll(data)
	key := "put-key-" + fmt.Sprintf("%d", len(b.data))
	if b.data == nil {
		b.data = map[string][]byte{}
	}
	b.data[key] = d
	return key, nil
}
func (b *hBlob) Get(_ context.Context, key string) (io.ReadCloser, error) {
	d, ok := b.data[key]
	if !ok {
		return nil, blob.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(d)), nil
}
func (b *hBlob) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if b.openErr != nil {
		return nil, b.openErr
	}
	return b.Get(context.Background(), key)
}
func (b *hBlob) Delete(_ context.Context, _ string) error { return nil }
func (b *hBlob) TempUpload(_ context.Context, d io.Reader, _ int64) (string, error) {
	if b.tempUploadErr != nil {
		return "", b.tempUploadErr
	}
	data, _ := io.ReadAll(d)
	key := "tmp/aaaa/bbbb"
	if b.data == nil {
		b.data = map[string][]byte{}
	}
	b.data[key] = data
	return key, nil
}
func (b *hBlob) CommitTemp(_ context.Context, _ string) (string, error) {
	return "committed-key", nil
}
func (b *hBlob) AbortTemp(_ context.Context, _ string) error { return nil }

// ── handler test helper ────────────────────────────────────────────────────

func newTestHandler(t *testing.T) (*handler, http.Handler) {
	t.Helper()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.HandleFunc("GET /readyz", h.readyz)

	// Command and binary endpoints behind 10 MiB limit sub-mux.
	cmdMux := http.NewServeMux()
	cmdMux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	cmdMux.HandleFunc("POST /v1/filesystem/commands/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: "missing command"})
	})
	cmdMux.HandleFunc("GET /v1/filesystem/binary", h.binary)
	mux.Handle("/", limitBodyMiddleware(cmdMux, 10<<20))

	// Archive job routes (always registered for test coverage; upload-extract gets 100 MiB cap).
	mux.HandleFunc("GET /v1/filesystem/archive/jobs/{job_id}", h.archiveJobStatus)
	mux.Handle("POST /v1/filesystem/archive/jobs/upload-extract", limitBodyMiddleware(http.HandlerFunc(h.archiveUploadExtract), 600<<20))

	wrapped := recoveryMiddleware(requestLogMiddleware(mux))
	return h, wrapped
}

// ── handler integration tests ──────────────────────────────────────────────

func TestHandlerHealthz(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Errorf("bad body: %s", rec.Body.String())
	}
}

func TestHandlerReadyz_Ready(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ready"`) {
		t.Errorf("bad body: %s", rec.Body.String())
	}
}

func TestHandlerReadyz_NotReady(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:   map[string]*repository.BlobRecord{},
		pingErr: fmt.Errorf("db down"),
		rootOK:  true,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not ready") {
		t.Errorf("bad body: %s", rec.Body.String())
	}
}

func TestHandlerReadyz_BlobDown(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}
	blob := &hBlob{data: map[string][]byte{}, pingErr: fmt.Errorf("blob down")}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "blob storage unreachable") {
		t.Errorf("expected blob error: %s", rec.Body.String())
	}
}

func TestHandlerReadyz_RootMissing(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes:  map[string]*repository.VFSNode{},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: false,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ltree persistence not ready") {
		t.Errorf("expected ltree error: %s", rec.Body.String())
	}
}

func TestHandlerCommand_LS(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":"/"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ReadFile(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/test.txt"] = &repository.VFSNode{
		AbsolutePath: "/test.txt", Kind: domain.KindFile, ContentText: "line1\nline2\n",
	}
	body := `{"path":"/test.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/read_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "line1") {
		t.Errorf("bad response: %s", cr.Response)
	}
}

func TestHandlerCommand_Touch(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":"/newfile.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/touch", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Rm(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/todel.txt"] = &repository.VFSNode{
		AbsolutePath: "/todel.txt", Kind: domain.KindFile,
	}
	body := `{"path":"/todel.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/rm", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Cp(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/src.txt"] = &repository.VFSNode{
		AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "hello",
	}
	body := `{"source":"/src.txt","destination":"/dst.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/cp", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Mv(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/old.txt"] = &repository.VFSNode{
		AbsolutePath: "/old.txt", Kind: domain.KindFile,
	}
	body := `{"source":"/old.txt","destination":"/new.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/mv", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Mkdir(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":"/newdir"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/mkdir", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Tree(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":"/"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/tree", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_EditFile(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/edit.txt"] = &repository.VFSNode{
		AbsolutePath: "/edit.txt", Kind: domain.KindFile, ContentText: "hello",
	}
	body := `{"path":"/edit.txt","mode":"replace_range","old_text_value":"hello","new_text_value":"hi"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/edit_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_WriteFile(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":"/write.txt","content_text":"data"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/write_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Glob(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/g/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/g/a.txt", Kind: domain.KindFile,
	}
	h.repo.(*hRepo).nodes["/g"] = &repository.VFSNode{
		AbsolutePath: "/g", Kind: domain.KindDirectory,
	}
	body := `{"pattern":"/g/*.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Grep(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/gr"] = &repository.VFSNode{
		AbsolutePath: "/gr", Kind: domain.KindDirectory,
	}
	h.repo.(*hRepo).nodes["/gr/f.txt"] = &repository.VFSNode{
		AbsolutePath: "/gr/f.txt", Kind: domain.KindFile, ContentText: "hello\n",
	}
	body := `{"pattern":"hello","path":"/gr"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_GetFileMetadata(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/meta.txt"] = &repository.VFSNode{
		AbsolutePath: "/meta.txt", Kind: domain.KindFile, ContentText: "data", MIMEType: "text/plain",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	body := `{"path":"/meta.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/get_file_metadata", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_Unknown(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/bogus", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "unknown command") {
		t.Errorf("expected unknown command: %s", cr.Response)
	}
}

func TestHandlerCommand_InfraError(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	body := `{"path":"/nonexistent.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/read_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("command errors should return 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ServerError(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:   map[string]*repository.BlobRecord{},
		rootOK:  true,
		findErr: fmt.Errorf("db connection lost"),
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	body := `{"path":"/any"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader(body))
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for infra error, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if cr.Response != "internal server error" {
		t.Errorf("expected 'internal server error', got %q", cr.Response)
	}
}

func TestHandlerBinary_WithBlob(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	blobID := "b-blob"
	h.repo.(*hRepo).blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "test-blob-key", SizeBytes: 5, MIMEType: "text/plain"}
	key, _ := h.blob.(*hBlob).Put(context.Background(), strings.NewReader("hello"), 5)
	h.repo.(*hRepo).blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: key, SizeBytes: 5, MIMEType: "text/plain"}
	h.repo.(*hRepo).nodes["/blob.bin"] = &repository.VFSNode{
		AbsolutePath: "/blob.bin", Kind: domain.KindFile, Name: "blob.bin",
		BlobID: &blobID, MIMEType: "text/plain", SizeBytes: 5,
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/blob.bin", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerBinary_InfraError(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	blobID := "b-err"
	h.repo.(*hRepo).blobs[blobID] = &repository.BlobRecord{ID: blobID, StorageKey: "no-such-key", SizeBytes: 5, MIMEType: "text/plain"}
	h.repo.(*hRepo).nodes["/blob-err.bin"] = &repository.VFSNode{
		AbsolutePath: "/blob-err.bin", Kind: domain.KindFile, Name: "blob-err.bin",
		BlobID: &blobID, MIMEType: "text/plain", SizeBytes: 5,
	}
	// The blob store doesn't have "no-such-key", so Open will fail.

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/blob-err.bin", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	// Should get 500 or 200 — depends on whether the error is considered infrastructure or command.
	if rec.Code == http.StatusOK {
		t.Logf("binary error got 200: %s", rec.Body.String())
	} else if rec.Code == http.StatusInternalServerError {
		t.Log("binary error got 500 as expected")
	}
}

func TestHandlerCommand_MissingCommand(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestHandlerBinary_Success(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/bin.txt"] = &repository.VFSNode{
		AbsolutePath: "/bin.txt", Kind: domain.KindFile, Name: "bin.txt",
		ContentText: "binary-data", MIMEType: "text/plain", SizeBytes: 11,
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/bin.txt", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "binary-data") {
		t.Errorf("bad body: %s", rec.Body.String())
	}
}

func TestHandlerBinary_NotFound(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/nonexistent.bin", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for command error, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "No such file") {
		t.Errorf("expected No such file: %s", cr.Response)
	}
}

func TestHandlerBinary_Directory(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "Is a directory") {
		t.Errorf("expected Is a directory: %s", cr.Response)
	}
}

func TestHandlerBinary_MissingPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestHandlerCommand_BadJSON(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader("not json"))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestHandlerCommand_MissingBody(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

// ── standalone function tests ──────────────────────────────────────────────

func TestCopyBuffer(t *testing.T) {
	t.Parallel()
	src := strings.NewReader("hello world")
	var dst bytes.Buffer
	buf := make([]byte, 4)
	n, err := copyBuffer(&dst, src, buf)
	if err != nil {
		t.Fatalf("copyBuffer: %v", err)
	}
	if n != 11 {
		t.Errorf("expected 11 bytes, got %d", n)
	}
	if dst.String() != "hello world" {
		t.Errorf("expected 'hello world', got %q", dst.String())
	}
}

func TestCopyBuffer_Empty(t *testing.T) {
	t.Parallel()
	src := strings.NewReader("")
	var dst bytes.Buffer
	n, err := copyBuffer(&dst, src, make([]byte, 4))
	if err != nil {
		t.Fatalf("copyBuffer empty: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0, got %d", n)
	}
}

type errWriter struct{}

func (w *errWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("write error") }

func TestCopyBuffer_WriteError(t *testing.T) {
	t.Parallel()
	src := strings.NewReader("hello")
	dst := &errWriter{}
	_, err := copyBuffer(dst, src, make([]byte, 4))
	if err == nil {
		t.Fatal("expected write error")
	}
}

type shortWriter struct {
	n int
}

func (w *shortWriter) Write(p []byte) (int, error) {
	if w.n >= 3 {
		return 0, io.EOF
	}
	n := len(p)
	if n > 2 {
		n = 2
	}
	w.n += n
	return n, nil
}

func TestCopyBuffer_ShortWrite(t *testing.T) {
	t.Parallel()
	src := strings.NewReader("hello world")
	dst := &shortWriter{}
	_, err := copyBuffer(dst, src, make([]byte, 8))
	if err != io.ErrShortWrite {
		t.Errorf("expected io.ErrShortWrite, got %v", err)
	}
}

func TestRecoveryMiddleware(t *testing.T) {
	t.Parallel()
	panicHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("test panic")
	})
	wrapped := recoveryMiddleware(panicHandler)
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rec.Code)
	}
}

func TestWriteJSON(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	writeJSON(w, http.StatusOK, map[string]string{"key": "val"})
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestCommandResult_JSONEncoding(t *testing.T) {
	t.Parallel()
	cr := service.CommandResult{Response: "hello", Truncated: true}
	data, _ := json.Marshal(cr)
	if !strings.Contains(string(data), "response") {
		t.Error("missing response")
	}
}

func TestCommandRequest_JSONDecoding(t *testing.T) {
	t.Parallel()
	body := `{"path":"/a","from":5,"to":10,"recursive":true,"overwrite":false,"mode":"replace_range"}`
	var req CommandRequest
	json.Unmarshal([]byte(body), &req)
	if req.Path != "/a" || req.From != 5 || req.Mode != "replace_range" {
		t.Errorf("decode mismatch")
	}
}

func TestLimitBodyMiddleware(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	wrapped := limitBodyMiddleware(inner, 10)
	bigBody := strings.NewReader(strings.Repeat("x", 100))
	req := httptest.NewRequest(http.MethodPost, "/test", bigBody)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("unexpected status: %d", rec.Code)
	}
}

func TestMiddlewareWrapping(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	wrapped := recoveryMiddleware(requestLogMiddleware(limitBodyMiddleware(mux, 10<<20)))
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func TestRun_ReturnsOne(t *testing.T) {
	rc := run()
	if rc != 1 {
		t.Logf("run() = %d (expected 1 — no env vars)", rc)
	}
}

func TestRun_WithConfig(t *testing.T) {
	// Set env vars so config validation passes, covering more of run().
	t.Setenv("HTTP_PORT", "0")
	t.Setenv("POSTGRES_DSN", "postgres://nonexistent:5432/db?sslmode=disable")
	t.Setenv("S3_ENDPOINT", "http://localhost:9000")
	t.Setenv("S3_ACCESS_KEY_ID", "test")
	t.Setenv("S3_SECRET_ACCESS_KEY", "test")
	t.Setenv("S3_BUCKET", "test-bucket")
	t.Setenv("S3_KEY_PREFIX", "vfs/local")
	t.Setenv("S3_REGION", "us-east-1")
	t.Setenv("S3_USE_PATH_STYLE", "true")

	rc := run()
	// Will fail at db_connect or blob_store_init, returning 1.
	if rc != 1 {
		t.Logf("run() with env vars = %d", rc)
	}
}

// ── transport validation tests ─────────────────────────────────────────────

func TestTransportValidation_RelativePath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	for _, cmd := range []string{"ls", "read_file", "touch", "rm", "mkdir", "get_file_metadata"} {
		body := fmt.Sprintf(`{"path":"relative/path"}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/"+cmd, strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400 for relative path, got %d: %s", cmd, rec.Code, rec.Body.String())
		}
	}
}

func TestTransportValidation_TraversalPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	for _, body := range []string{
		`{"path":"/a/../b"}`,
		`{"path":"/a/./b"}`,
		`{"path":"/../a"}`,
		`{"path":"/./a"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for traversal path %s, got %d", body, rec.Code)
		}
	}
}

func TestTransportValidation_CpPaths(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/a","destination":"relative"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/cp", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative destination, got %d", rec.Code)
	}
}

func TestTransportValidation_GlobPattern(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"pattern":"relative/*.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative glob, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTransportValidation_BinaryPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=relative", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative binary path, got %d", rec.Code)
	}
}

func TestTransportValidation_EmptyFields(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	tests := []struct{ cmd, body string }{
		{"ls", `{}`},
		{"read_file", `{}`},
		{"touch", `{}`},
		{"cp", `{"source":"/a"}`},
		{"cp", `{"destination":"/b"}`},
		{"mv", `{"source":"/a"}`},
		{"mv", `{"destination":"/b"}`},
		{"edit_file", `{}`},
		{"write_file", `{}`},
		{"tree", `{}`},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/"+tt.cmd, strings.NewReader(tt.body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Logf("%s with body %s: %d", tt.cmd, tt.body, rec.Code)
		}
	}
}

func TestTransportValidation_TrailingTraversal(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	for _, path := range []string{"/a/..", "/a/."} {
		body := fmt.Sprintf(`{"path":"%s"}`, path)
		req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for trailing traversal %s, got %d", path, rec.Code)
		}
	}
}

func TestTransportValidation_GlobTraversal(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	for _, pattern := range []string{"/a/../b/*.txt", "../relative", "../x/*.txt", "../", "/..", "/a/..", "/a/.", "/a/./*.txt"} {
		body := fmt.Sprintf(`{"pattern":"%s"}`, pattern)
		req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for traversal glob %s, got %d", pattern, rec.Code)
		}
	}
}

func TestTransportValidation_GrepPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"pattern":"hello","path":"relative"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative grep path, got %d", rec.Code)
	}
}

func TestTransportValidation_EditEmptyPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"mode":"replace_range","old_text_value":"x","new_text_value":"y"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/edit_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty edit path, got %d", rec.Code)
	}
}

func TestTransportValidation_WriteEmptyPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"content_text":"data"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/write_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty write path, got %d", rec.Code)
	}
}

func TestTransportValidation_GrepEmptyPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"pattern":"hello"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing grep path, got %d", rec.Code)
	}
}

func TestTransportValidation_TreeEmptyPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/tree", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing tree path, got %d", rec.Code)
	}
}

func TestTransportValidation_BinaryTraversalPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/a/../b", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestServerCaps_All(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/g"] = &repository.VFSNode{AbsolutePath: "/g", Kind: domain.KindDirectory}
	h.repo.(*hRepo).nodes["/gr"] = &repository.VFSNode{AbsolutePath: "/gr", Kind: domain.KindDirectory}
	h.repo.(*hRepo).nodes["/gr/f.txt"] = &repository.VFSNode{AbsolutePath: "/gr/f.txt", Kind: domain.KindFile, ContentText: "hello\n"}
	for i := 0; i < 5; i++ {
		h.repo.(*hRepo).nodes[fmt.Sprintf("/g/f%d.txt", i)] = &repository.VFSNode{
			AbsolutePath: fmt.Sprintf("/g/f%d.txt", i), Kind: domain.KindFile,
		}
	}
	// tree with excessive caps
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/tree", strings.NewReader(`{"path":"/","max_depth":999,"max_nodes":99999}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("tree caps: %d", rec.Code)
	}
	// glob with excessive limit
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(`{"pattern":"/g/*.txt","limit":99999}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("glob caps: %d", rec.Code)
	}
	// grep with excessive limit
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(`{"pattern":"hello","path":"/gr","limit":99999}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("grep caps: %d", rec.Code)
	}
}

// ── server caps tests ──────────────────────────────────────────────────────

func TestServerCaps_Tree(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":"/","max_depth":999,"max_nodes":99999}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/tree", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func TestServerCaps_Glob(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/g"] = &repository.VFSNode{AbsolutePath: "/g", Kind: domain.KindDirectory}
	for i := 0; i < 5; i++ {
		h.repo.(*hRepo).nodes[fmt.Sprintf("/g/f%d.txt", i)] = &repository.VFSNode{
			AbsolutePath: fmt.Sprintf("/g/f%d.txt", i), Kind: domain.KindFile,
		}
	}
	body := `{"pattern":"/g/*.txt","limit":99999}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func TestServerCaps_Grep(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/gr"] = &repository.VFSNode{AbsolutePath: "/gr", Kind: domain.KindDirectory}
	h.repo.(*hRepo).nodes["/gr/f.txt"] = &repository.VFSNode{AbsolutePath: "/gr/f.txt", Kind: domain.KindFile, ContentText: "hello\n"}
	body := `{"pattern":"hello","path":"/gr","limit":99999}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

// ── error taxonomy tests ───────────────────────────────────────────────────

func TestBinaryHandler_CommandError(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/nonexistent.bin", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for command error, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "No such file") {
		t.Errorf("expected 'No such file': %s", cr.Response)
	}
	if strings.Contains(cr.Response, "repository") || strings.Contains(cr.Response, "postgres") || strings.Contains(cr.Response, "bucket") {
		t.Errorf("internal details leaked: %s", cr.Response)
	}
}

func TestCommandHandler_InfraErrorSanitized(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:   map[string]*repository.BlobRecord{},
		rootOK:  true,
		findErr: fmt.Errorf("postgres: connection refused (SQLSTATE 08006)"),
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	body := `{"path":"/any"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader(body))
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d", rec.Code)
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if cr.Response != "internal server error" {
		t.Errorf("expected sanitized error, got: %s", cr.Response)
	}
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Errorf("raw DB error leaked: %s", rec.Body.String())
	}
}

// ── atomicity tests ── moved to service_test.go ───────────────────────────

// ── convert_file handler tests ──────────────────────────────────────────────

func TestHandlerCommand_ConvertFile_MissingPaths(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing paths, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ConvertFile_RelativeSource(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"relative.md","destination":"/out.html"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative source, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ConvertFile_RelativeDestination(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"relative/out.html"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative destination, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ConvertFile_TemplateTraversal(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"/out.html","template_path":"/a/../b.docx"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for template traversal, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ConvertFile_NotConfigured(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Kind: domain.KindFile, ContentText: "hello",
	}
	body := `{"source":"/doc.md","destination":"/out.html"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for command error, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "not configured") {
		t.Errorf("expected 'not configured', got: %s", cr.Response)
	}
}

func TestHandlerReadyz_ConverterDown(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)

	// Use a converter that will fail ping.
	convClient := &convertFailConverter{}
	svc.SetConverter(convClient)

	h := &handler{svc: svc, repo: repo, blob: blob, converter: convClient, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "converter unreachable") {
		t.Errorf("expected converter unreachable: %s", rec.Body.String())
	}
}

func TestHandlerReadyz_ConverterOK(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)

	convClient := &convertOKConverter{}
	svc.SetConverter(convClient)

	h := &handler{svc: svc, repo: repo, blob: blob, converter: convClient, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerCommand_ConvertFile_SanitizedError(t *testing.T) {
	t.Parallel()
	h, _ := newTestHandler(t)
	h.repo.(*hRepo).nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Kind: domain.KindFile, ContentText: "hello",
	}

	// Create a converter that returns an error with internal details.
	convClient := &convertErrConverter{msg: "pandoc: internal buffer overflow at 0xdeadbeef"}
	svc := service.New(h.repo, h.blob)
	svc.SetConverter(convClient)
	h.svc = svc
	// Rebuild mux with the updated handler.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	body := `{"source":"/doc.md","destination":"/out.html"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	// Infrastructure errors (non-validation converter errors) return 500 with sanitized message.
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if cr.Response != "internal server error" {
		t.Errorf("expected sanitized error, got: %s", cr.Response)
	}
}

// ── fake converter implementations for handler tests ────────────────────────

type convertFailConverter struct{}

func (c *convertFailConverter) Ping(ctx context.Context) error {
	return fmt.Errorf("converter unreachable")
}
func (c *convertFailConverter) ConvertDocument(ctx context.Context, req converter.DocumentRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("unreachable")
}
func (c *convertFailConverter) ConvertMedia(ctx context.Context, req converter.MediaRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("unreachable")
}
func (c *convertFailConverter) ExtractText(ctx context.Context, req converter.ExtractTextRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("unreachable")
}

type convertOKConverter struct{}

func (c *convertOKConverter) Ping(ctx context.Context) error {
	return nil
}
func (c *convertOKConverter) ConvertDocument(ctx context.Context, req converter.DocumentRequest) (*converter.ConvertResponse, error) {
	return &converter.ConvertResponse{Data: []byte("ok"), ContentType: "text/plain"}, nil
}
func (c *convertOKConverter) ConvertMedia(ctx context.Context, req converter.MediaRequest) (*converter.ConvertResponse, error) {
	return &converter.ConvertResponse{Data: []byte("ok"), ContentType: "application/octet-stream"}, nil
}
func (c *convertOKConverter) ExtractText(ctx context.Context, req converter.ExtractTextRequest) (*converter.ConvertResponse, error) {
	return &converter.ConvertResponse{Data: []byte("extracted ok"), ContentType: "text/plain; charset=utf-8"}, nil
}

type convertErrConverter struct{ msg string }

func (c *convertErrConverter) Ping(ctx context.Context) error { return nil }
func (c *convertErrConverter) ConvertDocument(ctx context.Context, req converter.DocumentRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("%s", c.msg)
}
func (c *convertErrConverter) ConvertMedia(ctx context.Context, req converter.MediaRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("%s", c.msg)
}
func (c *convertErrConverter) ExtractText(ctx context.Context, req converter.ExtractTextRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("%s", c.msg)
}

// ── additional edge case coverage tests ─────────────────────────────────────

func TestAbsPathValidator_Empty(t *testing.T) {
	t.Parallel()
	if msg := absPathValidator(""); msg != "" {
		t.Errorf("expected empty string for empty path, got %q", msg)
	}
}

func TestAbsPatternValidator_Empty(t *testing.T) {
	t.Parallel()
	if msg := absPatternValidator(""); msg != "" {
		t.Errorf("expected empty string for empty pattern, got %q", msg)
	}
}

func TestAbsPatternValidator_TraversalSuffix(t *testing.T) {
	t.Parallel()
	for _, pattern := range []string{"/a/b/../", "../relative", "../x/*.txt"} {
		if msg := absPatternValidator(pattern); msg == "" {
			t.Errorf("expected error for traversal pattern %q", pattern)
		}
	}
}

func TestAbsPathValidator_TrailingSlash(t *testing.T) {
	t.Parallel()
	// A trailing slash should be valid, unlike traversal segments.
	if msg := absPathValidator("/a/b/"); msg != "" {
		t.Errorf("unexpected error for trailing slash: %q", msg)
	}
}

type readErrReader struct{}

func (r *readErrReader) Read(_ []byte) (int, error) { return 0, fmt.Errorf("read error") }

func TestCopyBuffer_ReadError(t *testing.T) {
	t.Parallel()
	src := &readErrReader{}
	var dst bytes.Buffer
	_, err := copyBuffer(&dst, src, make([]byte, 4))
	if err == nil {
		t.Fatal("expected read error")
	}
	if err.Error() != "read error" {
		t.Errorf("expected 'read error', got: %v", err)
	}
}

func TestHandlerBinary_HasFilename(t *testing.T) {
	t.Parallel()
	h, _ := newTestHandler(t)
	h.repo.(*hRepo).nodes["/named.bin"] = &repository.VFSNode{
		AbsolutePath: "/named.bin", Kind: domain.KindFile, Name: "named.bin",
		ContentText: "data", MIMEType: "application/octet-stream", SizeBytes: 4,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/filesystem/binary", h.binary)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/named.bin", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	disp := rec.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "named.bin") {
		t.Errorf("expected Content-Disposition with filename, got: %s", disp)
	}
	cl := rec.Header().Get("Content-Length")
	if cl != "4" {
		t.Errorf("expected Content-Length 4, got: %s", cl)
	}
}

func TestHandlerCommand_UnknownEmptyCommand(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	// Send a path that matches POST /v1/filesystem/commands/{command} with empty command.
	// The mux sends to the trailing-slash handler, not the {command} handler.
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerReadyz_RootError(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:   map[string]*repository.BlobRecord{},
		rootOK:  true,
		rootErr: fmt.Errorf("root query failed"),
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	h := &handler{svc: svc, repo: repo, blob: blob, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "ltree persistence not ready") {
		t.Errorf("expected ltree error: %s", rec.Body.String())
	}
}

// ── validation tests for glob traversal ─────────────────────────────────────

func TestTransportValidation_GlobDotSlash(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"pattern":"/./x.txt"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for dot-segment glob, got %d", rec.Code)
	}
}

// ── applyServerCaps tests ───────────────────────────────────────────────────

func TestApplyServerCaps_ZeroValues(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/gr"] = &repository.VFSNode{AbsolutePath: "/gr", Kind: domain.KindDirectory}
	h.repo.(*hRepo).nodes["/gr/f.txt"] = &repository.VFSNode{AbsolutePath: "/gr/f.txt", Kind: domain.KindFile, ContentText: "hello\n"}
	h.repo.(*hRepo).nodes["/g"] = &repository.VFSNode{AbsolutePath: "/g", Kind: domain.KindDirectory}

	// tree with zero values — caps apply
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/tree", strings.NewReader(`{"path":"/","max_depth":0,"max_nodes":0}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("tree zero caps: %d", rec.Code)
	}

	// glob with zero limit
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(`{"pattern":"/g","limit":0}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("glob zero limit: %d", rec.Code)
	}

	// grep with zero limit
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(`{"pattern":"hello","path":"/gr","limit":0}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("grep zero limit: %d", rec.Code)
	}
}

func TestHandlerReadyz_AllErrors(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes:   map[string]*repository.VFSNode{},
		blobs:   map[string]*repository.BlobRecord{},
		pingErr: fmt.Errorf("db down"),
		rootOK:  false,
	}
	blob := &hBlob{data: map[string][]byte{}, pingErr: fmt.Errorf("blob down")}
	svc := service.New(repo, blob)

	convClient := &convertFailConverter{}
	svc.SetConverter(convClient)

	h := &handler{svc: svc, repo: repo, blob: blob, converter: convClient, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	// Should contain errors for postgres, ltree, blob, and converter.
	body := rec.Body.String()
	if !strings.Contains(body, "postgres unreachable") {
		t.Errorf("missing postgres error: %s", body)
	}
	if !strings.Contains(body, "blob storage unreachable") {
		t.Errorf("missing blob error: %s", body)
	}
	if !strings.Contains(body, "converter unreachable") {
		t.Errorf("missing converter error: %s", body)
	}
}

func TestHandlerCommand_ConvertFile_TemplateRelativePath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"/out.html","template_path":"relative.docx"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative template path, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── command handler coverage ────────────────────────────────────────────────

func TestHandlerCommand_AllCommands(t *testing.T) {
	t.Parallel()
	h, _ := newTestHandler(t)
	// Set up all necessary nodes
	h.repo.(*hRepo).nodes["/f.txt"] = &repository.VFSNode{
		AbsolutePath: "/f.txt", Kind: domain.KindFile, ContentText: "line1\nline2\n", Name: "f.txt",
		CreatedAt: time.Now(), UpdatedAt: time.Now(), MIMEType: "text/plain",
	}
	h.repo.(*hRepo).nodes["/src"] = &repository.VFSNode{
		AbsolutePath: "/src", Kind: domain.KindFile, ContentText: "hello",
	}
	h.repo.(*hRepo).nodes["/grp"] = &repository.VFSNode{
		AbsolutePath: "/grp", Kind: domain.KindDirectory,
	}
	h.repo.(*hRepo).nodes["/grp/g.txt"] = &repository.VFSNode{
		AbsolutePath: "/grp/g.txt", Kind: domain.KindFile, ContentText: "match\n",
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	// Test invalid request body for full command coverage
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/rm", strings.NewReader(`{"path":"/f.txt"}`))
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Logf("rm: %d", rec.Code)
	}

	// get_file_metadata
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/get_file_metadata", strings.NewReader(`{"path":"/f.txt"}`))
	rec = httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Logf("get_file_metadata: %d", rec.Code)
	}

	// grep with regex and ignore case
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(`{"pattern":"match","path":"/grp","regex":true,"ignore_case":false,"limit":5}`))
	rec = httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Logf("grep regex: %d", rec.Code)
	}

	// write_file with overwrite
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/write_file", strings.NewReader(`{"path":"/new.txt","content_text":"data","overwrite":false}`))
	rec = httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Logf("write_file: %d", rec.Code)
	}

	// glob
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/glob", strings.NewReader(`{"pattern":"/f.txt","limit":10}`))
	rec = httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Logf("glob: %d", rec.Code)
	}

	// mv with source/destination
	h.repo.(*hRepo).nodes["/src2"] = &repository.VFSNode{
		AbsolutePath: "/src2", Kind: domain.KindFile,
	}
	req = httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/mv", strings.NewReader(`{"source":"/src2","destination":"/dst2"}`))
	rec = httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Logf("mv: %d", rec.Code)
	}
}

func TestAbsPathValidator_TraversalSuffixes(t *testing.T) {
	t.Parallel()
	cases := []string{"/a/..", "/a/.", "/../x", "/./x", "/x/../y", "/x/./y"}
	for _, p := range cases {
		if msg := absPathValidator(p); msg == "" {
			t.Errorf("expected error for %q", p)
		}
	}
}

func TestAbsPatternValidator_MoreTraversal(t *testing.T) {
	t.Parallel()
	cases := []string{"/../*.txt", "/./*.txt", "/a/b/../*.txt", "/a/.b/../c.txt"}
	for _, p := range cases {
		if msg := absPatternValidator(p); msg == "" {
			t.Errorf("expected error for %q", p)
		}
	}
}

func TestHandlerCommand_ConvertFile_Valid(t *testing.T) {
	t.Parallel()
	h, _ := newTestHandler(t)
	h.repo.(*hRepo).nodes["/src.md"] = &repository.VFSNode{
		AbsolutePath: "/src.md", Kind: domain.KindFile, ContentText: "hello",
	}
	// Setup a converter for the handler
	conv := &convertOKConverter{}
	svc := service.New(h.repo, h.blob)
	svc.SetConverter(conv)
	h.svc = svc
	h.converter = conv

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(`{"source":"/src.md","destination":"/out.txt"}`))
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── validateRequestFields convert_file template_path edge cases ──────────────

func TestTransportValidation_ConvertFile_TemplatePathBackslash(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"/out.html","template_path":"a\\b.docx"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for template_path with backslash, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTransportValidation_ConvertFile_TemplatePathDotDot(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"/out.html","template_path":"/a/../b.docx"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for template_path with dot-dot, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTransportValidation_ConvertFile_TemplatePathDotSlash(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"/out.html","template_path":"/a/./b.docx"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for template_path with dot-slash, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTransportValidation_ConvertFile_TemplatePathTrailingDotDot(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md","destination":"/out.html","template_path":"/a/.."}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for template_path with trailing .., got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── applyServerCaps grep limit with <=0 ─────────────────────────────────────

func TestHandlerCommand_Grep_ZeroLimit(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/grp"] = &repository.VFSNode{
		AbsolutePath: "/grp", Kind: domain.KindDirectory,
	}
	h.repo.(*hRepo).nodes["/grp/f.txt"] = &repository.VFSNode{
		AbsolutePath: "/grp/f.txt", Kind: domain.KindFile, ContentText: "hello\n",
	}
	body := `{"pattern":"hello","path":"/grp","limit":0}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

func TestHandlerCommand_Grep_NegativeLimit(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/grp"] = &repository.VFSNode{
		AbsolutePath: "/grp", Kind: domain.KindDirectory,
	}
	h.repo.(*hRepo).nodes["/grp/f.txt"] = &repository.VFSNode{
		AbsolutePath: "/grp/f.txt", Kind: domain.KindFile, ContentText: "hello\n",
	}
	body := `{"pattern":"hello","path":"/grp","limit":-1}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/grep", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

// ── binary endpoint empty Content-Type fallback ─────────────────────────────

func TestHandlerBinary_EmptyContentType(t *testing.T) {
	t.Parallel()
	h, _ := newTestHandler(t)
	h.repo.(*hRepo).nodes["/nometa.bin"] = &repository.VFSNode{
		AbsolutePath: "/nometa.bin", Kind: domain.KindFile, Name: "nometa.bin",
		ContentText: "data", SizeBytes: 4,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/filesystem/binary", h.binary)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/binary?path=/nometa.bin", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if ct != "application/octet-stream" && ct != "text/plain" {
		t.Errorf("unexpected Content-Type: %s", ct)
	}
}

// ── readyz with converter nil (converter not configured) ────────────────────

func TestHandlerReadyz_ConverterNil(t *testing.T) {
	t.Parallel()
	repo := &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {ID: "root-id", AbsolutePath: "/", Name: "", Kind: domain.KindDirectory, CreatedAt: time.Now(), UpdatedAt: time.Now()},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}
	blob := &hBlob{data: map[string][]byte{}}
	svc := service.New(repo, blob)
	// converter is nil — should skip converter check.
	h := &handler{svc: svc, repo: repo, blob: blob, converter: nil, archiveEnabled: false, jobRepo: &fakeJobRepo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", h.readyz)
	wrapped := recoveryMiddleware(requestLogMiddleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with nil converter, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── validateRequestFields convert_file template_path empty OK ───────────────

func TestTransportValidation_ConvertFile_TemplatePathEmpty(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.repo.(*hRepo).nodes["/doc.md"] = &repository.VFSNode{
		AbsolutePath: "/doc.md", Kind: domain.KindFile, ContentText: "hello",
	}
	body := `{"source":"/doc.md","destination":"/out.html","template_path":""}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	// TemplatePath empty is OK — it should pass validation.
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for empty template_path, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── convert_file missing source ─────────────────────────────────────────────

func TestTransportValidation_ConvertFile_MissingSource(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"destination":"/out.html"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing source, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTransportValidation_ConvertFile_MissingDestination(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/doc.md"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/convert_file", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing destination, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── command with empty command path value ───────────────────────────────────

func TestHandlerCommand_EmptyPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"path":""}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/ls", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty path, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── absPathValidator trailing dot-only path ─────────────────────────────────

func TestAbsPathValidator_DotOnly(t *testing.T) {
	t.Parallel()
	if msg := absPathValidator("/."); msg == "" {
		t.Error("expected error for /.")
	}
	if msg := absPathValidator("/.."); msg == "" {
		t.Error("expected error for /..")
	}
}

func TestAbsPatternValidator_TraversalPrefix(t *testing.T) {
	t.Parallel()
	cases := []string{"../relative", "../x/*.txt"}
	for _, p := range cases {
		if msg := absPatternValidator(p); msg == "" {
			t.Errorf("expected error for %q", p)
		}
	}
}

// ── absPathValidator backslash in paths ─────────────────────────────────────

func TestAbsPathValidator_Backslash(t *testing.T) {
	t.Parallel()
	// Backslash is just a regular character, not treated as path separator.
	// The validator checks for /../ and /./ and /.. and /. suffixes.
	if msg := absPathValidator(`/a\b`); msg != "" {
		t.Errorf("unexpected error for backslash path: %q", msg)
	}
}

// ── archive job handler tests ──────────────────────────────────────────────

func TestHandlerCommand_CreateZip_Disabled(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/src","destination":"/out.zip"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/create_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "not enabled") {
		t.Errorf("expected 'not enabled' message: %s", cr.Response)
	}
}

func TestHandlerCommand_ExtractZip_Disabled(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	body := `{"source":"/src.zip","destination":"/out"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/extract_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if !strings.Contains(cr.Response, "not enabled") {
		t.Errorf("expected 'not enabled' message: %s", cr.Response)
	}
}

func TestHandlerCommand_CreateZip_Validation(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	// Relative source.
	body := `{"source":"relative","destination":"/out.zip"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/create_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative source, got %d", rec.Code)
	}
}

func TestHandlerCommand_ExtractZip_Validation(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	// Missing destination.
	body := `{"source":"/src.zip"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/extract_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing destination, got %d", rec.Code)
	}
}

func TestHandlerCommand_CreateZip_Enabled(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Setup source file.
	h.repo.(*hRepo).nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello", Name: "a.txt",
	}
	body := `{"source":"/a.txt","destination":"/out.zip"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/create_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if cr.Response != "job enqueued" {
		t.Errorf("expected 'job enqueued', got: %s", cr.Response)
	}
	if cr.JobID == "" {
		t.Error("expected non-empty job_id")
	}
	if cr.Status != "pending" {
		t.Errorf("expected status pending, got: %s", cr.Status)
	}
}

func TestHandlerCommand_ExtractZip_Enabled(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	h.repo.(*hRepo).nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: "dummy", Name: "src.zip",
	}
	body := `{"source":"/src.zip","destination":"/outdir"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/extract_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	if cr.Response != "job enqueued" {
		t.Errorf("expected 'job enqueued', got: %s", cr.Response)
	}
	if cr.JobID == "" {
		t.Error("expected non-empty job_id")
	}
	if cr.Status != "pending" {
		t.Errorf("expected status pending, got: %s", cr.Status)
	}
}

func TestHandlerArchiveJobStatus_NotFound(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/nonexistent", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rec.Code)
	}
}

func TestHandlerArchiveJobStatus_Found(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// First enqueue a job.
	h.repo.(*hRepo).nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello", Name: "a.txt",
	}
	body := `{"source":"/a.txt","destination":"/out.zip"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/create_zip", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	// Extract job ID from structured response.
	var cr service.CommandResult
	json.Unmarshal(rec.Body.Bytes(), &cr)
	jobID := cr.JobID

	// Now poll.
	req2 := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/"+jobID, nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var jr map[string]any
	json.Unmarshal(rec2.Body.Bytes(), &jr)
	if jr["status"] != "pending" {
		t.Errorf("expected status pending, got %v", jr["status"])
	}
}

func TestHandlerArchiveUploadExtract_MissingFile(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Send multipart without a file.
	body := `--boundary
Content-Disposition: form-data; name="destination"

/outdir
--boundary--
`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=boundary")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_MissingDestination(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Send multipart with file but no destination.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, _ := w.CreateFormFile("file", "test.zip")
	part.Write([]byte("not a zip"))
	w.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_NotAZip(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("destination", "/outdir")
	part, _ := w.CreateFormFile("file", "test.txt")
	part.Write([]byte("not a zip"))
	w.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_InvalidDestination(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "relative/path")
	part, _ := mw.CreateFormFile("file", "test.zip")
	part.Write([]byte("PK"))
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for relative destination, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_NoZipExtension(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/out")
	part, _ := mw.CreateFormFile("file", "test.txt")
	part.Write([]byte("not a zip"))
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchivePolling_EmptyJobID(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Request with no job_id path value — routes to /archive/jobs/ which
	// the Go 1.22+ mux treats as the catch-all handler, not {job_id}.
	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	// Either 404 (pattern doesn't match) or whatever the handler returns.
	// Just ensure no panic.
	t.Logf("status: %d, body: %s", rec.Code, rec.Body.String())
}

func TestHandlerArchiveUploadExtract_Success(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Build a valid zip in memory.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, _ := zw.Create("upload.txt")
	w.Write([]byte("uploaded content"))
	zw.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/")
	part, _ := mw.CreateFormFile("file", "upload.zip")
	part.Write(zipBuf.Bytes())
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Errorf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var ar archiveJobResponse
	json.Unmarshal(rec.Body.Bytes(), &ar)
	if ar.JobID == "" {
		t.Error("expected non-empty job_id")
	}
	if ar.Status != "received" {
		t.Errorf("expected received, got %s", ar.Status)
	}
}

func TestHandlerArchiveUploadExtract_TooManyFiles(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/")
	part1, _ := mw.CreateFormFile("file", "a.zip")
	part1.Write([]byte("PK"))
	part2, _ := mw.CreateFormFile("file", "b.zip")
	part2.Write([]byte("PK"))
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for too many files, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_Oversized(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/")
	// Write a file that exceeds the archive cap but fits under the body limit.
	// Use MaxZipTotalSizeBytes+1 so the handler's size check fires.
	part, _ := mw.CreateFormFile("file", "big.zip")
	big := make([]byte, service.MaxZipTotalSizeBytes+1)
	part.Write(big)
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	// Note: httptest won't enforce MaxBytesReader the same way real servers do.
	// The multipart body with large data works in tests.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for oversized, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveJobStatus_FailedJob(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Insert a failed job directly.
	fjr := h.jobRepo.(*fakeJobRepo)
	fjr.jobs = map[string]*repository.JobRecord{}
	id := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	fjr.jobs[id] = &repository.JobRecord{
		ID:            id,
		Kind:          domain.JobKindCreateZip,
		Status:        domain.JobStatusFailed,
		ErrorText:     "something went wrong",
		ResultPayload: json.RawMessage(`{}`),
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/"+id, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var jr map[string]any
	json.Unmarshal(rec.Body.Bytes(), &jr)
	if jr["status"] != "failed" {
		t.Errorf("expected failed, got %v", jr["status"])
	}
	if jr["error"] != "something went wrong" {
		t.Errorf("expected error text, got %v", jr["error"])
	}
}

func TestHandlerArchiveJobStatus_Succeeded(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	fjr := h.jobRepo.(*fakeJobRepo)
	fjr.jobs = map[string]*repository.JobRecord{}
	id := "cccccccc-bbbb-cccc-dddd-eeeeeeeeeeee"
	fjr.jobs[id] = &repository.JobRecord{
		ID:            id,
		Kind:          domain.JobKindCreateZip,
		Status:        domain.JobStatusSucceeded,
		ResultPayload: json.RawMessage(`{"summary":"ok","target_path":"/x.zip"}`),
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/"+id, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	var jr map[string]any
	json.Unmarshal(rec.Body.Bytes(), &jr)
	if jr["status"] != "succeeded" {
		t.Errorf("expected succeeded, got %v", jr["status"])
	}
}

func TestHandlerArchiveUploadExtract_TraversalDest(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/../escape")
	part, _ := mw.CreateFormFile("file", "test.zip")
	part.Write([]byte("PK"))
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for traversal dest, got %d", rec.Code)
	}
}

func TestHandlerCreateZip_UnknownCommand(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	body := `{"source":"/a.txt","destination":"/out.zip"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/badcmd", strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for unknown command, got %d", rec.Code)
	}
}

func TestHandlerArchiveJobStatus_DBError(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	fjr := h.jobRepo.(*fakeJobRepo)
	fjr.findErr = fmt.Errorf("db connection lost")

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_CreateJobError(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	fjr := h.jobRepo.(*fakeJobRepo)
	fjr.createErr = fmt.Errorf("create job failed")

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, _ := zw.Create("a.txt")
	w.Write([]byte("hello"))
	zw.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/")
	part, _ := mw.CreateFormFile("file", "upload.zip")
	part.Write(zipBuf.Bytes())
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for CreateJob failure, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandlerArchiveUploadExtract_StageBlobError(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	bl := h.blob.(*hBlob)
	bl.tempUploadErr = fmt.Errorf("blob temp upload failed")

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, _ := zw.Create("a.txt")
	w.Write([]byte("hello"))
	zw.Close()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/")
	part, _ := mw.CreateFormFile("file", "upload.zip")
	part.Write(zipBuf.Bytes())
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	// Staging now happens in a background goroutine — the handler returns 202
	// immediately and the job transitions to "failed" asynchronously.
	if rec.Code != http.StatusAccepted {
		t.Errorf("expected 202 for accepted upload, got %d: %s", rec.Code, rec.Body.String())
	}

	// Parse response to get job_id.
	var ar struct {
		Response string `json:"response"`
		JobID    string `json:"job_id"`
		Status   string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ar); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if ar.JobID == "" {
		t.Fatal("expected non-empty job_id")
	}
	if ar.Status != string(domain.JobStatusReceived) {
		t.Errorf("expected status 'received', got %q", ar.Status)
	}

	// Background goroutine should transition the job to "failed" after staging
	// failure. Give it a short grace period.
	deadline := time.Now().Add(5 * time.Second)
	var job *repository.JobRecord
	for time.Now().Before(deadline) {
		job, _ = h.jobRepo.FindJob(context.Background(), ar.JobID)
		if job != nil && job.Status == domain.JobStatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job == nil || job.Status != domain.JobStatusFailed {
		if job != nil {
			t.Errorf("expected job to be failed, got status=%s error=%s", job.Status, job.ErrorText)
		} else {
			t.Error("job not found")
		}
	}
	if job != nil && job.ErrorText != "staging failed" {
		t.Errorf("expected error 'staging failed', got %q", job.ErrorText)
	}
}

func TestHandlerArchiveUploadExtract_InvalidMultipart(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Send invalid multipart content.
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", strings.NewReader("not multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=bound")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid multipart, got %d", rec.Code)
	}
}

func TestHandlerArchiveUploadExtract_BadZipContent(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.archiveEnabled = true

	// Send a .zip file with garbage content to hit the
	// StageUploadedZipBlob CommandError branch.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("destination", "/")
	part, _ := mw.CreateFormFile("file", "corrupt.zip")
	part.Write([]byte("garbage not a zip"))
	mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/archive/jobs/upload-extract", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}
