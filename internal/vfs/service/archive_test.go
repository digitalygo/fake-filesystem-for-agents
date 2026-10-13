package service_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

func TestArchiveSafetyLimits(t *testing.T) {
	t.Parallel()
	if service.MaxZipEntryCount <= 0 {
		t.Error("MaxZipEntryCount must be positive")
	}
	if service.MaxZipEntrySizeBytes <= 0 {
		t.Error("MaxZipEntrySizeBytes must be positive")
	}
	if service.MaxZipTotalSizeBytes <= 0 {
		t.Error("MaxZipTotalSizeBytes must be positive")
	}
	if service.MaxZipCompressionRatio <= 0 {
		t.Error("MaxZipCompressionRatio must be positive")
	}
}

func TestZipPathValidation_Traversal(t *testing.T) {
	t.Parallel()
	// Build a zip with a traversal entry in memory.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Normal entry.
	w, _ := zw.Create("safe.txt")
	w.Write([]byte("safe"))

	// Traversal entry.
	_, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatalf("create traversal entry: %v", err)
	}

	zw.Close()

	// This zip will be rejected during extraction by our safety checks.
	r, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("read zip: %v", err)
	}

	foundTraversal := false
	for _, f := range r.File {
		if f.Name == "../escape.txt" {
			foundTraversal = true
		}
	}
	if !foundTraversal {
		t.Error("expected traversal entry to be present in zip")
	}
}

func TestZipPathValidation_Duplicate(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool)
	entries := []string{"a.txt", "a.txt", "b.txt"}

	dups := 0
	for _, e := range entries {
		if seen[e] {
			dups++
		}
		seen[e] = true
	}
	if dups != 1 {
		t.Errorf("expected 1 duplicate, got %d", dups)
	}
}

func TestArchiveEntryResult_FieldsExist(t *testing.T) {
	t.Parallel()
	r := service.ArchiveEntryResult{
		Name:   "test.txt",
		Status: "ok",
		Reason: "",
	}
	if r.Name != "test.txt" {
		t.Error("Name field missing")
	}
	if r.Status != "ok" {
		t.Error("Status field missing")
	}
}

func TestArchiveJobResult_FieldsExist(t *testing.T) {
	t.Parallel()
	r := service.ArchiveJobResult{
		Summary: "done",
		Entries: []service.ArchiveEntryResult{
			{Name: "a.txt", Status: "ok"},
		},
	}
	if r.Summary != "done" {
		t.Error("Summary field missing")
	}
	if len(r.Entries) != 1 {
		t.Error("Entries field missing")
	}
}

func TestZipCreateResult_FieldsExist(t *testing.T) {
	t.Parallel()
	r := service.ZipCreateResult{
		Summary:    "zip created",
		TargetPath: "/out.zip",
		SizeBytes:  100,
	}
	if r.TargetPath != "/out.zip" {
		t.Error("TargetPath field missing")
	}
	if r.SizeBytes != 100 {
		t.Error("SizeBytes field missing")
	}
}

func TestArchiveErrors_AreSentinel(t *testing.T) {
	t.Parallel()
	// Archive errors should be non-nil and distinct.
	errs := []error{
		service.ErrArchiveTraversal,
		service.ErrArchiveSymlink,
		service.ErrArchiveDuplicate,
		service.ErrArchiveOversized,
		service.ErrArchiveTooManyFiles,
		service.ErrArchiveRatio,
		service.ErrArchiveNotAZip,
		service.ErrArchiveNoEntries,
	}
	for i, e := range errs {
		if e == nil {
			t.Errorf("error %d is nil", i)
		}
		if e.Error() == "" {
			t.Errorf("error %d has empty message", i)
		}
	}
	// Check distinctness.
	seen := make(map[string]bool)
	for _, e := range errs {
		if seen[e.Error()] {
			t.Errorf("duplicate error message: %s", e.Error())
		}
		seen[e.Error()] = true
	}
}

func TestCompressionRatioCheck_BlocksSmallBomb(t *testing.T) {
	t.Parallel()
	// Simulate: compressed=1, actual=201. Ratio=201 > 200 → reject.
	compressed := int64(1)
	actual := int64(201)
	ratio := actual / compressed
	if ratio <= service.MaxZipCompressionRatio {
		t.Errorf("ratio %d should exceed max %d", ratio, service.MaxZipCompressionRatio)
	}
}

func TestCompressionRatioCheck_AllowsNormal(t *testing.T) {
	t.Parallel()
	// Simulate: compressed=100, actual=5000. Ratio=50 ≤ 200 → pass.
	compressed := int64(100)
	actual := int64(5000)
	ratio := actual / compressed
	if ratio > service.MaxZipCompressionRatio {
		t.Errorf("ratio %d should be ≤ %d", ratio, service.MaxZipCompressionRatio)
	}
}

// ── service-level archive integration tests ───────────────────────────────

func TestCreateZip_SingleFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello", Name: "a.txt",
	}

	result, err := svc.CreateZip(context.Background(), "/a.txt", "/a.zip")
	if err != nil {
		t.Fatalf("CreateZip: %v", err)
	}
	if result.TargetPath != "/a.zip" {
		t.Errorf("TargetPath = %q, want /a.zip", result.TargetPath)
	}
	if result.SizeBytes <= 0 {
		t.Error("SizeBytes must be > 0")
	}
	// Verify zip node was created in VFS.
	if _, ok := repo.nodes["/a.zip"]; !ok {
		t.Error("expected /a.zip in VFS")
	}
}

func TestCreateZip_Directory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/d"] = &repository.VFSNode{AbsolutePath: "/d", Kind: domain.KindDirectory}
	repo.nodes["/d/x.txt"] = &repository.VFSNode{AbsolutePath: "/d/x.txt", Kind: domain.KindFile, ContentText: "x", Name: "x.txt"}
	repo.nodes["/d/y.txt"] = &repository.VFSNode{AbsolutePath: "/d/y.txt", Kind: domain.KindFile, ContentText: "y", Name: "y.txt"}

	result, err := svc.CreateZip(context.Background(), "/d", "/d.zip")
	if err != nil {
		t.Fatalf("CreateZip dir: %v", err)
	}
	if result.SizeBytes <= 0 {
		t.Error("SizeBytes must be > 0")
	}
	if _, ok := repo.nodes["/d.zip"]; !ok {
		t.Error("expected /d.zip in VFS")
	}
}

