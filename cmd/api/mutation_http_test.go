package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

type mutationEnvelope struct {
	Response string `json:"response"`
	Mutation *struct {
		Kind   string `json:"kind"`
		Path   string `json:"path"`
		FileID string `json:"file_id"`
	} `json:"mutation,omitempty"`
}

func postCommand(t *testing.T, srv http.Handler, cmd, body string) (int, mutationEnvelope) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/"+cmd, strings.NewReader(body))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var env mutationEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode %s response: %v (body: %s)", cmd, err, rec.Body.String())
	}
	return rec.Code, env
}

func TestMutationHTTP_WriteCreateUpdate(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	if _, env := postCommand(t, srv, "mkdir", `{"path":"/mut"}`); env.Response != "" {
		t.Fatalf("mkdir /mut response = %q", env.Response)
	}

	code, env := postCommand(t, srv, "write_file", `{"path":"/mut/file.txt","content_text":"one"}`)
	if code != http.StatusOK {
		t.Fatalf("write create status = %d, want 200", code)
	}
	if env.Mutation == nil {
		t.Fatalf("write create missing mutation (response %q)", env.Response)
	}
	if env.Mutation.Kind != "created" {
		t.Errorf("kind = %q, want created", env.Mutation.Kind)
	}
	if env.Mutation.Path != "/mut/file.txt" {
		t.Errorf("path = %q, want /mut/file.txt", env.Mutation.Path)
	}
	if env.Mutation.FileID == "" {
		t.Error("file_id empty")
	}
	firstID := env.Mutation.FileID

	code, env = postCommand(t, srv, "write_file", `{"path":"/mut/file.txt","content_text":"two","overwrite":true}`)
	if code != http.StatusOK {
		t.Fatalf("write overwrite status = %d, want 200", code)
	}
	if env.Mutation == nil || env.Mutation.Kind != "updated" {
		t.Fatalf("write overwrite mutation = %+v, want updated", env.Mutation)
	}
	if env.Mutation.FileID != firstID {
		t.Errorf("file_id changed on update: %q vs %q", env.Mutation.FileID, firstID)
	}

	code, env = postCommand(t, srv, "write_file", `{"path":"/mut/file.txt","content_text":"three"}`)
	if code != http.StatusOK {
		t.Fatalf("write no-clobber status = %d, want 200", code)
	}
	if env.Mutation != nil {
		t.Errorf("no-clobber returned mutation %+v, want none", env.Mutation)
	}
	if !strings.Contains(env.Response, "File exists") {
		t.Errorf("no-clobber response = %q, want File exists", env.Response)
	}
}

type tempCleanupErrorBlob struct{ blob.Store }

func (tempCleanupErrorBlob) CommitTemp(context.Context, string) (string, error) {
	return "", errors.New("blob: s3 commit temp: cleanup failed")
}

