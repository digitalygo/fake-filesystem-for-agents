package domain_test

import (
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
)

func TestNodeKind_IsValid_File(t *testing.T) {
	t.Parallel()
	if !domain.KindFile.IsValid() {
		t.Error("KindFile should be valid")
	}
}

func TestNodeKind_IsValid_Directory(t *testing.T) {
	t.Parallel()
	if !domain.KindDirectory.IsValid() {
		t.Error("KindDirectory should be valid")
	}
}

func TestNodeKind_IsValid_Invalid(t *testing.T) {
	t.Parallel()
	if domain.NodeKind("symlink").IsValid() {
		t.Error("unknown kind should not be valid")
	}
}

// ── job domain tests ────────────────────────────────────────────────────────

func TestJobKind_IsValid(t *testing.T) {
	t.Parallel()
	if !domain.JobKindCreateZip.IsValid() {
		t.Error("JobKindCreateZip should be valid")
	}
	if !domain.JobKindExtractZip.IsValid() {
		t.Error("JobKindExtractZip should be valid")
	}
	if !domain.JobKindUploadExtract.IsValid() {
		t.Error("JobKindUploadExtract should be valid")
	}
	if domain.JobKind("unknown").IsValid() {
		t.Error("unknown job kind should not be valid")
	}
}

func TestJobStatus_IsValid(t *testing.T) {
	t.Parallel()
	if !domain.JobStatusPending.IsValid() {
		t.Error("JobStatusPending should be valid")
	}
	if !domain.JobStatusReceived.IsValid() {
		t.Error("JobStatusReceived should be valid")
	}
	if !domain.JobStatusRunning.IsValid() {
		t.Error("JobStatusRunning should be valid")
	}
	if !domain.JobStatusSucceeded.IsValid() {
		t.Error("JobStatusSucceeded should be valid")
	}
	if !domain.JobStatusFailed.IsValid() {
		t.Error("JobStatusFailed should be valid")
	}
	if domain.JobStatus("unknown").IsValid() {
		t.Error("unknown job status should not be valid")
	}
}

func TestJobStatus_IsTerminal(t *testing.T) {
	t.Parallel()
	if domain.JobStatusPending.IsTerminal() {
		t.Error("pending should not be terminal")
	}
	if domain.JobStatusReceived.IsTerminal() {
		t.Error("received should not be terminal")
	}
	if domain.JobStatusRunning.IsTerminal() {
		t.Error("running should not be terminal")
	}
	if !domain.JobStatusSucceeded.IsTerminal() {
		t.Error("succeeded should be terminal")
	}
	if !domain.JobStatusFailed.IsTerminal() {
		t.Error("failed should be terminal")
	}
}