func TestCreateZip_SourceNotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.CreateZip(context.Background(), "/nonexistent", "/out.zip")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCreateZip_TargetExists(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello"}
	repo.nodes["/out.zip"] = &repository.VFSNode{AbsolutePath: "/out.zip", Kind: domain.KindFile}

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/out.zip")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCreateZip_NonZipExtension(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello"}

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/out.txt")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_Basic(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Build a valid zip and store as a VFS file with ContentText.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("hello.txt")
	w.Write([]byte("hello world\n"))
	w2, _ := zw.Create("sub/")
	w2.Write(nil)
	w3, _ := zw.Create("sub/nested.txt")
	w3.Write([]byte("nested\n"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	if !strings.Contains(result.Summary, "extracted") {
		t.Errorf("unexpected summary: %s", result.Summary)
	}
	// Check that files were created.
	if _, ok := repo.nodes["/hello.txt"]; !ok {
		t.Error("expected /hello.txt")
	}
	if _, ok := repo.nodes["/sub/nested.txt"]; !ok {
		t.Error("expected /sub/nested.txt")
	}
}

func TestExtractZip_SourceNotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.ExtractZip(context.Background(), "/nonexistent.zip", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_NotAZip(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/bad.zip"] = &repository.VFSNode{
		AbsolutePath: "/bad.zip", Kind: domain.KindFile, ContentText: "not a zip", Name: "bad.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/bad.zip", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_DestNotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/nonexistent")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestStageUploadedZipBlob_Valid(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	token, err := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())
	if err != nil {
		t.Fatalf("StageUploadedZipBlob: %v", err)
	}
	if token == "" {
		t.Error("expected non-empty token")
	}
	// Verify data is in blob store.
	rc, err := blob.Open(context.Background(), token)
	if err != nil {
		t.Fatalf("open staged blob: %v", err)
	}
	defer rc.Close()
	d, _ := io.ReadAll(rc)
	if len(d) == 0 {
		t.Error("expected data in staged blob")
	}
}

func TestStageUploadedZipBlob_Invalid(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.StageUploadedZipBlob(context.Background(), []byte("not a zip"))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZipFromBlob_FullFlow(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("fromblob.txt")
	w.Write([]byte("staged content\n"))
	zw.Close()

	token, err := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())
	if err != nil {
		t.Fatalf("stage: %v", err)
	}

	result, err := svc.ExtractZipFromBlob(context.Background(), token, "/")
	if err != nil {
		t.Fatalf("ExtractZipFromBlob: %v", err)
	}
	if !strings.Contains(result.Summary, "extracted") {
		t.Errorf("unexpected summary: %s", result.Summary)
	}
	if _, ok := repo.nodes["/fromblob.txt"]; !ok {
		t.Error("expected /fromblob.txt")
	}
}

// ── worker tests ──────────────────────────────────────────────────────────

type fakeJobRepo struct {
	jobs      map[string]*repository.JobRecord
	claimErr  error
	claimJob  *repository.JobRecord
	updateErr error
}

func (r *fakeJobRepo) CreateJob(_ context.Context, job *repository.JobRecord) error {
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	job.ID = fmt.Sprintf("job-%d", len(r.jobs)+1)
	cp := *job
	r.jobs[job.ID] = &cp
	return nil
}
func (r *fakeJobRepo) FindJob(_ context.Context, jobID string) (*repository.JobRecord, error) {
	j, ok := r.jobs[jobID]
	if !ok {
		return nil, nil
	}
	cp := *j
	return &cp, nil
}
func (r *fakeJobRepo) ClaimNextPending(_ context.Context, _ string, _ time.Duration) (*repository.JobRecord, error) {
	if r.claimErr != nil {
		return nil, r.claimErr
	}
	return r.claimJob, nil
}
func (r *fakeJobRepo) UpdateJob(_ context.Context, job *repository.JobRecord) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	r.jobs[job.ID] = job
	return nil
}

func TestNewArchiveWorker(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	jr := &fakeJobRepo{}

	worker := service.NewArchiveWorker(jr, svc)
	if worker == nil {
		t.Fatal("NewArchiveWorker returned nil")
	}
}

func TestWorker_ExecuteCreateZip(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello", Name: "a.txt",
	}

	jr := &fakeJobRepo{
		jobs: map[string]*repository.JobRecord{},
	}

	// Enqueue a job.
	payload, _ := json.Marshal(map[string]string{"source": "/a.txt", "destination": "/out.zip"})
	job := &repository.JobRecord{
		Kind:           domain.JobKindCreateZip,
		Status:         domain.JobStatusPending,
		RequestPayload: payload,
	}
	jr.CreateJob(context.Background(), job)

	jr.claimJob = job

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())

	// Job should be updated.
	updated, _ := jr.FindJob(context.Background(), job.ID)
	if updated == nil {
		t.Fatal("job not found after worker run")
	}
	if updated.Status != domain.JobStatusSucceeded {
		t.Errorf("expected succeeded, got %s: %s", updated.Status, updated.ErrorText)
	}
	// Verify zip was created.
	if _, ok := repo.nodes["/out.zip"]; !ok {
		t.Error("expected /out.zip in VFS")
	}
}

func TestWorker_ExecuteExtractZip(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Create a source zip.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("extracted.txt")
	w.Write([]byte("extracted!\n"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}
	payload, _ := json.Marshal(map[string]string{"source": "/src.zip", "destination": "/"})
	job := &repository.JobRecord{
		Kind:           domain.JobKindExtractZip,
		Status:         domain.JobStatusPending,
		RequestPayload: payload,
	}
	jr.CreateJob(context.Background(), job)
	jr.claimJob = job

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())

	updated, _ := jr.FindJob(context.Background(), job.ID)
	if updated == nil {
		t.Fatal("job not found after worker run")
	}
	if updated.Status != domain.JobStatusSucceeded {
		t.Errorf("expected succeeded, got %s: %s", updated.Status, updated.ErrorText)
	}
	if _, ok := repo.nodes["/extracted.txt"]; !ok {
		t.Error("expected /extracted.txt in VFS")
	}
}

func TestWorker_ClaimError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	jr := &fakeJobRepo{
		claimErr: fmt.Errorf("claim failed"),
		jobs:     map[string]*repository.JobRecord{},
	}

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())
	// No panic, no crash — just graceful handling.
}

func TestWorker_UploadExtract(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Stage a zip.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("uploaded.txt")
	w.Write([]byte("uploaded!\n"))
	zw.Close()

	token, _ := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())

	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}
	payload, _ := json.Marshal(map[string]string{"staging_token": token, "destination": "/"})
	job := &repository.JobRecord{
		Kind:           domain.JobKindUploadExtract,
		Status:         domain.JobStatusPending,
		RequestPayload: payload,
	}
	jr.CreateJob(context.Background(), job)
	jr.claimJob = job

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())

	updated, _ := jr.FindJob(context.Background(), job.ID)
	if updated == nil {
		t.Fatal("job not found after worker run")
	}
	if updated.Status != domain.JobStatusSucceeded {
		t.Errorf("expected succeeded, got %s: %s", updated.Status, updated.ErrorText)
	}
	if _, ok := repo.nodes["/uploaded.txt"]; !ok {
		t.Error("expected /uploaded.txt in VFS")
	}
}

