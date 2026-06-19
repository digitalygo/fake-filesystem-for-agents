package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestNewArchiveWorker_EmptyHostname(t *testing.T) {
	origHostname := osHostname
	defer func() { osHostname = origHostname }()
	osHostname = func() (string, error) { return "", nil }

	w := NewArchiveWorker(nil, nil)
	if w == nil {
		t.Fatal("expected non-nil worker")
	}
	if w.workerID != "unknown-"+fmt.Sprint(w.workerID[8:]) {
		// Just verify it starts with "unknown-"
		if len(w.workerID) < 8 || w.workerID[:8] != "unknown-" {
			t.Errorf("expected workerID to start with 'unknown-', got %q", w.workerID)
		}
	}
}
type fakeJobRepoInternal struct {
	jobs      map[string]*repository.JobRecord
	claimJob  *repository.JobRecord
	claimErr  error
	updateErr error
}

func (r *fakeJobRepoInternal) CreateJob(_ context.Context, job *repository.JobRecord) error {
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	job.ID = "test-job"
	r.jobs[job.ID] = job
	return nil
}
func (r *fakeJobRepoInternal) FindJob(_ context.Context, jobID string) (*repository.JobRecord, error) {
	j, ok := r.jobs[jobID]
	if !ok {
		return nil, nil
	}
	return j, nil
}
func (r *fakeJobRepoInternal) ClaimNextPending(_ context.Context, _ string, _ time.Duration) (*repository.JobRecord, error) {
	if r.claimErr != nil {
		return nil, r.claimErr
	}
	return r.claimJob, nil
}
func (r *fakeJobRepoInternal) UpdateJob(_ context.Context, job *repository.JobRecord) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	r.jobs[job.ID] = job
	return nil
}

func TestArchiveWorker_ProcessOne_NilClaim(t *testing.T) {
	t.Parallel()
	jr := &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}}
	w := &ArchiveWorker{workerID: "test", jobRepo: jr, poll: 1, claimTTL: 300}
	w.processOne(context.Background())
	// Should not crash.
}

func TestArchiveWorker_ProcessOne_ClaimError(t *testing.T) {
	t.Parallel()
	jr := &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}, claimErr: fmt.Errorf("claim error")}
	w := &ArchiveWorker{workerID: "test", jobRepo: jr, poll: 1, claimTTL: 300}
	w.processOne(context.Background())
	// Should not crash.
}

func TestArchiveWorker_Execute_CreateZip_BadPayload(t *testing.T) {
	t.Parallel()
	jr := &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}}
	jr.CreateJob(context.Background(), &repository.JobRecord{
		Kind: domain.JobKindCreateZip, RequestPayload: json.RawMessage(`bad`),
	})
	jr.claimJob = jr.jobs["test-job"]

	w := &ArchiveWorker{workerID: "test", jobRepo: jr, poll: 1, claimTTL: 300}
	w.processOne(context.Background())

	updated := jr.jobs["test-job"]
	if updated.Status != domain.JobStatusFailed {
		t.Errorf("expected failed, got %s", updated.Status)
	}
}

func TestArchiveWorker_Execute_UploadExtract_BadPayload(t *testing.T) {
	t.Parallel()
	jr := &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}}
	jr.CreateJob(context.Background(), &repository.JobRecord{
		Kind: domain.JobKindUploadExtract, RequestPayload: json.RawMessage(`bad`),
	})
	jr.claimJob = jr.jobs["test-job"]

	w := &ArchiveWorker{workerID: "test", jobRepo: jr, poll: 1, claimTTL: 300}
	w.processOne(context.Background())

	updated := jr.jobs["test-job"]
	if updated.Status != domain.JobStatusFailed {
		t.Errorf("expected failed, got %s", updated.Status)
	}
}

func TestArchiveWorker_Execute_ExtractZip_BadPayload(t *testing.T) {
	t.Parallel()
	jr := &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}}
	jr.CreateJob(context.Background(), &repository.JobRecord{
		Kind: domain.JobKindExtractZip, RequestPayload: json.RawMessage(`bad`),
	})
	jr.claimJob = jr.jobs["test-job"]

	w := &ArchiveWorker{workerID: "test", jobRepo: jr, poll: 1, claimTTL: 300}
	w.processOne(context.Background())

	updated := jr.jobs["test-job"]
	if updated.Status != domain.JobStatusFailed {
		t.Errorf("expected failed, got %s", updated.Status)
	}
}

// ── security: error sanitization ─────────────────────────────────────────

func TestSanitizeError_CommandError(t *testing.T) {
	t.Parallel()
	err := NewCommandError("source not found")
	msg := sanitizeError(err)
	if msg != "source not found" {
		t.Errorf("expected 'source not found', got %q", msg)
	}
}

func TestSanitizeError_InfrastructureError(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("blob store: connection refused")
	msg := sanitizeError(err)
	if msg != "internal server error" {
		t.Errorf("expected 'internal server error', got %q", msg)
	}
}

func TestSanitizeError_Nil(t *testing.T) {
	t.Parallel()
	msg := sanitizeError(nil)
	if msg != "" {
		t.Errorf("expected empty string for nil, got %q", msg)
	}
}

// ── security: zip entry name validation ──────────────────────────────────

