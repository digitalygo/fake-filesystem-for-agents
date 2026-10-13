package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestEnqueueArchiveJob_UnknownCommand(t *testing.T) {
	t.Parallel()
	h := &handler{
		archiveEnabled: true,
		jobRepo:        &fakeJobRepo{jobs: map[string]*repository.JobRecord{}},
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
		jobRepo: &fakeJobRepo{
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