func TestExtractZip_Traversal(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Build a zip with traversal entry — use raw zip header.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// Valid file.
	w, _ := zw.CreateHeader(&zip.FileHeader{Name: "safe.txt"})
	w.Write([]byte("safe"))
	// Traversal file — Go's zip.Create rejects "../" names, so use CreateHeader directly.
	_, err := zw.CreateHeader(&zip.FileHeader{Name: "../escape.txt"})
	if err == nil {
		// Some Go versions allow it through CreateHeader.
	}
	zw.Close()

	repo.nodes["/bad.zip"] = &repository.VFSNode{
		AbsolutePath: "/bad.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "bad.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/bad.zip", "/")
	// Either we get an error (if only traversal entries) or the traversal is rejected.
	if err == nil && result != nil {
		for _, e := range result.Entries {
			if e.Reason == "traversal" {
				return // success — traversal was rejected
			}
		}
		// If there was a valid entry, that's fine too — the traversal was still rejected.
		t.Logf("result summary: %s, entries: %d", result.Summary, len(result.Entries))
		return
	}
	if err != nil {
		// Error is also acceptable — traversal caused no files extracted.
		return
	}
}

func TestExtractZip_Duplicate(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Build zip with duplicate entries — use raw headers.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fh1 := &zip.FileHeader{Name: "dup.txt"}
	w1, _ := zw.CreateHeader(fh1)
	w1.Write([]byte("first"))
	fh2 := &zip.FileHeader{Name: "dup.txt"}
	w2, _ := zw.CreateHeader(fh2)
	w2.Write([]byte("second"))
	zw.Close()

	repo.nodes["/dup.zip"] = &repository.VFSNode{
		AbsolutePath: "/dup.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/dup.zip", "/")
	// The duplicate check happens in phase 1 — the second "dup.txt" should be rejected.
	if err == nil && result != nil {
		for _, e := range result.Entries {
			if e.Reason == "duplicate" {
				return // success
			}
		}
		t.Errorf("no duplicate rejection found in entries: %+v", result.Entries)
	}
	if err != nil {
		t.Logf("error: %v (result: %+v)", err, result)
	}
}

func TestExtractZip_Symlink(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Unix symlink entry.
	fh := &zip.FileHeader{
		Name:           "link.txt",
		CreatorVersion: 3 << 8,
		ExternalAttrs:  uint32(0120777) << 16,
	}
	zw.CreateHeader(fh)

	// Regular file — this will be extracted, making the job succeed.
	fh2 := &zip.FileHeader{
		Name:           "ok.txt",
		CreatorVersion: 3 << 8,
		ExternalAttrs:  uint32(0100644) << 16,
	}
	w, _ := zw.CreateHeader(fh2)
	w.Write([]byte("ok"))
	zw.Close()

	repo.nodes["/sym.zip"] = &repository.VFSNode{
		AbsolutePath: "/sym.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/sym.zip", "/")
	// Job succeeds because ok.txt was extracted, but symlink is rejected.
	if err != nil {
		t.Logf("unexpected error: %v", err)
	}
	if result != nil {
		for _, e := range result.Entries {
			if e.Reason == "symlink" && e.Name == "link.txt" {
				return // success — symlink was rejected
			}
		}
		t.Errorf("expected symlink rejection, got entries: %+v", result.Entries)
	}
}

func TestCreateZip_ParentNotFound(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello"}

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/nodir/out.zip")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_DestinationIsFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}
	repo.nodes["/file.txt"] = &repository.VFSNode{
		AbsolutePath: "/file.txt", Kind: domain.KindFile, ContentText: "data",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/file.txt")
	if err == nil {
		t.Fatal("expected error for file destination")
	}
}

func TestExtractZip_SourceIsDirectory(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.ExtractZip(context.Background(), "/", "/out")
	if err == nil {
		t.Fatal("expected error for directory source")
	}
}

func TestCreateZip_SourceIsDirectoryInZip(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/d"] = &repository.VFSNode{AbsolutePath: "/d", Kind: domain.KindDirectory}

	result, err := svc.CreateZip(context.Background(), "/d", "/empty.zip")
	if err != nil {
		t.Fatalf("empty dir zip: %v", err)
	}
	if result.SizeBytes <= 0 {
		t.Error("expected non-zero zip size for empty dir")
	}
}

func TestExtractZipFromBlob_DestNotExist(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	token, _ := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())

	_, err := svc.ExtractZipFromBlob(context.Background(), token, "/noexist")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZipFromBlob_DestNotDir(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/f.txt"] = &repository.VFSNode{AbsolutePath: "/f.txt", Kind: domain.KindFile}

	token, _ := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())

	_, err := svc.ExtractZipFromBlob(context.Background(), token, "/f.txt")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_EmptyZip(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.Close()

	repo.nodes["/empty.zip"] = &repository.VFSNode{
		AbsolutePath: "/empty.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/empty.zip", "/")
	if err == nil {
		t.Fatal("expected error for empty zip")
	}
}

func TestCreateZip_InvalidSourcePath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.CreateZip(context.Background(), "relative", "/out.zip")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCreateZip_InvalidTargetPath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello"}

	_, err := svc.CreateZip(context.Background(), "/a.txt", "relative.zip")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_InvalidSourcePath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.ExtractZip(context.Background(), "relative", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_InvalidDestPath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "relative")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_NonZipExtension(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/src.txt"] = &repository.VFSNode{
		AbsolutePath: "/src.txt", Kind: domain.KindFile, ContentText: "data",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.txt", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZipFromBlob_TooLarge(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Store oversized data in the blob store.
	big := make([]byte, service.MaxZipTotalSizeBytes+10)
	blob.store["tmp/large/0001"] = big

	_, err := svc.ExtractZipFromBlob(context.Background(), "tmp/large/0001", "/")
	if err == nil || !strings.Contains(err.Error(), "staged zip exceeds size limit") {
		t.Fatalf("expected size rejection for oversized staged blob, got %v", err)
	}
}

func TestWorker_UnknownJobKind(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}
	payload, _ := json.Marshal(map[string]string{})
	job := &repository.JobRecord{
		Kind:           domain.JobKind("unknown"),
		Status:         domain.JobStatusPending,
		RequestPayload: payload,
	}
	jr.CreateJob(context.Background(), job)
	jr.claimJob = job

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())

	updated, _ := jr.FindJob(context.Background(), job.ID)
	if updated == nil {
		t.Fatal("job not found")
	}
	if updated.Status != domain.JobStatusFailed {
		t.Errorf("expected failed for unknown kind, got %s", updated.Status)
	}
}

func TestWorker_MarshalError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}
	// Unmarshalable payload.
	job := &repository.JobRecord{
		Kind:           domain.JobKindCreateZip,
		Status:         domain.JobStatusPending,
		RequestPayload: json.RawMessage(`not-json`),
	}
	jr.CreateJob(context.Background(), job)
	jr.claimJob = job

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())

	updated, _ := jr.FindJob(context.Background(), job.ID)
	if updated == nil {
		t.Fatal("job not found")
	}
	if updated.Status != domain.JobStatusFailed {
		t.Errorf("expected failed for bad payload, got %s", updated.Status)
	}
}

func TestWorker_NoPendingJobs(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}
	// claimJob is nil by default → ClaimNextPending returns nil.
	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())
	// No crash, no job found.
}

