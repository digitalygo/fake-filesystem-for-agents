package service_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

type deniedArchiveRepo struct {
	*fakeRepo
	guardCalls int
}

func (r *deniedArchiveRepo) CheckLegacyAccess(ctx context.Context, recursive bool, paths ...string) error {
	r.guardCalls++
	return fmt.Errorf("managed namespace requires structured access")
}

type cleanupArchiveBlob struct {
	*fakeBlob
	opens        int
	aborts       []string
	abortCtxErr  error
	readOverride io.ReadCloser
}

func (b *cleanupArchiveBlob) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	b.opens++
	if b.readOverride != nil {
		return b.readOverride, nil
	}
	return b.fakeBlob.Open(ctx, key)
}

type failingArchiveStream struct {
	io.Reader
	readErr    error
	closeErr   error
	closeCalls int
}

func (r *failingArchiveStream) Read(p []byte) (int, error) {
	if r.readErr != nil {
		return 0, r.readErr
	}
	return r.Reader.Read(p)
}

func (r *failingArchiveStream) Close() error {
	r.closeCalls++
	return r.closeErr
}

func TestExtractZipFromBlob_SpoolLifecycle(t *testing.T) {
	for _, mode := range []string{"success", "malformed", "truncated", "read_error", "source_close_error", "cancelled", "temp_create_error"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TMPDIR", dir)
			repo := newFakeRepo()
			blobs := &cleanupArchiveBlob{fakeBlob: newFakeBlob()}
			svc := service.New(repo, blobs)
			var data bytes.Buffer
			writer := zip.NewWriter(&data)
			entry, err := writer.Create("content.txt")
			if err != nil {
				t.Fatal(err)
			}
			const content = "unchanged archive content\n"
			if _, err := entry.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			token, err := svc.StageUploadedZipBlob(context.Background(), data.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			other, err := svc.StageUploadedZipBlob(context.Background(), data.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stream *failingArchiveStream
			switch mode {
			case "malformed":
				blobs.store[token] = []byte("not an archive")
			case "truncated":
				blobs.store[token] = data.Bytes()[:data.Len()/2]
			case "read_error":
				stream = &failingArchiveStream{readErr: errors.New("injected read failure")}
			case "source_close_error":
				stream = &failingArchiveStream{Reader: bytes.NewReader(data.Bytes()), closeErr: errors.New("injected close failure")}
			case "cancelled":
				cancel()
			case "temp_create_error":
				t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
			}
			if stream != nil {
				blobs.readOverride = stream
			}
			result, err := svc.ExtractZipFromBlob(ctx, token, "/")
			if mode == "success" || mode == "source_close_error" {
				node := repo.nodes["/content.txt"]
				if err != nil || result == nil || node == nil || node.ContentText != content {
					t.Fatalf("extraction changed: result=%+v node=%+v err=%v", result, node, err)
				}
			} else if result != nil || err == nil || len(repo.nodes) != 1 {
				t.Fatalf("failed extraction wrote nodes: result=%+v nodes=%d err=%v", result, len(repo.nodes), err)
			}
			if mode == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
			if len(blobs.aborts) != 1 || blobs.aborts[0] != token || blobs.store[token] != nil || blobs.store[other] == nil {
				t.Fatal("cleanup must remove exactly the job-owned staging object", blobs.aborts)
			}
			if blobs.abortCtxErr != nil {
				t.Fatalf("cleanup inherited cancellation: %v", blobs.abortCtxErr)
			}
			if stream != nil && stream.closeCalls != 1 {
				t.Fatalf("source closed %d times, want 1", stream.closeCalls)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 0 {
				t.Fatalf("spool files survived: %v %v", files, err)
			}
		})
	}
}
func (b *cleanupArchiveBlob) AbortTemp(ctx context.Context, key string) error {
	b.aborts = append(b.aborts, key)
	b.abortCtxErr = ctx.Err()
	delete(b.store, key)
	return nil
}
func TestExtractZipFromBlob_ManagedDenialCleansOwnedStaging(t *testing.T) {
	for _, mode := range []string{"direct", "cancelled", "worker"} {
		t.Run(mode, func(t *testing.T) {
			repo := &deniedArchiveRepo{fakeRepo: newFakeRepo()}
			blob := &cleanupArchiveBlob{fakeBlob: newFakeBlob()}
			svc := service.New(repo, blob)
			var data bytes.Buffer
			zw := zip.NewWriter(&data)
			writer, err := zw.Create("owned.txt")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = writer.Write([]byte("owned staging bytes")); err != nil {
				t.Fatal(err)
			}
			if err = zw.Close(); err != nil {
				t.Fatal(err)
			}
			token, err := svc.StageUploadedZipBlob(context.Background(), data.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			other, err := svc.StageUploadedZipBlob(context.Background(), data.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			beforeNodes := len(repo.nodes)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			destination := "/workspaces/wsp_review/envai/wiki"
			if mode == "worker" {
				jobs := &fakeJobRepo{jobs: map[string]*repository.JobRecord{}}
				payload, err := json.Marshal(map[string]string{"staging_token": token, "destination": destination})
				if err != nil {
					t.Fatal(err)
				}
				job := &repository.JobRecord{Kind: domain.JobKindUploadExtract, Status: domain.JobStatusPending, RequestPayload: payload}
				if err = jobs.CreateJob(ctx, job); err != nil {
					t.Fatal(err)
				}
				jobs.claimJob = job
				service.NewArchiveWorker(jobs, svc).ProcessOne(ctx)
				after, err := jobs.FindJob(ctx, job.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != domain.JobStatusFailed || after.ErrorText != "managed namespace access denied" {
					t.Fatalf("unexpected job status: %+v", after)
				}
			} else {
				result, err := svc.ExtractZipFromBlob(ctx, token, destination)
				if result != nil || err == nil || !strings.Contains(err.Error(), "managed namespace access denied") {
					t.Fatalf("result=%+v err=%v", result, err)
				}
			}
			_, ownedRemains := blob.store[token]
			_, otherRemains := blob.store[other]
			t.Logf("guard_calls=%d abort_calls=%d owned_staging_remains=%v other_staging_remains=%v blob_opens=%d vfs_nodes_before=%d vfs_nodes_after=%d", repo.guardCalls, len(blob.aborts), ownedRemains, otherRemains, blob.opens, beforeNodes, len(repo.nodes))
			if repo.guardCalls != 1 || blob.opens != 0 || len(repo.nodes) != beforeNodes {
				t.Error("denial failed to prevent reads/writes")
			}
			if !otherRemains {
				t.Error("cleanup removed unrelated staging")
			}
			if len(blob.aborts) != 1 || blob.aborts[0] != token || ownedRemains {
				t.Error("owned upload was not cleaned on managed denial")
			}
			if blob.abortCtxErr != nil {
				t.Errorf("cleanup inherited cancellation: %v", blob.abortCtxErr)
			}
		})
	}
}