func TestMutationHTTP_WriteTempCleanupFailureReturnsNoMutation(t *testing.T) {
	t.Parallel()
	h, srv := newTestHandler(t)
	h.svc = service.New(h.repo, tempCleanupErrorBlob{h.blob})

	req := httptest.NewRequest(http.MethodPost, "/v1/filesystem/commands/write_file", strings.NewReader(`{"path":"/failed.bin","content_binary":"YWJj"}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "{\"response\":\"internal server error\"}\n" {
		t.Fatalf("write response = %d %s; want 500 with only a sanitized error", rec.Code, rec.Body.String())
	}
}

func TestMutationHTTP_RmFileDeleteRecreate(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	if _, env := postCommand(t, srv, "mkdir", `{"path":"/mut"}`); env.Response != "" {
		t.Fatalf("mkdir /mut response = %q", env.Response)
	}

	_, env := postCommand(t, srv, "write_file", `{"path":"/mut/gone.txt","content_text":"one"}`)
	if env.Mutation == nil {
		t.Fatalf("create missing mutation (response %q)", env.Response)
	}
	createdID := env.Mutation.FileID

	code, env := postCommand(t, srv, "rm_file", `{"path":"/mut/gone.txt"}`)
	if code != http.StatusOK {
		t.Fatalf("rm_file status = %d, want 200", code)
	}
	if env.Mutation == nil || env.Mutation.Kind != "deleted" {
		t.Fatalf("rm_file mutation = %+v (response %q), want deleted", env.Mutation, env.Response)
	}
	if env.Mutation.Path != "/mut/gone.txt" {
		t.Errorf("rm_file path = %q", env.Mutation.Path)
	}
	if env.Mutation.FileID != createdID {
		t.Errorf("rm_file file_id = %q, want %q", env.Mutation.FileID, createdID)
	}

	code, env = postCommand(t, srv, "rm_file", `{"path":"/mut/gone.txt"}`)
	if code != http.StatusOK {
		t.Fatalf("rm_file missing status = %d, want 200", code)
	}
	if env.Mutation != nil {
		t.Errorf("rm_file missing returned mutation %+v, want none", env.Mutation)
	}
	if env.Response == "" {
		t.Error("rm_file missing returned empty response")
	}

	_, env = postCommand(t, srv, "write_file", `{"path":"/mut/gone.txt","content_text":"new"}`)
	if env.Mutation == nil || env.Mutation.Kind != "created" {
		t.Fatalf("recreate mutation = %+v, want created", env.Mutation)
	}
	if env.Mutation.FileID == createdID {
		t.Error("recreate reused the deleted file_id")
	}
}

func TestMutationHTTP_RmFileRefusesDirectories(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	if _, env := postCommand(t, srv, "mkdir", `{"path":"/mut"}`); env.Response != "" {
		t.Fatalf("mkdir /mut response = %q", env.Response)
	}

	_, env := postCommand(t, srv, "mkdir", `{"path":"/mut/emptydir"}`)
	if env.Response != "" {
		t.Fatalf("mkdir response = %q", env.Response)
	}

	code, env := postCommand(t, srv, "rm_file", `{"path":"/mut/emptydir"}`)
	if code != http.StatusOK {
		t.Fatalf("rm_file empty dir status = %d, want 200", code)
	}
	if env.Mutation != nil {
		t.Errorf("rm_file empty dir returned mutation %+v, want none", env.Mutation)
	}
	if !strings.Contains(env.Response, "Is a directory") {
		t.Errorf("rm_file empty dir response = %q, want Is a directory", env.Response)
	}

	code, env = postCommand(t, srv, "ls", `{"path":"/mut/emptydir"}`)
	if code != http.StatusOK || env.Response != "" {
		t.Errorf("empty dir after rm_file: code %d response %q, want preserved", code, env.Response)
	}

	code, env = postCommand(t, srv, "rm_file", `{"path":"/"}`)
	if code != http.StatusOK {
		t.Fatalf("rm_file root status = %d, want 200", code)
	}
	if env.Mutation != nil {
		t.Errorf("rm_file root returned mutation %+v, want none", env.Mutation)
	}
	if env.Response == "" {
		t.Error("rm_file root returned empty response")
	}
}

func TestMutationHTTP_CanonicalPath(t *testing.T) {
	t.Parallel()
	_, srv := newTestHandler(t)
	if _, env := postCommand(t, srv, "mkdir", `{"path":"/mut"}`); env.Response != "" {
		t.Fatalf("mkdir /mut response = %q", env.Response)
	}

	_, env := postCommand(t, srv, "write_file", `{"path":"/mut//canon.txt","content_text":"one"}`)
	if env.Mutation == nil {
		t.Fatalf("create missing mutation (response %q)", env.Response)
	}
	if env.Mutation.Path != "/mut/canon.txt" {
		t.Errorf("mutation path = %q, want canonical /mut/canon.txt", env.Mutation.Path)
	}
}