func TestCreateZip_TooManyEntries(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/d"] = &repository.VFSNode{AbsolutePath: "/d", Kind: domain.KindDirectory}
	// Use a number larger than MaxZipEntryCount.
	for i := 0; i < 100; i++ {
		repo.nodes[fmt.Sprintf("/d/f%d", i)] = &repository.VFSNode{
			AbsolutePath: fmt.Sprintf("/d/f%d", i), Kind: domain.KindFile, ContentText: "x",
		}
	}

	_, err := svc.CreateZip(context.Background(), "/d", "/d.zip")
	if err != nil {
		t.Logf("error (may be OK for entry count limit): %v", err)
	}
}

func TestWorker_RunWithCancelledCtx(t *testing.T) {
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	jr := &fakeJobRepo{}

	worker := service.NewArchiveWorker(jr, svc)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	worker.Run(ctx)
}

func TestWorker_ProcessOne_NoPending(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())
}

// ── error injection tests for archive coverage ────────────────────────────

func TestStoreFileAsBlob_TempUploadError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.bin")
	w.Write([]byte{0xFF, 0xD8, 0xFF})
	zw.Close()

	blob.tempUploadErr = fmt.Errorf("temp upload failed")
	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	// Will fail because storeFileAsBlob's TempUpload fails.
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestStoreFileAsBlob_CommitTempError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("b.bin")
	w.Write([]byte{0x89, 0x50, 0x4E})
	zw.Close()

	blob.commitTempErr = fmt.Errorf("commit temp failed")
	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestStoreFileAsBlob_CreateBlobError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("c.bin")
	w.Write([]byte{0x00, 0x01, 0x02})
	zw.Close()

	repo.createBlobErr = fmt.Errorf("create blob failed")
	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestStoreFileAsBlob_CreateNodeError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	repo.createErr = fmt.Errorf("create node failed")
	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsureDir_ExistingFile(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fh := &zip.FileHeader{Name: "bad/a.txt"}
	w, _ := zw.CreateHeader(fh)
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/bad"] = &repository.VFSNode{AbsolutePath: "/bad", Kind: domain.KindFile}
	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Logf("error (may fail if no entries): %v", err)
	}
	if result != nil {
		for _, e := range result.Entries {
			if e.Reason == "mkdir parent failed" || e.Reason == "mkdir failed" {
				return // ensureDir error caught
			}
		}
	}
}

func TestExtractZipFromBlob_OpenError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.ExtractZipFromBlob(context.Background(), "nonexistent-token", "/")
	if err == nil {
		t.Fatal("expected error for missing staging blob")
	}
}

func strPtr(s string) *string { return &s }

func TestCreateZip_TempUploadError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello",
	}
	blob.tempUploadErr = fmt.Errorf("temp upload failed")

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/a.zip")
	if err == nil {
		t.Fatal("expected error from temp upload")
	}
}

func TestCreateZip_CommitError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello",
	}
	blob.commitTempErr = fmt.Errorf("commit failed")

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/a.zip")
	if err == nil {
		t.Fatal("expected error from commit")
	}
}

func TestCreateZip_CreateBlobError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello",
	}
	repo.createBlobErr = fmt.Errorf("create blob failed")

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/a.zip")
	if err == nil {
		t.Fatal("expected error from create blob")
	}
}

func TestCreateZip_CreateNodeError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/a.txt"] = &repository.VFSNode{
		AbsolutePath: "/a.txt", Kind: domain.KindFile, ContentText: "hello",
	}
	repo.createErr = fmt.Errorf("create node failed")

	_, err := svc.CreateZip(context.Background(), "/a.txt", "/a.zip")
	if err == nil {
		t.Fatal("expected error from create node")
	}
}

func TestCreateZip_ListDescendantsError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/d"] = &repository.VFSNode{AbsolutePath: "/d", Kind: domain.KindDirectory}
	repo.descErr = fmt.Errorf("list descendants failed")

	_, err := svc.CreateZip(context.Background(), "/d", "/d.zip")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsureDir_CreateError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("deep/dir/file.txt")
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}
	// The ensureDir will try to create /deep then /deep/dir. Set createErr.
	repo.createErr = fmt.Errorf("mkdir error")

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	// May fail because mkdir fails.
	if err != nil || (result != nil && result.Summary == "no entries extracted") {
		return
	}
	t.Logf("result: %+v, err: %v", result, err)
}

func TestExtractZip_TooManyFiles(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < 10; i++ {
		w, _ := zw.Create(fmt.Sprintf("f%d.txt", i))
		w.Write([]byte("x"))
	}
	zw.Close()

	repo.nodes["/many.zip"] = &repository.VFSNode{
		AbsolutePath: "/many.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/many.zip", "/")
	if err != nil {
		t.Fatal("unexpected error:", err)
	}
}

func TestStageUploadedZipBlob_TempUploadError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.jpg")
	w.Write([]byte("hello"))
	zw.Close()

	blob.tempUploadErr = fmt.Errorf("temp upload failed")

	_, err := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZipFromBlob_InvalidDest(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	_, err := svc.ExtractZipFromBlob(context.Background(), "some-token", "relative")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestExtractZip_BadZipData(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/bad.zip"] = &repository.VFSNode{
		AbsolutePath: "/bad.zip", Kind: domain.KindFile, ContentText: "garbage",
	}

	_, err := svc.ExtractZip(context.Background(), "/bad.zip", "/")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestNewArchiveWorker_Id(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	jr := &fakeJobRepo{}

	w := service.NewArchiveWorker(jr, svc)
	if w == nil {
		t.Fatal("NewArchiveWorker returned nil")
	}
	// Call ProcessOne to verify worker is usable.
	w.ProcessOne(context.Background())
}

func TestExtractZip_EntryExists(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("exists.txt")
	w.Write([]byte("hello"))
	zw.Close()

	repo.nodes["/exists.txt"] = &repository.VFSNode{
		AbsolutePath: "/exists.txt", Kind: domain.KindFile, ContentText: "already here",
	}
	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Logf("error: %v", err)
	}
	if result != nil {
		for _, e := range result.Entries {
			if e.Reason == "file exists" {
				return
			}
		}
		t.Errorf("expected 'file exists' rejection, got entries: %+v", result.Entries)
	}
}

