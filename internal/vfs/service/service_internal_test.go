// Package service provides the virtual filesystem command orchestration.
package service

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestSplitPath_Root(t *testing.T) {
	// Cover the root-path branch that is never reached through the public API.
	if got := splitPath("/"); got != nil {
		t.Errorf("splitPath(\"/\") = %v, want nil", got)
	}
}

func TestIsBinaryNode_Nil(t *testing.T) {
	// Cover the nil-check branch (node == nil → return false).
	if isBinaryNode(nil) {
		t.Error("isBinaryNode(nil) should return false")
	}
}

func TestIsBinaryNode_NoBlob(t *testing.T) {
	// Cover the node.BlobID == nil → return false branch.
	node := &repository.VFSNode{
		BlobID:      nil,
		MIMEType:    "application/octet-stream",
		ContentText: "hello",
	}
	if isBinaryNode(node) {
		t.Error("isBinaryNode with nil BlobID should return false")
	}
}

func TestIsBinaryNode_BlobWithEmptyText(t *testing.T) {
	// Blob-backed node with empty ContentText is always binary,
	// even if MIME looks text-like.
	blobID := "b-1"
	node := &repository.VFSNode{
		BlobID:      &blobID,
		MIMEType:    "text/html",
		ContentText: "",
	}
	if !isBinaryNode(node) {
		t.Error("isBinaryNode with BlobID and empty ContentText should return true")
	}

	node.MIMEType = "application/json"
	if !isBinaryNode(node) {
		t.Error("isBinaryNode with BlobID and empty ContentText should return true (json)")
	}

	node.MIMEType = "text/plain"
	if !isBinaryNode(node) {
		t.Error("isBinaryNode with BlobID and empty ContentText should return true (text/plain)")
	}
}

func TestIsBinaryNode_BlobWithExtractedText(t *testing.T) {
	// Blob-backed node with non-empty ContentText (extracted from document)
	// should NOT be considered binary — read_file and grep can use it.
	blobID := "b-1"
	node := &repository.VFSNode{
		BlobID:      &blobID,
		MIMEType:    "application/pdf",
		ContentText: "extracted text from PDF",
	}
	if isBinaryNode(node) {
		t.Error("isBinaryNode with BlobID and non-empty ContentText should return false")
	}
}

