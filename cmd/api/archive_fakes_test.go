package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

// These fixtures are shared by the HTTP request and asynchronous archive
// staging goroutine. Error injection is configured before either starts.
type fakeJobRepo struct {
	mu        sync.RWMutex
	jobs      map[string]*repository.JobRecord
	findErr   error
	createErr error
}

// Match PostgreSQL's ownership boundary: callers never retain references into
// stored records, including the JSON buffers and optional claim timestamp.
func cloneJob(job *repository.JobRecord) *repository.JobRecord {
	cp := *job
	cp.RequestPayload = bytes.Clone(job.RequestPayload)
	cp.ResultPayload = bytes.Clone(job.ResultPayload)
	if job.ClaimExpiresAt != nil {
		expires := *job.ClaimExpiresAt
		cp.ClaimExpiresAt = &expires
	}
	return &cp
}

func (r *fakeJobRepo) CreateJob(_ context.Context, job *repository.JobRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.createErr != nil {
		return r.createErr
	}
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	job.ID = fmt.Sprintf("job-%d", len(r.jobs)+1)
	r.jobs[job.ID] = cloneJob(job)
	return nil
}

func (r *fakeJobRepo) FindJob(_ context.Context, jobID string) (*repository.JobRecord, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.findErr != nil {
		return nil, r.findErr
	}
	j, ok := r.jobs[jobID]
	if !ok {
		return nil, nil
	}
	return cloneJob(j), nil
}

func (r *fakeJobRepo) ClaimNextPending(_ context.Context, _ string, _ time.Duration) (*repository.JobRecord, error) {
	return nil, nil
}

func (r *fakeJobRepo) UpdateJob(_ context.Context, job *repository.JobRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobs == nil {
		r.jobs = map[string]*repository.JobRecord{}
	}
	r.jobs[job.ID] = cloneJob(job)
	return nil
}

var _ repository.JobRepository = (*fakeJobRepo)(nil)

type archiveZeroReader struct{}

func (archiveZeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// The blob fixture also needs a synchronized map: multiple uploads may stage
// concurrently while a completed job's blob is being inspected.
type hBlob struct {
	mu            sync.RWMutex
	data          map[string][]byte
	pingErr       error
	openErr       error
	tempUploadErr error
}

func (b *hBlob) Ping(_ context.Context) error { return b.pingErr }

func (b *hBlob) Put(_ context.Context, data io.Reader, _ int64) (string, error) {
	d, err := io.ReadAll(data)
	if err != nil {
		return "", err
	}
	return b.store("put-key-", d), nil
}

func (b *hBlob) store(prefix string, data []byte) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.data == nil {
		b.data = map[string][]byte{}
	}
	key := fmt.Sprintf("%s%x", prefix, len(b.data))
	b.data[key] = data
	return key
}

func (b *hBlob) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	d, ok := b.data[key]
	if !ok {
		return nil, blob.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(d)), nil
}

func (b *hBlob) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if b.openErr != nil {
		return nil, b.openErr
	}
	return b.Get(ctx, key)
}

func (b *hBlob) Delete(_ context.Context, _ string) error { return nil }

func (b *hBlob) TempUpload(_ context.Context, d io.Reader, _ int64) (string, error) {
	if b.tempUploadErr != nil {
		return "", b.tempUploadErr
	}
	data, err := io.ReadAll(d)
	if err != nil {
		return "", err
	}
	return b.store("tmp/aaaa/", data), nil
}

func (b *hBlob) CommitTemp(_ context.Context, _ string) (string, error) {
	return "committed-key", nil
}

func (b *hBlob) AbortTemp(_ context.Context, _ string) error { return nil }