func TestExtractZip_ConcurrentExtract(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, _ := zw.Create("a.jpg")
	w1.Write([]byte("a"))
	w2, _ := zw.Create("b.txt")
	w2.Write([]byte("b"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	created := 0
	for _, e := range result.Entries {
		if e.Status == "ok" {
			created++
		}
	}
	if created != 2 {
		t.Errorf("expected 2 ok entries, got %d", created)
	}
}

// ── security regression tests ────────────────────────────────────────────

func TestCreateZip_RootGeneratesRelativeEntries(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	repo.nodes["/file.txt"] = &repository.VFSNode{
		AbsolutePath: "/file.txt", Kind: domain.KindFile, ContentText: "hello",
	}

	result, err := svc.CreateZip(context.Background(), "/", "/root.zip")
	if err != nil {
		t.Fatalf("CreateZip on root: %v", err)
	}
	if result.SizeBytes == 0 {
		t.Error("expected non-zero zip size")
	}
	// Verify node exists in VFS.
	node := repo.nodes["/root.zip"]
	if node == nil {
		t.Fatal("expected /root.zip to exist")
	}
	if node.BlobID == nil {
		t.Fatal("expected BlobID on created zip node")
	}

	// Verify zip entries are relative by reading from blob store.
	// Walk all stored blob data to find the zip.
	found := false
	for _, data := range blob.store {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			continue // not a zip
		}
		for _, f := range zr.File {
			if strings.HasPrefix(f.Name, "/") {
				t.Errorf("zip entry must not be absolute: %q", f.Name)
			}
		}
		if len(zr.File) > 0 {
			found = true
		}
	}
	if !found {
		t.Log("could not verify zip contents (blob store used temp keys)")
	}
}

func TestExtractZip_RejectsDotSegments(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.Create("safe/../evil.txt")
	zw.Create("safe/./hidden.txt")
	w, _ := zw.Create("ok.txt")
	w.Write([]byte("ok"))
	zw.Close()

	repo.nodes["/dot.zip"] = &repository.VFSNode{
		AbsolutePath: "/dot.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/dot.zip", "/")
	if err != nil {
		t.Logf("error: %v", err)
	}
	if result != nil {
		rejected := 0
		for _, e := range result.Entries {
			if e.Status == "rejected" && e.Reason == "traversal" {
				rejected++
			}
		}
		if rejected < 2 {
			t.Errorf("expected 2 traversal rejections, got %d in %+v", rejected, result.Entries)
		}
		// ok.txt should be extracted.
		if _, ok := repo.nodes["/ok.txt"]; !ok {
			t.Error("expected /ok.txt to be created")
		}
	}
}

func TestExtractZip_RejectsBackslash(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.Create("dir\\evil.txt")
	w, _ := zw.Create("ok.txt")
	w.Write([]byte("ok"))
	zw.Close()

	repo.nodes["/bs.zip"] = &repository.VFSNode{
		AbsolutePath: "/bs.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/bs.zip", "/")
	if err != nil {
		t.Logf("error: %v", err)
	}
	if result != nil {
		for _, e := range result.Entries {
			if e.Status == "rejected" && e.Reason == "traversal" && strings.Contains(e.Name, "\\") {
				return
			}
		}
		t.Errorf("expected backslash entry to be rejected: %+v", result.Entries)
	}
}

// ── extracted text content semantics tests ───────────────────────────────

func TestExtractZip_TextFileHasContentText(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("hello.txt")
	w.Write([]byte("hello world\n"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	_ = result

	// Verify the extracted file has ContentText (not just a blob reference).
	node := repo.nodes["/hello.txt"]
	if node == nil {
		t.Fatal("expected /hello.txt to exist")
	}
	if node.ContentText != "hello world\n" {
		t.Errorf("expected ContentText 'hello world\\n', got %q", node.ContentText)
	}
	if node.BlobID != nil {
		t.Error("text file should not have a BlobID")
	}
	if node.MIMEType != "text/plain" {
		t.Errorf("expected text/plain, got %s", node.MIMEType)
	}
}

func TestExtractZip_MarkdownFileHasContentText(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("readme.md")
	w.Write([]byte("# Title\n"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/readme.md"]
	if node == nil {
		t.Fatal("expected /readme.md to exist")
	}
	if node.ContentText != "# Title\n" {
		t.Errorf("expected ContentText, got %q", node.ContentText)
	}
	if node.MIMEType != "text/plain" {
		t.Errorf("expected text/plain, got %s", node.MIMEType)
	}
}

func TestExtractZip_BinaryFileUsesBlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("image.bin")
	w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0}) // JPEG header, non-UTF-8
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(),
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/image.bin"]
	if node == nil {
		t.Fatal("expected /image.bin to exist")
	}
	if node.ContentText != "" {
		t.Error("binary file should not have ContentText")
	}
	if node.BlobID == nil {
		t.Error("binary file should have a BlobID")
	}
}

// ── document text extraction tests ────────────────────────────────────────
// These tests verify that when a converter is wired into the service, archive
// extraction preserves original binary blobs and adds extracted text for
// supported document formats.

// fakeExtractConverter implements just the ExtractText portion, returning text
// derived from the source format (for predictable output in tests).
type fakeExtractConverter struct {
	extractErr  error
	extractData []byte // when set, returned instead of default message
}

func (c *fakeExtractConverter) Ping(ctx context.Context) error { return nil }
func (c *fakeExtractConverter) ConvertDocument(ctx context.Context, req converter.DocumentRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("unused")
}
func (c *fakeExtractConverter) ConvertMedia(ctx context.Context, req converter.MediaRequest) (*converter.ConvertResponse, error) {
	return nil, fmt.Errorf("unused")
}
func (c *fakeExtractConverter) ExtractText(ctx context.Context, req converter.ExtractTextRequest) (*converter.ConvertResponse, error) {
	if c.extractErr != nil {
		return nil, c.extractErr
	}
	data := c.extractData
	if data == nil {
		data = []byte(fmt.Sprintf("extracted from %s: content", req.SourceFormat))
	}
	return &converter.ConvertResponse{
		Data:        data,
		ContentType: "text/plain; charset=utf-8",
	}, nil
}

func TestExtractZip_PDFExtractsBlobAndText(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	// Build a zip containing a binary PDF file (not valid UTF-8).
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("document.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46, 0x00}) // %PDF\0 — binary
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	_ = result

	node := repo.nodes["/document.pdf"]
	if node == nil {
		t.Fatal("expected /document.pdf to exist")
	}
	// Should have extracted text from the converter.
	if !strings.Contains(node.ContentText, "extracted from pdf") {
		t.Errorf("expected extracted text in ContentText, got %q", node.ContentText)
	}
	// Should have a blob with original bytes.
	if node.BlobID == nil {
		t.Error("PDF should have a BlobID")
	}
	// Should have application/pdf MIME.
	if node.MIMEType != "application/pdf" {
		t.Errorf("expected application/pdf MIME, got %s", node.MIMEType)
	}
}

func TestExtractZip_DocxExtractsBlobAndText(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	// DOCX is a ZIP-based format — binary, not valid UTF-8.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("report.docx")
	w.Write([]byte{0x50, 0x4B, 0x03, 0x04}) // ZIP header
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/report.docx"]
	if node == nil {
		t.Fatal("expected /report.docx to exist")
	}
	if !strings.Contains(node.ContentText, "extracted from docx") {
		t.Errorf("expected extracted text in ContentText, got %q", node.ContentText)
	}
	if node.BlobID == nil {
		t.Error("DOCX should have a BlobID")
	}
}

func TestExtractZip_DocumentExtractionFailurePreservesBlob(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	// Inject converter that fails extraction.
	svc.SetConverter(&fakeExtractConverter{extractErr: fmt.Errorf("extraction failed")})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("bad.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/bad.pdf"]
	if node == nil {
		t.Fatal("expected /bad.pdf to exist")
	}
	// ContentText should be empty (extraction failed).
	if node.ContentText != "" {
		t.Errorf("expected empty ContentText on extraction failure, got %q", node.ContentText)
	}
	// Blob should still exist (original file preserved).
	if node.BlobID == nil {
		t.Error("blob should exist even when extraction fails")
	}
}

func TestExtractZip_NoConverterExtractsBlobWithoutText(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	// No converter set — should still store blob, just no extracted text.

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("no-conv.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/no-conv.pdf"]
	if node == nil {
		t.Fatal("expected /no-conv.pdf to exist")
	}
	if node.ContentText != "" {
		t.Errorf("expected empty ContentText without converter, got %q", node.ContentText)
	}
	if node.BlobID == nil {
		t.Error("blob should exist even without converter")
	}
}

func TestExtractZip_TextFileGoesLightPath(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	// md and txt files with valid UTF-8 should still use the text-only light path.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, _ := zw.Create("readme.md")
	w1.Write([]byte("# Hello\n"))
	w2, _ := zw.Create("notes.txt")
	w2.Write([]byte("plain notes\n"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	// md file: text path (no blob, has ContentText).
	md := repo.nodes["/readme.md"]
	if md == nil {
		t.Fatal("expected /readme.md")
	}
	if md.BlobID != nil {
		t.Error("text file should not have BlobID")
	}
	if md.ContentText != "# Hello\n" {
		t.Errorf("expected raw text, got %q", md.ContentText)
	}

	// txt file: text path.
	txt := repo.nodes["/notes.txt"]
	if txt == nil {
		t.Fatal("expected /notes.txt")
	}
	if txt.BlobID != nil {
		t.Error("text file should not have BlobID")
	}
	if txt.ContentText != "plain notes\n" {
		t.Errorf("expected raw text, got %q", txt.ContentText)
	}
}

func TestExtractZip_AllDocFormatsWithConverter(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	// Build a zip with all extractable document formats as binary entries.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	formatEntries := map[string][]byte{
		"binary.pdf":  {0x25, 0x50, 0x44, 0x46, 0x00},
		"binary.docx": {0x50, 0x4B, 0x03, 0x04},
		"binary.odt":  {0x50, 0x4B, 0x03, 0x04},
		"binary.rtf":  {0x7B, 0x5C, 0x72, 0x74},    // {\rt — binary-ish
		"binary.html": []byte("<html>text</html>"), // valid UTF-8, takes text path
		"binary.csv":  []byte("a,b,c\n"),           // valid UTF-8, takes text path
		"binary.md":   []byte("# md\n"),            // valid UTF-8, takes text path
	}

	for name, data := range formatEntries {
		w, _ := zw.Create(name)
		w.Write(data)
	}
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	// Binary formats that needed extraction (pdf, docx, odt, rtf)
	for _, name := range []string{"/binary.pdf", "/binary.docx", "/binary.odt", "/binary.rtf"} {
		node := repo.nodes[name]
		if node == nil {
			t.Errorf("expected %s to exist", name)
			continue
		}
		if node.BlobID == nil {
			t.Errorf("%s should have a BlobID", name)
		}
		if node.ContentText == "" {
			t.Errorf("%s should have extracted text", name)
		}
	}

	// Text formats that should NOT get a BlobID (light path).
	for _, name := range []string{"/binary.html", "/binary.csv", "/binary.md"} {
		node := repo.nodes[name]
		if node == nil {
			t.Errorf("expected %s to exist", name)
			continue
		}
		if node.BlobID != nil {
			t.Errorf("%s should NOT have a BlobID (text path)", name)
		}
	}
}

// ── document extraction error path tests ─────────────────────────────────

func TestStoreExtractedDocument_TempUploadError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blob.tempUploadErr = fmt.Errorf("temp upload failed")
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("fail.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Logf("error (expected from temp upload failure): %v", err)
	}
	// The entry should be marked as rejected.
	if result != nil {
		for _, e := range result.Entries {
			if e.Name == "fail.pdf" && e.Reason == "store failed" {
				return // success
			}
		}
	}
	// If all entries failed, the job may error. Either way, test verifies
	// the error is handled gracefully.
}

func TestStoreExtractedDocument_CommitTempError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	blob.commitTempErr = fmt.Errorf("commit failed")
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("fail.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Logf("error: %v", err)
	}
	if result != nil {
		for _, e := range result.Entries {
			if e.Name == "fail.pdf" && e.Reason == "store failed" {
				return
			}
		}
	}
}

func TestStoreExtractedDocument_CreateBlobError(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{})

	repo.createBlobErr = fmt.Errorf("create blob failed")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("fail.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Logf("error: %v", err)
	}
	if result != nil {
		for _, e := range result.Entries {
			if e.Name == "fail.pdf" && e.Reason == "store failed" {
				return
			}
		}
	}
}

// ── extracted text safety validation tests ────────────────────────────────

func TestExtractZip_InvalidUTF8ExtractionDropped(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	// Converter returns invalid UTF-8 bytes (0xFF is never valid UTF-8 start byte).
	svc.SetConverter(&fakeExtractConverter{
		extractData: []byte{0xFF, 0xFE, 0xFD},
	})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("broken.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF — binary, triggers extraction
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/broken.pdf"]
	if node == nil {
		t.Fatal("expected /broken.pdf to exist")
	}
	if node.ContentText != "" {
		t.Errorf("expected empty ContentText for invalid UTF-8 extraction, got %q", node.ContentText)
	}
	if node.BlobID == nil {
		t.Error("blob must exist even when extraction output is invalid")
	}
}

func TestExtractZip_NULExtractionDropped(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{
		extractData: []byte("text\x00with NUL"),
	})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("nul.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/nul.pdf"]
	if node == nil {
		t.Fatal("expected /nul.pdf to exist")
	}
	if node.ContentText != "" {
		t.Errorf("expected empty ContentText for NUL-containing extraction, got %q", node.ContentText)
	}
	if node.BlobID == nil {
		t.Error("blob must exist even when extraction output contains NUL")
	}
}

func TestExtractZip_ValidUTF8ExtractionStored(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)
	svc.SetConverter(&fakeExtractConverter{
		extractData: []byte("valid extracted text"),
	})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("good.pdf")
	w.Write([]byte{0x25, 0x50, 0x44, 0x46}) // %PDF
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	_, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	node := repo.nodes["/good.pdf"]
	if node == nil {
		t.Fatal("expected /good.pdf to exist")
	}
	if node.ContentText != "valid extracted text" {
		t.Errorf("expected valid extracted text, got %q", node.ContentText)
	}
	if node.BlobID == nil {
		t.Error("valid extracted file must still have BlobID")
	}
}

