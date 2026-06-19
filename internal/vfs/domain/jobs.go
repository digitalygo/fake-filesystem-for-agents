// Package domain defines the core domain types for the virtual filesystem
// and its async job subsystem.
package domain

// JobKind represents the type of an async archive job.
type JobKind string

const (
	JobKindCreateZip     JobKind = "create_zip"
	JobKindExtractZip    JobKind = "extract_zip"
	JobKindUploadExtract JobKind = "upload_extract"
)

// IsValid reports whether k is a recognized JobKind.
func (k JobKind) IsValid() bool {
	switch k {
	case JobKindCreateZip, JobKindExtractZip, JobKindUploadExtract:
		return true
	default:
		return false
	}
}

// JobStatus represents the lifecycle state of an async job.
type JobStatus string

const (
	JobStatusPending   JobStatus = "pending"
	JobStatusReceived  JobStatus = "received"
	JobStatusRunning   JobStatus = "running"
	JobStatusSucceeded JobStatus = "succeeded"
	JobStatusFailed    JobStatus = "failed"
)

// IsValid reports whether s is a recognized JobStatus.
func (s JobStatus) IsValid() bool {
	switch s {
	case JobStatusPending, JobStatusReceived, JobStatusRunning, JobStatusSucceeded, JobStatusFailed:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether the job has reached a final state.
func (s JobStatus) IsTerminal() bool {
	return s == JobStatusSucceeded || s == JobStatusFailed
}
