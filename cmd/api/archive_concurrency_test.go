package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestArchiveJobFixtureSnapshots(t *testing.T) {
	t.Parallel()
	r := &fakeJobRepo{}
	expires := time.Now().UTC()
	job := &repository.JobRecord{
		Status: domain.JobStatusReceived, RequestPayload: json.RawMessage(`{"n":1}`),
		ResultPayload: json.RawMessage(`{"n":2}`), ClaimExpiresAt: &expires,
	}
	wantTime := expires
	if err := r.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	assertSnapshot := func() {
		t.Helper()
		got, err := r.FindJob(context.Background(), job.ID)
		if err != nil || got == nil || got.Status != domain.JobStatusReceived ||
			string(got.RequestPayload) != `{"n":1}` || string(got.ResultPayload) != `{"n":2}` || !got.ClaimExpiresAt.Equal(wantTime) {
			t.Fatalf("stored snapshot changed: %#v %v", got, err)
		}
	}
	mutate := func(j *repository.JobRecord) {
		j.Status = domain.JobStatusFailed
		j.RequestPayload[0] = '!'
		j.ResultPayload[0] = '!'
		*j.ClaimExpiresAt = time.Time{}
	}
	mutate(job)
	assertSnapshot()
	read, _ := r.FindJob(context.Background(), job.ID)
	mutate(read)
	assertSnapshot()
	update, _ := r.FindJob(context.Background(), job.ID)
	if err := r.UpdateJob(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	mutate(update)
	assertSnapshot()
}

func TestArchiveFixturesConcurrentUploadsAndPolling(t *testing.T) {
	t.Parallel()
	r, b := &fakeJobRepo{}, &hBlob{}
	ctx := context.Background()
	const workers, iterations = 16, 30
	var wg sync.WaitGroup
	start := make(chan struct{})
	keys := make(chan string, workers*iterations)
	for worker := range workers {
		wg.Go(func() {
			<-start
			job := &repository.JobRecord{Status: domain.JobStatusReceived, RequestPayload: json.RawMessage(`{}`)}
			if err := r.CreateJob(ctx, job); err != nil {
				t.Error(err)
				return
			}
			for iteration := range iterations {
				content := fmt.Sprintf("upload %d/%d", worker, iteration)
				key, err := b.TempUpload(ctx, strings.NewReader(content), int64(len(content)))
				if err != nil {
					t.Error(err)
					return
				}
				keys <- key
				job.RequestPayload, _ = json.Marshal(map[string]string{"staging_token": key})
				job.Status = domain.JobStatusPending
				if err := r.UpdateJob(ctx, job); err != nil {
					t.Error(err)
					return
				}
				got, err := r.FindJob(ctx, job.ID)
				if err != nil || got == nil || !bytes.Equal(got.RequestPayload, job.RequestPayload) {
					t.Errorf("job snapshot: %#v %v", got, err)
					return
				}
				reader, err := b.Open(ctx, key)
				if err != nil {
					t.Error(err)
					return
				}
				data, err := io.ReadAll(reader)
				reader.Close()
				if err != nil || string(data) != content {
					t.Errorf("staged content %q: %v", data, err)
				}
			}
		})
	}
	close(start)
	wg.Wait()
	close(keys)
	seen := map[string]bool{}
	for key := range keys {
		if seen[key] {
			t.Errorf("uploads shared key %q", key)
		}
		seen[key] = true
	}
	if len(seen) != workers*iterations {
		t.Errorf("got %d independent uploads, want %d", len(seen), workers*iterations)
	}
}

func waitArchiveJob(t *testing.T, repo repository.JobRepository, id string, status domain.JobStatus) *repository.JobRecord {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var job *repository.JobRecord
	for time.Now().Before(deadline) {
		var err error
		job, err = repo.FindJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if job != nil && job.Status == status {
			return job
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("job %s did not reach %s: %#v", id, status, job)
	return nil
}