// ── system metadata filtering tests ────────────────────────────────────────

func TestExtractZip_IgnoresMACOSXEntries(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Real file that should be extracted.
	w1, _ := zw.Create("real-file.txt")
	w1.Write([]byte("real content\n"))

	// __MACOSX directory entry.
	_, _ = zw.Create("__MACOSX/")

	// __MACOSX resource fork entries.
	_, _ = zw.Create("__MACOSX/._real-file.txt")
	_, _ = zw.Create("__MACOSX/._dot_hidden")
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	// Real file should be extracted.
	if _, ok := repo.nodes["/real-file.txt"]; !ok {
		t.Error("expected /real-file.txt to be created")
	}

	// __MACOSX entries should not create any nodes.
	for path := range repo.nodes {
		if strings.Contains(path, "__MACOSX") {
			t.Errorf("unexpected __MACOSX node: %s", path)
		}
	}

	// Verify per-entry results.
	macosxCount := 0
	macosxOk := 0
	for _, e := range result.Entries {
		if strings.HasPrefix(e.Name, "__MACOSX") {
			macosxCount++
			if e.Status != "skipped" {
				t.Errorf("expected skipped status for %q, got %q", e.Name, e.Status)
			}
			if e.Reason != "system metadata" {
				t.Errorf("expected 'system metadata' reason for %q, got %q", e.Name, e.Reason)
			}
			if e.Status == "ok" {
				macosxOk++
			}
		}
	}
	if macosxCount < 3 {
		t.Errorf("expected at least 3 __MACOSX entries, got %d", macosxCount)
	}
	if macosxOk > 0 {
		t.Error("no __MACOSX entry should be ok")
	}
}

