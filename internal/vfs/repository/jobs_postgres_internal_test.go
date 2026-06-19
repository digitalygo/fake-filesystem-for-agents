package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestNewPostgresJobRepo_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	r := NewPostgresJobRepo(nil)
	if r == nil {
		t.Fatal("NewPostgresJobRepo returned nil")
	}
}

func TestPostgresJobRepo_CreateJob(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"job-uuid", testTime, testTime},
		},
	}
	r := &postgresJobRepo{q: q}

	payload, _ := json.Marshal(map[string]string{"source": "/a", "destination": "/b"})
	job := &JobRecord{
		Kind:           domain.JobKindCreateZip,
		RequestPayload: payload,
	}
	err := r.CreateJob(context.Background(), job)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
}

func TestPostgresJobRepo_CreateJob_InvalidKind(t *testing.T) {
	t.Parallel()
	r := &postgresJobRepo{q: &fakeQuerier{}}
	job := &JobRecord{Kind: domain.JobKind("bad")}
	err := r.CreateJob(context.Background(), job)
	if err == nil {
		t.Fatal("expected error for invalid kind")
	}
}

func TestPostgresJobRepo_FindJob(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "create_zip", "pending", json.RawMessage(`{"s":"/a"}`), json.RawMessage(`{}`), "", "", getTimePtr(), testTime, testTime},
		},
	}
	r := &postgresJobRepo{q: q}
	job, err := r.FindJob(context.Background(), "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	if err != nil {
		t.Fatalf("FindJob: %v", err)
	}
	if job == nil {
		t.Fatal("expected job, got nil")
	}
}

func TestPostgresJobRepo_FindJob_NotFound(t *testing.T) {
	t.Parallel()
	r := &postgresJobRepo{q: &fakeQuerier{}}
	job, err := r.FindJob(context.Background(), "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	if err != nil {
		t.Fatalf("FindJob: %v", err)
	}
	if job != nil {
		t.Fatal("expected nil job, got value")
	}
}

func TestPostgresJobRepo_FindJob_InvalidUUID(t *testing.T) {
	t.Parallel()
	r := &postgresJobRepo{q: &fakeQuerier{}}
	job, err := r.FindJob(context.Background(), "not-a-uuid")
	if err != nil {
		t.Fatalf("FindJob: %v", err)
	}
	if job != nil {
		t.Fatal("expected nil for invalid UUID")
	}
}

func TestPostgresJobRepo_ClaimNextPending(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			{"bbbbbbbb-bbbb-cccc-dddd-eeeeeeeeeeee", "create_zip", "running", json.RawMessage(`{"s":"/a"}`), json.RawMessage(`{}`), "", "worker-1", getTimePtr(), testTime, testTime},
		},
	}
	r := &postgresJobRepo{q: q}
	job, err := r.ClaimNextPending(context.Background(), "worker-1", time.Minute)
	if err != nil {
		t.Fatalf("ClaimNextPending: %v", err)
	}
	if job == nil {
		t.Fatal("expected job, got nil")
	}
}

func TestPostgresJobRepo_ClaimNextPending_Empty(t *testing.T) {
	t.Parallel()
	r := &postgresJobRepo{q: &fakeQuerier{}}
	job, err := r.ClaimNextPending(context.Background(), "worker-1", time.Minute)
	if err != nil {
		t.Fatalf("ClaimNextPending: %v", err)
	}
	if job != nil {
		t.Fatal("expected nil job, got value")
	}
}

func TestPostgresJobRepo_UpdateJob(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 1")},
	}
	r := &postgresJobRepo{q: q}
	job := &JobRecord{ID: "job-1", Status: domain.JobStatusSucceeded, RequestPayload: json.RawMessage(`{"s":"ok"}`), ResultPayload: json.RawMessage(`{"s":"ok"}`)}
	err := r.UpdateJob(context.Background(), job)
	if err != nil {
		t.Fatalf("UpdateJob: %v", err)
	}
}

func TestPostgresJobRepo_UpdateJob_EmptyID(t *testing.T) {
	t.Parallel()
	r := &postgresJobRepo{q: &fakeQuerier{}}
	job := &JobRecord{Status: domain.JobStatusSucceeded}
	err := r.UpdateJob(context.Background(), job)
	if err == nil {
		t.Fatal("expected error for empty ID")
	}
}

func TestPostgresJobRepo_UpdateJob_InvalidStatus(t *testing.T) {
	t.Parallel()
	r := &postgresJobRepo{q: &fakeQuerier{}}
	job := &JobRecord{ID: "job-1", Status: domain.JobStatus("bad")}
	err := r.UpdateJob(context.Background(), job)
	if err == nil {
		t.Fatal("expected error for invalid status")
	}
}

func TestPostgresJobRepo_UpdateJob_NotFound(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 0")},
	}
	r := &postgresJobRepo{q: q}
	job := &JobRecord{ID: "job-1", Status: domain.JobStatusSucceeded}
	err := r.UpdateJob(context.Background(), job)
	if err == nil {
		t.Fatal("expected error for not found")
	}
}

func getTimePtr() *time.Time {
	now := time.Now()
	return &now
}

func TestIsValidUUID_Valid(t *testing.T) {
	tests := []string{
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"AAAAAAAa-bbbb-CCCC-DDDD-EEEEEEEEEEEE",
		"00000000-0000-0000-0000-000000000000",
	}
	for _, s := range tests {
		if !isValidUUID(s) {
			t.Errorf("expected valid: %q", s)
		}
	}
}

func TestIsValidUUID_Invalid(t *testing.T) {
	tests := []string{
		"",
		"short",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeeeX",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeeee",
		"aaaaaaaagbbbb-cccc-dddd-eeeeeeeeeeee",
		"aaaaaaaa-bbbb.cccc-dddd-eeeeeeeeeeee",
		"nonexistent-job-id",
	}
	for _, s := range tests {
		if isValidUUID(s) {
			t.Errorf("expected invalid: %q", s)
		}
	}
}
