// Package service implements the async archive job subsystem.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

const (
	workerPollInterval    = 2 * time.Second
	workerClaimTTL        = 5 * time.Minute
	workerExecuteTimeout   = 10 * time.Minute
)

// ArchiveWorker polls the job repository for pending jobs and executes them.
type ArchiveWorker struct {
	workerID string
	jobRepo  repository.JobRepository
	svc      *Service
	poll     time.Duration
	claimTTL time.Duration
}

// test seam for hostname lookup.
var osHostname = os.Hostname

// NewArchiveWorker creates a new archive worker with the given dependencies.
func NewArchiveWorker(jobRepo repository.JobRepository, svc *Service) *ArchiveWorker {
	hostname, _ := osHostname()
	if hostname == "" {
		hostname = "unknown"
	}
	return &ArchiveWorker{
		workerID: fmt.Sprintf("%s-%d", hostname, os.Getpid()),
		jobRepo:  jobRepo,
		svc:      svc,
		poll:     workerPollInterval,
		claimTTL: workerClaimTTL,
	}
}

// Run starts the worker loop. Blocks until the context is cancelled.
func (w *ArchiveWorker) Run(ctx context.Context) {
	slog.Info("archive worker started", "worker_id", w.workerID)
	defer slog.Info("archive worker stopped", "worker_id", w.workerID)

	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.processOne(ctx)
		}
	}
}

// ProcessOne performs a single claim+execute+update cycle. Exported for tests.
func (w *ArchiveWorker) ProcessOne(ctx context.Context) {
	w.processOne(ctx)
}

func (w *ArchiveWorker) processOne(ctx context.Context) {
	job, err := w.jobRepo.ClaimNextPending(ctx, w.workerID, w.claimTTL)
	if err != nil {
		slog.Error("archive worker: claim failed", "error", err)
		return
	}
	if job == nil {
		return // No pending jobs.
	}

	slog.Info("archive worker: processing job", "job_id", job.ID, "kind", job.Kind)

	result, execErr := w.execute(ctx, job)

	job.Status = domain.JobStatusSucceeded
	if execErr != nil {
		job.Status = domain.JobStatusFailed
		job.ErrorText = sanitizeError(execErr)
		slog.Error("archive worker: job execution error",
			"job_id", job.ID, "kind", job.Kind, "error", execErr)
	}

	// Marshal result payload.
	if result != nil {
		resultJSON, err := json.Marshal(result)
		if err != nil {
			slog.Error("archive worker: marshal result", "error", err)
			job.ErrorText = fmt.Sprintf("internal error: %v", err)
		} else {
			job.ResultPayload = resultJSON
		}
	}

	if err := w.jobRepo.UpdateJob(ctx, job); err != nil {
		slog.Error("archive worker: update job failed", "job_id", job.ID, "error", err)
		return
	}

	if execErr != nil {
		slog.Info("archive worker: job failed", "job_id", job.ID, "error", execErr)
	} else {
		slog.Info("archive worker: job succeeded", "job_id", job.ID)
	}
}

func (w *ArchiveWorker) execute(ctx context.Context, job *repository.JobRecord) (any, error) {
	// Apply per-job execution timeout to prevent hung jobs blocking the worker.
	jobCtx, cancel := context.WithTimeout(ctx, workerExecuteTimeout)
	defer cancel()

	switch job.Kind {
	case domain.JobKindCreateZip:
		var req struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
		}
		if err := json.Unmarshal(job.RequestPayload, &req); err != nil {
			return nil, fmt.Errorf("invalid request: %w", err)
		}
		result, err := w.svc.CreateZip(jobCtx, req.Source, req.Destination)
		if err != nil {
			return nil, err
		}
		return result, nil

	case domain.JobKindExtractZip:
		var req struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
		}
		if err := json.Unmarshal(job.RequestPayload, &req); err != nil {
			return nil, fmt.Errorf("invalid request: %w", err)
		}
		return w.svc.ExtractZip(jobCtx, req.Source, req.Destination)

	case domain.JobKindUploadExtract:
		var req struct {
			StagingToken string `json:"staging_token"`
			Destination  string `json:"destination"`
		}
		if err := json.Unmarshal(job.RequestPayload, &req); err != nil {
			return nil, fmt.Errorf("invalid request: %w", err)
		}
		return w.svc.ExtractZipFromBlob(jobCtx, req.StagingToken, req.Destination)

	default:
		return nil, fmt.Errorf("unknown job kind: %s", job.Kind)
	}
}

// sanitizeError returns a client-safe error string. CommandErrors expose their
// text directly; all other errors (infrastructure, blob, repository) are
// replaced with a generic message so internals are never leaked to polling clients.
func sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		return cmdErr.Text
	}
	return "internal server error"
}