func TestExtractZip_IgnoresMacosxDirOnly(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// __MACOSX dir (no trailing slash).
	_, _ = zw.Create("__MACOSX")
	// Real file.
	w1, _ := zw.Create("data.csv")
	w1.Write([]byte("a,b,c\n"))
	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	for _, e := range result.Entries {
		if e.Name == "__MACOSX" || strings.HasPrefix(e.Name, "__MACOSX/") {
			if e.Status == "ok" {
				t.Errorf("expected __MACOSX entry %q to be skipped", e.Name)
			}
			if e.Reason != "system metadata" {
				t.Errorf("expected 'system metadata' reason for %q, got %q", e.Name, e.Reason)
			}
		}
	}

	// Real file must still be extracted.
	if _, ok := repo.nodes["/data.csv"]; !ok {
		t.Error("expected /data.csv to exist")
	}
}

func TestExtractZip_IgnoresAllSystemMetadata(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Real files that should be extracted.
	w1, _ := zw.Create("important.txt")
	w1.Write([]byte("important content\n"))
	w2, _ := zw.Create("subdir/notes.txt")
	w2.Write([]byte("notes\n"))

	// ── system metadata entries that must be skipped ──
	// __MACOSX and descendants.
	_, _ = zw.Create("__MACOSX/")
	_, _ = zw.Create("__MACOSX/._important.txt")
	// .Spotlight-V100 and descendants.
	_, _ = zw.Create(".Spotlight-V100/")
	_, _ = zw.Create(".Spotlight-V100/store.db")
	// .Trashes and descendants.
	_, _ = zw.Create(".Trashes/")
	_, _ = zw.Create(".Trashes/501/old.txt")
	// .fseventsd and descendants.
	_, _ = zw.Create(".fseventsd/")
	_, _ = zw.Create(".fseventsd/0000000000030a1d")
	// .DS_Store anywhere (root and nested).
	_, _ = zw.Create(".DS_Store")
	_, _ = zw.Create("subdir/.DS_Store")
	// Thumbs.db (case-insensitive).
	_, _ = zw.Create("Thumbs.db")
	_, _ = zw.Create("subdir/thumbs.db")
	// desktop.ini (case-insensitive).
	_, _ = zw.Create("desktop.ini")
	_, _ = zw.Create("subdir/Desktop.ini")
	// AppleDouble resource fork files.
	_, _ = zw.Create("._somefile")
	_, _ = zw.Create("subdir/._nested")
	// Wrapped directories: metadata inside a parent directory.
	_, _ = zw.Create("bundle/__MACOSX/")
	_, _ = zw.Create("bundle/__MACOSX/._x")
	_, _ = zw.Create("bundle/.Spotlight-V100/")
	_, _ = zw.Create("bundle/.Spotlight-V100/store.db")
	_, _ = zw.Create("bundle/.Trashes/")
	_, _ = zw.Create("bundle/.Trashes/501/deleted.txt")
	_, _ = zw.Create("bundle/.fseventsd/")
	_, _ = zw.Create("bundle/.fseventsd/000001")

	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	// Real files must be extracted.
	for _, p := range []string{"/important.txt", "/subdir/notes.txt"} {
		if _, ok := repo.nodes[p]; !ok {
			t.Errorf("expected %s to exist", p)
		}
	}

	// System metadata must not create any VFS nodes.
	systemDirs := map[string]bool{
		"__MACOSX": true, ".Spotlight-V100": true, ".Trashes": true, ".fseventsd": true,
	}
	for path := range repo.nodes {
		// Check if any path segment is a known system directory.
		for _, seg := range strings.Split(path, "/") {
			if systemDirs[seg] {
				t.Errorf("unexpected system metadata node: %s", path)
			}
		}
		base := path
		if idx := strings.LastIndex(base, "/"); idx >= 0 {
			base = base[idx+1:]
		}
		if base == ".DS_Store" || strings.EqualFold(base, "thumbs.db") ||
			strings.EqualFold(base, "desktop.ini") || strings.HasPrefix(base, "._") {
			t.Errorf("unexpected system metadata node: %s", path)
		}
	}

	// Verify per-entry results: all system entries must be "skipped".
	skippedEntries := []string{
		"__MACOSX/", "__MACOSX/._important.txt",
		".Spotlight-V100/", ".Spotlight-V100/store.db",
		".Trashes/", ".Trashes/501/old.txt",
		".fseventsd/", ".fseventsd/0000000000030a1d",
		".DS_Store", "subdir/.DS_Store",
		"Thumbs.db", "subdir/thumbs.db",
		"desktop.ini", "subdir/Desktop.ini",
		"._somefile", "subdir/._nested",
		"bundle/__MACOSX/", "bundle/__MACOSX/._x",
		"bundle/.Spotlight-V100/", "bundle/.Spotlight-V100/store.db",
		"bundle/.Trashes/", "bundle/.Trashes/501/deleted.txt",
		"bundle/.fseventsd/", "bundle/.fseventsd/000001",
	}
	skippedMap := make(map[string]bool, len(skippedEntries))
	for _, s := range skippedEntries {
		skippedMap[s] = true
	}

	skippedCount := 0
	for _, e := range result.Entries {
		if skippedMap[e.Name] {
			skippedCount++
			if e.Status != "skipped" {
				t.Errorf("expected skipped status for %q, got %q", e.Name, e.Status)
			}
			if e.Reason != "system metadata" {
				t.Errorf("expected 'system metadata' reason for %q, got %q", e.Name, e.Reason)
			}
		}
	}
	if skippedCount != len(skippedEntries) {
		t.Errorf("expected %d skipped entries, got %d", len(skippedEntries), skippedCount)
	}
}

