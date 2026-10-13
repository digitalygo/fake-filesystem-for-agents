//go:build feature

package feature

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The production repository must provide independent records and atomic
// snapshots when asynchronous staging updates a job while HTTP callers poll it.
// This uses real PostgreSQL, not the handler's in-memory fixture.
func TestArchiveJobConcurrentPolling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dsn := envOrDefault("POSTGRES_DSN", "postgres://vfs:vfs-dev-password@localhost:5432/vfs?sslmode=disable")
	admin, err := db.Connect(ctx, db.DefaultConfig(dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	// Isolate from the Compose API's live archive worker, which legitimately
	// claims pending jobs in the main schema while feature tests are running.
	schema := fmt.Sprintf("archive_polling_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "CREATE TABLE "+schema+".vfs_jobs (LIKE vfs_jobs INCLUDING ALL)"); err != nil {
		t.Fatal(err)
	}
	config := admin.Config()
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	isolated, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := &db.Pool{Pool: isolated}
	defer pool.Close()
	repo := repository.NewPostgresJobRepo(pool)
	job := &repository.JobRecord{
		Kind: domain.JobKindUploadExtract, Status: domain.JobStatusReceived,
		RequestPayload: json.RawMessage(`{"sequence":0}`),
	}
	if err := repo.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	const updates = 64
	wg.Go(func() {
		<-start
		for sequence := 1; sequence <= updates; sequence++ {
			job.Status = domain.JobStatusPending
			if sequence%2 != 0 {
				job.Status = domain.JobStatusFailed
			}
			job.RequestPayload = json.RawMessage(fmt.Sprintf(`{"sequence":%d}`, sequence))
			job.ResultPayload = json.RawMessage(fmt.Sprintf(`{"sequence":%d}`, sequence))
			if err := repo.UpdateJob(ctx, job); err != nil {
				t.Error(err)
				return
			}
			// The repository must not retain either caller-owned buffer.
			job.RequestPayload[0], job.ResultPayload[0] = '!', '!'
		}
	})
	for range 4 {
		wg.Go(func() {
			<-start
			for range updates {
				read, err := repo.FindJob(ctx, job.ID)
				if err != nil || read == nil {
					t.Errorf("polling: %#v %v", read, err)
					return
				}
				var request, result struct{ Sequence int }
				if err := json.Unmarshal(read.RequestPayload, &request); err != nil {
					t.Error(err)
					return
				}
				if err := json.Unmarshal(read.ResultPayload, &result); err != nil {
					t.Error(err)
					return
				}
				wantStatus := domain.JobStatusPending
				if request.Sequence == 0 {
					wantStatus = domain.JobStatusReceived
				} else if request.Sequence%2 != 0 {
					wantStatus = domain.JobStatusFailed
				}
				if request.Sequence != result.Sequence || read.Status != wantStatus || read.Kind != domain.JobKindUploadExtract {
					t.Errorf("non-atomic record: %#v", read)
				}
				// Mutating a polled snapshot must not affect a later read.
				read.RequestPayload[0], read.ResultPayload[0] = '?', '?'
			}
		})
	}
	close(start)
	wg.Wait()
	got, err := repo.FindJob(ctx, job.ID)
	if err != nil || got == nil {
		t.Fatalf("final record: %#v %v", got, err)
	}
	var request, result struct{ Sequence int }
	if err := json.Unmarshal(got.RequestPayload, &request); err != nil || request.Sequence != updates || got.Status != domain.JobStatusPending || got.Kind != domain.JobKindUploadExtract {
		t.Fatalf("final record corrupted: %#v %v", got, err)
	}
	if err := json.Unmarshal(got.ResultPayload, &result); err != nil || result.Sequence != updates {
		t.Fatalf("final result payload corrupted: %#v %v", got, err)
	}
}