func TestValidateDocumentPairService_UnsupportedSource(t *testing.T) {
	err := validateDocumentPairService("exe", "pdf")
	if err == nil {
		t.Fatal("expected error for unsupported source format")
	}
	if err.Error() != "convert_file: unsupported source format 'exe'" {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateDocumentPairService_UnsupportedTarget(t *testing.T) {
	err := validateDocumentPairService("md", "exe")
	if err == nil {
		t.Fatal("expected error for unsupported target format")
	}
	if err.Error() != "convert_file: unsupported target format 'exe'" {
		t.Errorf("unexpected error: %v", err)
	}
}

// ── minimal fakes for persist*Tx internal tests ──────────────────────────

type intRepo struct {
	tx      *intTx
	blobErr error // for CreateBlob/DeleteBlob errors in persistBinaryOutputTx
}

func (r *intRepo) BeginTx(_ context.Context) (repository.Tx, error) {
	if r.tx == nil {
		return nil, fmt.Errorf("begin tx not configured")
	}
	if r.tx.beginErr != nil {
		return nil, r.tx.beginErr
	}
	return r.tx, nil
}

// Stubs for unused Repository methods.
func (r *intRepo) Create(_ context.Context, _ *repository.VFSNode) error { panic("unexpected") }
func (r *intRepo) FindByPath(_ context.Context, _ string) (*repository.VFSNode, error) {
	panic("unexpected")
}
func (r *intRepo) Update(_ context.Context, _ *repository.VFSNode) error { panic("unexpected") }
func (r *intRepo) UpdateFileAtPath(_ context.Context, _ *repository.VFSNode, _ string) error {
	panic("unexpected")
}
func (r *intRepo) Delete(_ context.Context, _ string) error { panic("unexpected") }
func (r *intRepo) DeleteFile(_ context.Context, _ string) (*repository.VFSNode, error) {
	panic("unexpected")
}
func (r *intRepo) MoveSubtree(_ context.Context, _, _ string) error { panic("unexpected") }
func (r *intRepo) ListChildren(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	panic("unexpected")
}
func (r *intRepo) ListDescendants(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	panic("unexpected")
}
func (r *intRepo) ListDescendantsBounded(_ context.Context, _ string, _ int) ([]*repository.VFSNode, bool, error) {
	panic("unexpected")
}
func (r *intRepo) HasAnyDescendant(_ context.Context, _ string) (bool, error) { panic("unexpected") }
func (r *intRepo) Root(_ context.Context) (*repository.VFSNode, error)        { panic("unexpected") }
func (r *intRepo) LockScope(_ context.Context, _ string) error                { panic("unexpected") }
func (r *intRepo) Ping(_ context.Context) error                               { return nil }
func (r *intRepo) CreateBlob(_ context.Context, b *repository.BlobRecord) error {
	if r.blobErr != nil {
		return r.blobErr
	}
	b.ID = "blob-id-1"
	return nil
}
func (r *intRepo) FindBlob(_ context.Context, _ string) (*repository.BlobRecord, error) {
	panic("unexpected")
}
func (r *intRepo) DeleteBlob(_ context.Context, _ string) error { return nil }

type intTx struct {
	beginErr  error
	lockErr   error
	lockCalls []string
	findNode  *repository.VFSNode
	findErr   error
	createErr error
	updateErr error
	commitErr error
}

// Tx embeds Repository.
func (t *intTx) Create(_ context.Context, node *repository.VFSNode) error {
	if t.createErr != nil {
		return t.createErr
	}
	return nil
}
func (t *intTx) FindByPath(_ context.Context, _ string) (*repository.VFSNode, error) {
	if t.findErr != nil {
		return nil, t.findErr
	}
	return t.findNode, nil
}
func (t *intTx) Update(_ context.Context, _ *repository.VFSNode) error {
	if t.updateErr != nil {
		return t.updateErr
	}
	return nil
}
func (t *intTx) UpdateFileAtPath(_ context.Context, _ *repository.VFSNode, _ string) error {
	panic("unexpected")
}
func (t *intTx) FindByPathForUpdate(_ context.Context, _ string) (*repository.VFSNode, error) {
	panic("unexpected")
}
func (t *intTx) FindByPathForShare(_ context.Context, _ string) (*repository.VFSNode, error) {
	panic("unexpected")
}
func (t *intTx) CreateBounded(_ context.Context, _ *repository.VFSNode) error { panic("unexpected") }
func (t *intTx) DeleteFile(_ context.Context, _ string) (*repository.VFSNode, error) {
	panic("unexpected")
}
func (t *intTx) LockScope(_ context.Context, p string) error {
	t.lockCalls = append(t.lockCalls, p)
	return t.lockErr
}
func (t *intTx) Commit(_ context.Context) error   { return t.commitErr }
func (t *intTx) Rollback(_ context.Context) error { return nil }

// Stubs for unused Tx methods.
func (t *intTx) Delete(_ context.Context, _ string) error         { panic("unexpected") }
func (t *intTx) MoveSubtree(_ context.Context, _, _ string) error { panic("unexpected") }
func (t *intTx) ListChildren(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	panic("unexpected")
}
func (t *intTx) ListDescendants(_ context.Context, _ string) ([]*repository.VFSNode, error) {
	panic("unexpected")
}
func (t *intTx) ListDescendantsBounded(_ context.Context, _ string, _ int) ([]*repository.VFSNode, bool, error) {
	panic("unexpected")
}
func (t *intTx) HasAnyDescendant(_ context.Context, _ string) (bool, error)   { panic("unexpected") }
func (t *intTx) Root(_ context.Context) (*repository.VFSNode, error)          { panic("unexpected") }
func (t *intTx) CreateBlob(_ context.Context, _ *repository.BlobRecord) error { panic("unexpected") }
func (t *intTx) FindBlob(_ context.Context, _ string) (*repository.BlobRecord, error) {
	panic("unexpected")
}
func (t *intTx) DeleteBlob(_ context.Context, _ string) error     { panic("unexpected") }
func (t *intTx) Ping(_ context.Context) error                     { return nil }
func (t *intTx) BeginTx(_ context.Context) (repository.Tx, error) { panic("unexpected") }

type intBlob struct {
	putErr error
	putKey string
}

func (b *intBlob) Put(_ context.Context, _ io.Reader, _ int64) (string, error) {
	if b.putErr != nil {
		return "", b.putErr
	}
	if b.putKey == "" {
		return "default-key", nil
	}
	return b.putKey, nil
}
func (b *intBlob) TempUpload(_ context.Context, _ io.Reader, _ int64) (string, error) {
	panic("unexpected")
}
func (b *intBlob) CommitTemp(_ context.Context, _ string) (string, error)  { panic("unexpected") }
func (b *intBlob) AbortTemp(_ context.Context, _ string) error             { panic("unexpected") }
func (b *intBlob) Open(_ context.Context, _ string) (io.ReadCloser, error) { panic("unexpected") }
func (b *intBlob) Delete(_ context.Context, _ string) error                { return nil }
func (b *intBlob) Ping(_ context.Context) error                            { return nil }
func (b *intBlob) Get(_ context.Context, _ string) (io.ReadCloser, error)  { panic("unexpected") }

// ── persistTextOutputTx tests ─────────────────────────────────────────────

func TestPersistTextOutputTx_RootPath(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistTextOutputTx(context.Background(), "/", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite root") {
		t.Errorf("expected 'cannot overwrite root', got %q", result.Response)
	}
}

func TestPersistTextOutputTx_EmptyMimeDefaults(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	// Empty mime should default to "text/plain" internally — no visible change in result.
	result, err := svc.persistTextOutputTx(context.Background(), "/newfile.txt", []byte("hello"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestPersistTextOutputTx_BeginTxError(t *testing.T) {
	tx := &intTx{beginErr: fmt.Errorf("db connection lost")}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "db connection lost") {
		t.Errorf("expected 'db connection lost', got %v", err)
	}
}

func TestPersistTextOutputTx_LockScopeError(t *testing.T) {
	tx := &intTx{lockErr: fmt.Errorf("deadlock detected")}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "deadlock detected") {
		t.Errorf("expected 'deadlock detected', got %v", err)
	}
}

func TestPersistTextOutputTx_FindByPathError(t *testing.T) {
	tx := &intTx{findErr: fmt.Errorf("connection reset")}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("expected 'connection reset', got %v", err)
	}
}

func TestPersistTextOutputTx_OverwriteDestinationDeleted(t *testing.T) {
	// overwrite=true, but currentDst is nil (deleted during conversion)
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", true, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestPersistTextOutputTx_OverwriteDirectory(t *testing.T) {
	tx := &intTx{
		findNode: &repository.VFSNode{
			AbsolutePath: "/dir",
			Kind:         domain.KindDirectory,
		},
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistTextOutputTx(context.Background(), "/dir", []byte("data"), "", true, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected 'cannot overwrite directory', got %q", result.Response)
	}
}

func TestPersistTextOutputTx_NonOverwriteDestinationAppeared(t *testing.T) {
	// overwrite=false, but currentDst exists (created during conversion)
	tx := &intTx{
		findNode: &repository.VFSNode{
			AbsolutePath: "/file.txt",
			Kind:         domain.KindFile,
		},
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got %q", result.Response)
	}
}

func TestPersistTextOutputTx_OverwriteUpdateError(t *testing.T) {
	tx := &intTx{
		findNode: &repository.VFSNode{
			AbsolutePath: "/file.txt",
			Kind:         domain.KindFile,
		},
		updateErr: fmt.Errorf("version conflict"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", true, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "version conflict") {
		t.Errorf("expected 'version conflict', got %v", err)
	}
}

func TestPersistTextOutputTx_CommitError(t *testing.T) {
	tx := &intTx{
		findNode:  nil,
		commitErr: fmt.Errorf("tx commit failed"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "tx commit failed") {
		t.Errorf("expected 'tx commit failed', got %v", err)
	}
}

func TestPersistTextOutputTx_CreateDuplicateError(t *testing.T) {
	tx := &intTx{
		findNode:  nil,
		createErr: fmt.Errorf("duplicate key value violates unique constraint"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got %q", result.Response)
	}
}

func TestPersistTextOutputTx_CreateNonDuplicateError(t *testing.T) {
	tx := &intTx{
		findNode:  nil,
		createErr: fmt.Errorf("foreign key violation"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistTextOutputTx(context.Background(), "/file.txt", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "foreign key violation") {
		t.Errorf("expected 'foreign key violation', got %v", err)
	}
}

// ── persistBinaryOutputTx tests ────────────────────────────────────────────

func TestPersistBinaryOutputTx_RootPath(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite root") {
		t.Errorf("expected 'cannot overwrite root', got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_EmptyMimeDefaults(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/newfile.bin", []byte("binary"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_PutError(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{putErr: fmt.Errorf("bucket not found")}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "bucket not found") {
		t.Errorf("expected 'bucket not found', got %v", err)
	}
}

func TestPersistBinaryOutputTx_CreateBlobError(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx, blobErr: fmt.Errorf("blob table full")}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "blob table full") {
		t.Errorf("expected 'blob table full', got %v", err)
	}
}

func TestPersistBinaryOutputTx_BeginTxError(t *testing.T) {
	tx := &intTx{beginErr: fmt.Errorf("connection pool exhausted")}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "connection pool exhausted") {
		t.Errorf("expected 'connection pool exhausted', got %v", err)
	}
}

func TestPersistBinaryOutputTx_LockScopeError(t *testing.T) {
	tx := &intTx{lockErr: fmt.Errorf("lock timeout")}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "lock timeout") {
		t.Errorf("expected 'lock timeout', got %v", err)
	}
}

func TestPersistBinaryOutputTx_FindByPathError(t *testing.T) {
	tx := &intTx{findErr: fmt.Errorf("query canceled")}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "query canceled") {
		t.Errorf("expected 'query canceled', got %v", err)
	}
}

func TestPersistBinaryOutputTx_OverwriteDestinationDeleted(t *testing.T) {
	tx := &intTx{findNode: nil}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", true, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response != "" {
		t.Errorf("expected empty response, got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_OverwriteDirectory(t *testing.T) {
	tx := &intTx{
		findNode: &repository.VFSNode{
			AbsolutePath: "/dir",
			Kind:         domain.KindDirectory,
		},
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/dir", []byte("data"), "", true, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "cannot overwrite directory") {
		t.Errorf("expected 'cannot overwrite directory', got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_NonOverwriteDestinationAppeared(t *testing.T) {
	tx := &intTx{
		findNode: &repository.VFSNode{
			AbsolutePath: "/file.bin",
			Kind:         domain.KindFile,
		},
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_OverwriteUpdateError(t *testing.T) {
	tx := &intTx{
		findNode: &repository.VFSNode{
			AbsolutePath: "/file.bin",
			Kind:         domain.KindFile,
		},
		updateErr: fmt.Errorf("stale version"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", true, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "stale version") {
		t.Errorf("expected 'stale version', got %v", err)
	}
}

func TestPersistBinaryOutputTx_CommitError(t *testing.T) {
	tx := &intTx{
		findNode:  nil,
		commitErr: fmt.Errorf("tx commit conflict"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "tx commit conflict") {
		t.Errorf("expected 'tx commit conflict', got %v", err)
	}
}

func TestPersistBinaryOutputTx_CreateDuplicateError(t *testing.T) {
	tx := &intTx{
		findNode:  nil,
		createErr: fmt.Errorf("duplicate key"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_CreateNonDuplicateError(t *testing.T) {
	tx := &intTx{
		findNode:  nil,
		createErr: fmt.Errorf("integrity constraint violation"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", false, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "integrity constraint violation") {
		t.Errorf("expected 'integrity constraint violation', got %v", err)
	}
}

func TestPersistBinaryOutputTx_OverwriteCreateDuplicateError(t *testing.T) {
	// overwrite=true, destination was deleted, Create fails with duplicate
	tx := &intTx{
		findNode:  nil,
		createErr: fmt.Errorf("duplicate key value"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	result, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", true, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("expected 'File exists', got %q", result.Response)
	}
}

func TestPersistBinaryOutputTx_OverwriteCreateNonDuplicateError(t *testing.T) {
	// overwrite=true, destination was deleted, Create fails with non-duplicate error
	tx := &intTx{
		findNode:  nil,
		createErr: fmt.Errorf("check constraint violation"),
	}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	_, err := svc.persistBinaryOutputTx(context.Background(), "/file.bin", []byte("data"), "", true, false)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "check constraint violation") {
		t.Errorf("expected 'check constraint violation', got %v", err)
	}
}

func TestPersistTextOutputTx_LockOrderSorted(t *testing.T) {
	t.Parallel()
	tx := &intTx{findNode: &repository.VFSNode{AbsolutePath: "/deep/path.txt"}}
	repo := &intRepo{tx: tx}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	// Path "/deep/path.txt" => dstParent "/deep".
	// With sortScopes, locks must be acquired in sorted order: ["/deep", "/deep/path.txt"].
	_, err := svc.persistTextOutputTx(context.Background(), "/deep/path.txt", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tx.lockCalls) < 2 {
		t.Fatalf("expected at least 2 lock calls, got %d: %v", len(tx.lockCalls), tx.lockCalls)
	}
	if !sort.StringsAreSorted(tx.lockCalls) {
		t.Errorf("lock calls not sorted: %v", tx.lockCalls)
	}
	// Verify parent is locked before child (specific to this path).
	if tx.lockCalls[0] != "/deep" {
		t.Errorf("expected first lock /deep, got %s", tx.lockCalls[0])
	}
	if tx.lockCalls[1] != "/deep/path.txt" {
		t.Errorf("expected second lock /deep/path.txt, got %s", tx.lockCalls[1])
	}
}

func TestPersistBinaryOutputTx_LockOrderSorted(t *testing.T) {
	t.Parallel()
	tx := &intTx{findNode: &repository.VFSNode{AbsolutePath: "/deep/path.bin"}}
	repo := &intRepo{tx: tx, blobErr: nil}
	blob := &intBlob{}
	svc := &Service{repo: repo, blob: blob}

	// Path "/deep/path.bin" => dstParent "/deep".
	// With sortScopes, locks must be acquired in sorted order: ["/deep", "/deep/path.bin"].
	_, err := svc.persistBinaryOutputTx(context.Background(), "/deep/path.bin", []byte("data"), "", false, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tx.lockCalls) < 2 {
		t.Fatalf("expected at least 2 lock calls, got %d: %v", len(tx.lockCalls), tx.lockCalls)
	}
	if !sort.StringsAreSorted(tx.lockCalls) {
		t.Errorf("lock calls not sorted: %v", tx.lockCalls)
	}
	if tx.lockCalls[0] != "/deep" {
		t.Errorf("expected first lock /deep, got %s", tx.lockCalls[0])
	}
	if tx.lockCalls[1] != "/deep/path.bin" {
		t.Errorf("expected second lock /deep/path.bin, got %s", tx.lockCalls[1])
	}
}