func TestIsValidZipEntryName_Empty(t *testing.T) {
	if isValidZipEntryName("") {
		t.Error("empty entry should be invalid")
	}
}

func TestIsValidZipEntryName_Absolute(t *testing.T) {
	if isValidZipEntryName("/etc/passwd") {
		t.Error("absolute path should be invalid")
	}
}

func TestIsValidZipEntryName_DotSegments(t *testing.T) {
	tests := []string{
		".",
		"..",
		"safe/../evil.txt",
		"safe/./evil.txt",
		"../escape.txt",
		"./hidden.txt",
		"path/.",
		"path/..",
		"path/./trailing",
		"path/../trailing",
	}
	for _, name := range tests {
		if isValidZipEntryName(name) {
			t.Errorf("expected invalid: %q", name)
		}
	}
}

func TestIsValidZipEntryName_Backslash(t *testing.T) {
	if isValidZipEntryName("path\\to\\file.txt") {
		t.Error("backslash paths should be invalid")
	}
}

func TestIsValidZipEntryName_Valid(t *testing.T) {
	tests := []string{"hello.txt", "dir/file.txt", "deep/nested/path/file.md"}
	for _, name := range tests {
		if !isValidZipEntryName(name) {
			t.Errorf("expected valid: %q", name)
		}
	}
}

// ── security: stale running job reclaim test ──────────────────────────────

func TestWorker_ProcessOne_StaleClaim(t *testing.T) {
	// Simulate an expired running claim: create a job that's already
	// in running state, and ClaimNextPending returns it.
	jr := &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}}
	jr.CreateJob(context.Background(), &repository.JobRecord{
		Kind: domain.JobKindCreateZip, Status: domain.JobStatusRunning,
		RequestPayload: json.RawMessage(`{"source":"/a","destination":"/b"}`),
	})
	jr.claimJob = jr.jobs["test-job"]

	w := &ArchiveWorker{workerID: "test", jobRepo: jr, poll: 1, claimTTL: 300}
	w.processOne(context.Background())

	updated := jr.jobs["test-job"]
	if updated.Status != domain.JobStatusSucceeded && updated.Status != domain.JobStatusFailed {
		t.Errorf("expected terminal status (succeeded or failed), got %s", updated.Status)
	}
}

// ── text content detection tests ─────────────────────────────────────────

func TestIsTextContent_ValidUTF8(t *testing.T) {
	if !isTextContent([]byte("hello world")) {
		t.Error("expected text")
	}
	if !isTextContent([]byte("café résumé")) {
		t.Error("expected UTF-8 text")
	}
	if !isTextContent([]byte("")) {
		t.Error("expected empty to be text")
	}
	if !isTextContent([]byte(`{"key": "value"}`)) {
		t.Error("expected JSON to be text")
	}
}

func TestIsTextContent_NULBytes(t *testing.T) {
	if isTextContent([]byte("hello\x00world")) {
		t.Error("NUL bytes should not be text")
	}
}

func TestIsTextContent_Binary(t *testing.T) {
	if isTextContent([]byte{0xFF, 0xD8, 0xFF, 0xE0}) {
		t.Error("binary JPEG should not be text")
	}
	if isTextContent([]byte{0x89, 0x50, 0x4E, 0x47}) {
		t.Error("binary PNG should not be text")
	}
}

func TestDetectMIMEType_Extensions(t *testing.T) {
	tests := []struct {
		path     string
		expected string
	}{
		{"/file.txt", "text/plain"},
		{"/file.md", "text/plain"},
		{"/file.html", "text/html"},
		{"/file.css", "text/css"},
		{"/file.js", "application/javascript"},
		{"/file.json", "application/json"},
		{"/file.xml", "application/xml"},
		{"/file.csv", "text/csv"},
		{"/file.yaml", "application/x-yaml"},
		{"/file.yml", "application/x-yaml"},
		{"/file.svg", "image/svg+xml"},
		{"/file.pdf", "application/pdf"},
		{"/file.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"/file.odt", "application/vnd.oasis.opendocument.text"},
		{"/file.rtf", "application/rtf"},
		{"/file.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"/file.tsv", "text/tab-separated-values"},
		{"/file.zip", "application/zip"},
		{"/file.bin", "application/octet-stream"},
	}
	for _, tt := range tests {
		// Use binary data for known binary extensions, text for text extensions.
		data := []byte("hello")
		if tt.expected == "application/octet-stream" {
			data = []byte{0xFF, 0xFE}
		}
		got := detectMIMEType(tt.path, data)
		if got != tt.expected {
			t.Errorf("detectMIMEType(%q) = %q, want %q", tt.path, got, tt.expected)
		}
	}
}

func TestDetectMIMEType_UnknownText(t *testing.T) {
	got := detectMIMEType("/file.xyz", []byte("hello world"))
	if got != "text/plain" {
		t.Errorf("expected text/plain for text content, got %q", got)
	}
}

func TestDetectMIMEType_UnknownBinary(t *testing.T) {
	got := detectMIMEType("/file.bin", []byte{0xFF, 0xFE})
	if got != "application/octet-stream" {
		t.Errorf("expected application/octet-stream for binary, got %q", got)
	}
}
