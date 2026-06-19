package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
)

type postgresJobRepo struct {
	q querier
}

// NewPostgresJobRepo returns a JobRepository backed by PostgreSQL.
func NewPostgresJobRepo(pool *db.Pool) JobRepository {
	return &postgresJobRepo{q: pool}
}

func (r *postgresJobRepo) CreateJob(ctx context.Context, job *JobRecord) error {
	if !job.Kind.IsValid() {
		return fmt.Errorf("repository: CreateJob: invalid job kind %q", job.Kind)
	}
	status := job.Status
	if status == "" {
		status = domain.JobStatusPending
	}
	if !status.IsValid() {
		return fmt.Errorf("repository: CreateJob: invalid job status %q", status)
	}
	return r.q.QueryRow(ctx, `
		INSERT INTO vfs_jobs (job_kind, status, request_payload)
		VALUES ($1, $2, $3)
		RETURNING job_id, created_at, updated_at
	`, string(job.Kind), string(status), job.RequestPayload,
	).Scan(&job.ID, &job.CreatedAt, &job.UpdatedAt)
}

func (r *postgresJobRepo) FindJob(ctx context.Context, jobID string) (*JobRecord, error) {
	if !isValidUUID(jobID) {
		return nil, nil
	}
	var j JobRecord
	var claimExpiresAt *time.Time
	err := r.q.QueryRow(ctx, `
		SELECT job_id, job_kind, status::text, request_payload, result_payload, error_text,
		       COALESCE(claimed_by, ''), claim_expires_at, created_at, updated_at
		FROM vfs_jobs WHERE job_id = $1
	`, jobID).Scan(
		&j.ID, &j.Kind, &j.Status, &j.RequestPayload, &j.ResultPayload, &j.ErrorText,
		&j.ClaimedBy, &claimExpiresAt, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("repository: FindJob: %w", err)
	}
	j.ClaimExpiresAt = claimExpiresAt
	return &j, nil
}

func (r *postgresJobRepo) ClaimNextPending(ctx context.Context, workerID string, claimTTL time.Duration) (*JobRecord, error) {
	expiresAt := time.Now().Add(claimTTL)

	var j JobRecord
	var claimExpiresAt *time.Time
	err := r.q.QueryRow(ctx, `
		UPDATE vfs_jobs SET
			status = 'running',
			claimed_by = $1,
			claim_expires_at = $2,
			updated_at = now()
		WHERE job_id = (
			SELECT job_id FROM vfs_jobs
			WHERE status = 'pending'
			   OR (status = 'running' AND claim_expires_at < now())
			   OR (status = 'received' AND created_at < now() - interval '5 minutes')
			ORDER BY created_at ASC
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING job_id, job_kind, status::text, request_payload, result_payload, error_text,
		          claimed_by, claim_expires_at, created_at, updated_at
	`, workerID, expiresAt).Scan(
		&j.ID, &j.Kind, &j.Status, &j.RequestPayload, &j.ResultPayload, &j.ErrorText,
		&j.ClaimedBy, &claimExpiresAt, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("repository: ClaimNextPending: %w", err)
	}
	j.ClaimExpiresAt = claimExpiresAt
	return &j, nil
}

func (r *postgresJobRepo) UpdateJob(ctx context.Context, job *JobRecord) error {
	if job.ID == "" {
		return fmt.Errorf("repository: UpdateJob: job ID must not be empty")
	}
	if !job.Status.IsValid() {
		return fmt.Errorf("repository: UpdateJob: invalid job status %q", job.Status)
	}
	tag, err := r.q.Exec(ctx, `
		UPDATE vfs_jobs SET
			status = $1,
			request_payload = $2,
			result_payload = $3,
			error_text = $4,
			updated_at = now()
		WHERE job_id = $5
	`, string(job.Status), job.RequestPayload, job.ResultPayload, job.ErrorText, job.ID)
	if err != nil {
		return fmt.Errorf("repository: UpdateJob: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repository: UpdateJob: job %s not found", job.ID)
	}
	return nil
}

// isValidUUID does a lightweight check that s looks like a UUID (36 chars,
// hyphens at positions 8, 13, 18, 23). This avoids sending garbage to the DB.
func isValidUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else {
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}