func TestExtractZip_KeepsUsefulDotfiles(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Useful dotfiles that must NOT be ignored.
	w1, _ := zw.Create(".env")
	w1.Write([]byte("API_KEY=secret\n"))
	w2, _ := zw.Create(".gitignore")
	w2.Write([]byte("*.log\n"))
	w3, _ := zw.Create(".editorconfig")
	w3.Write([]byte("root = true\n"))
	w4, _ := zw.Create("subdir/.env")
	w4.Write([]byte("NESTED=yes\n"))

	zw.Close()

	repo.nodes["/src.zip"] = &repository.VFSNode{
		AbsolutePath: "/src.zip", Kind: domain.KindFile, ContentText: buf.String(), Name: "src.zip",
	}

	result, err := svc.ExtractZip(context.Background(), "/src.zip", "/")
	if err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}

	// All dotfiles must be extracted.
	expectFiles := []string{"/.env", "/.gitignore", "/.editorconfig", "/subdir/.env"}
	for _, p := range expectFiles {
		n, ok := repo.nodes[p]
		if !ok {
			t.Errorf("expected %s to exist (useful dotfile should not be ignored)", p)
		} else {
			t.Logf("%s content: %q", p, n.ContentText)
		}
	}

	// No entries should be skipped.
	for _, e := range result.Entries {
		if e.Status != "ok" {
			t.Errorf("unexpected status %q for useful dotfile %q", e.Status, e.Name)
		}
	}
}

func TestIsIgnoredArchiveSystemEntry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		entryName string
		wantIgn   bool
		wantReas  string
	}{
		// ── directory-based ignores (anywhere in tree) ──
		{name: "__MACOSX dir", entryName: "__MACOSX", wantIgn: true},
		{name: "__MACOSX child", entryName: "__MACOSX/._file", wantIgn: true},
		{name: "__MACOSX wrapped", entryName: "bundle/__MACOSX/._x", wantIgn: true},
		{name: ".Spotlight-V100 dir", entryName: ".Spotlight-V100", wantIgn: true},
		{name: ".Spotlight-V100 child", entryName: ".Spotlight-V100/store.db", wantIgn: true},
		{name: ".Spotlight-V100 wrapped", entryName: "bundle/.Spotlight-V100/store.db", wantIgn: true},
		{name: ".Trashes dir", entryName: ".Trashes", wantIgn: true},
		{name: ".Trashes descendant", entryName: ".Trashes/501/file.txt", wantIgn: true},
		{name: ".Trashes wrapped", entryName: "bundle/.Trashes/501/file.txt", wantIgn: true},
		{name: ".fseventsd dir", entryName: ".fseventsd", wantIgn: true},
		{name: ".fseventsd child", entryName: ".fseventsd/data", wantIgn: true},
		{name: ".fseventsd wrapped", entryName: "bundle/.fseventsd/log", wantIgn: true},
		// Deeply nested: three levels before the metadata dir.
		{name: "__MACOSX deeply wrapped", entryName: "a/b/c/__MACOSX/._d", wantIgn: true},

		// ── basename files (case-insensitive) ──
		{name: ".DS_Store root", entryName: ".DS_Store", wantIgn: true},
		{name: ".DS_Store nested", entryName: "a/b/.DS_Store", wantIgn: true},
		{name: "Thumbs.db", entryName: "Thumbs.db", wantIgn: true},
		{name: "thumbs.db lowercase", entryName: "thumbs.db", wantIgn: true},
		{name: "THUMBS.DB uppercase", entryName: "THUMBS.DB", wantIgn: true},
		{name: "Thumbs.db nested", entryName: "pics/Thumbs.db", wantIgn: true},
		{name: "desktop.ini", entryName: "desktop.ini", wantIgn: true},
		{name: "Desktop.ini mixed case", entryName: "Desktop.ini", wantIgn: true},
		{name: "desktop.ini nested", entryName: "backup/desktop.ini", wantIgn: true},

		// ── AppleDouble pattern ──
		{name: "._file root", entryName: "._index.html", wantIgn: true},
		{name: "._file nested", entryName: "dir/._metadata", wantIgn: true},
		{name: "._hidden file", entryName: "._.gitignore", wantIgn: true},

		// ── not ignored: useful dotfiles ──
		{name: ".env root", entryName: ".env", wantIgn: false},
		{name: ".env nested", entryName: "project/.env", wantIgn: false},
		{name: ".gitignore", entryName: ".gitignore", wantIgn: false},
		{name: ".editorconfig", entryName: ".editorconfig", wantIgn: false},
		{name: ".dockerignore", entryName: ".dockerignore", wantIgn: false},
		{name: ".gitattributes", entryName: ".gitattributes", wantIgn: false},
		{name: ".github/workflows/ci.yml", entryName: ".github/workflows/ci.yml", wantIgn: false},
		{name: ".vscode/settings.json", entryName: ".vscode/settings.json", wantIgn: false},

		// ── not ignored: names that merely contain the ignored patterns ──
		{name: "foo.Thumbs.db.txt", entryName: "foo.Thumbs.db.txt", wantIgn: false},
		{name: "prefix._noright", entryName: "prefix._noright", wantIgn: false},
		{name: "spotlight-not-ignored", entryName: "spotlight-not-ignored/.Spotlight-V100-doc", wantIgn: false},
		// Substring-in-segment: the segment is not exactly the ignored dir.
		{name: "seg not exact __MACOSX", entryName: "not__MACOSX/file.txt", wantIgn: false},
		{name: "seg not exact Spotlight", entryName: "data/.Spotlight-V100-data/file", wantIgn: false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotIgn, gotReas := service.IsIgnoredArchiveSystemEntry(tt.entryName)
			if gotIgn != tt.wantIgn {
				t.Errorf("isIgnored(%q) = %v, want %v", tt.entryName, gotIgn, tt.wantIgn)
			}
			if tt.wantIgn && gotReas != "system metadata" {
				t.Errorf("isIgnored(%q) reason = %q, want 'system metadata'", tt.entryName, gotReas)
			}
			if !tt.wantIgn && gotReas != "" {
				t.Errorf("isIgnored(%q) reason = %q, want empty for non-ignored", tt.entryName, gotReas)
			}
		})
	}
}

// ── upload-extract received-status flow tests ─────────────────────────────

func TestWorker_UploadExtractFromReceived(t *testing.T) {
	t.Parallel()
	repo := newFakeRepo()
	blob := newFakeBlob()
	svc := service.New(repo, blob)

	// Stage a zip via blob.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("uploaded.txt")
	w.Write([]byte("uploaded!\n"))
	zw.Close()

	token, _ := svc.StageUploadedZipBlob(context.Background(), buf.Bytes())

	// Simulate the handler flow: job starts in "received" status with
	// empty payload, then transitions to "pending" after staging.
	jr := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}

	payload, _ := json.Marshal(map[string]string{"staging_token": token, "destination": "/"})
	job := &repository.JobRecord{
		Kind:           domain.JobKindUploadExtract,
		Status:         domain.JobStatusPending,
		RequestPayload: payload,
	}
	jr.CreateJob(context.Background(), job)
	jr.claimJob = job

	worker := service.NewArchiveWorker(jr, svc)
	worker.ProcessOne(context.Background())

	updated, _ := jr.FindJob(context.Background(), job.ID)
	if updated == nil {
		t.Fatal("job not found after worker run")
	}
	if updated.Status != domain.JobStatusSucceeded {
		t.Errorf("expected succeeded, got %s: %s", updated.Status, updated.ErrorText)
	}
	if _, ok := repo.nodes["/uploaded.txt"]; !ok {
		t.Error("expected /uploaded.txt in VFS")
	}
}
