package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestEnqueueArchiveJob_UnknownCommand(t *testing.T) {
	t.Parallel()
	h := &handler{
		archiveEnabled: true,
		jobRepo:        &fakeJobRepoInternal{jobs: map[string]*repository.JobRecord{}},
	}
	_, err := h.enqueueArchiveJob(context.Background(), "unknown_cmd", &CommandRequest{
		Source:      "/a",
		Destination: "/b",
	})
	if err == nil {
		t.Fatal("expected error for unknown command")
	}
}

func TestHandlerArchiveJobStatus_UnmarshalError(t *testing.T) {
	t.Parallel()
	h := &handler{
		archiveEnabled: true,
		jobRepo: &fakeJobRepoInternal{
			jobs: map[string]*repository.JobRecord{
				"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee": {
					ID:            "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
					Kind:          "create_zip",
					Status:        "succeeded",
					ResultPayload: json.RawMessage("not-valid-json"),
				},
			},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/filesystem/archive/jobs/{job_id}", h.archiveJobStatus)

	req := httptest.NewRequest(http.MethodGet, "/v1/filesystem/archive/jobs/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

// fake job repo for internal handler tests.
type fakeJobRepoInternal struct {
	jobs      map[string]*repository.JobRecord
	findErr   error
	createErr error
}

func (r *fakeJobRepoInternal) CreateJob(_ context.Context, job *repository.JobRecord) error {
	if r.createErr != nil {
		return r.createErr
	}
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	job.ID = "job-uuid"
	r.jobs[job.ID] = job
	return nil
}
func (r *fakeJobRepoInternal) FindJob(_ context.Context, jobID string) (*repository.JobRecord, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	j, ok := r.jobs[jobID]
	if !ok {
		return nil, nil
	}
	return j, nil
}
func (r *fakeJobRepoInternal) ClaimNextPending(_ context.Context, _ string, _ time.Duration) (*repository.JobRecord, error) {
	return nil, nil
}
func (r *fakeJobRepoInternal) UpdateJob(_ context.Context, job *repository.JobRecord) error {
	r.jobs[job.ID] = job
	return nil
}
