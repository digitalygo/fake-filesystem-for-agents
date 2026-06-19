package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
)

// JobRecord is the persistence model for an async archive job.
type JobRecord struct {
	ID             string           `json:"job_id"`
	Kind           domain.JobKind   `json:"job_kind"`
	Status         domain.JobStatus `json:"status"`
	RequestPayload json.RawMessage  `json:"request_payload"`
	ResultPayload  json.RawMessage  `json:"result_payload"`
	ErrorText      string           `json:"error_text"`
	ClaimedBy      string           `json:"claimed_by,omitempty"`
	ClaimExpiresAt *time.Time       `json:"claim_expires_at,omitempty"`
	CreatedAt      time.Time        `json:"created_at"`
	UpdatedAt      time.Time        `json:"updated_at"`
}

// JobRepository defines persistence operations for async archive jobs.
type JobRepository interface {
	CreateJob(ctx context.Context, job *JobRecord) error
	FindJob(ctx context.Context, jobID string) (*JobRecord, error)
	ClaimNextPending(ctx context.Context, workerID string, claimTTL time.Duration) (*JobRecord, error)
	UpdateJob(ctx context.Context, job *JobRecord) error
}
