package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/config"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestReadinessBudgetFallback(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero value uses default", timeout: 0, want: config.DefaultReadinessTimeout},
		{name: "negative uses default", timeout: -time.Second, want: config.DefaultReadinessTimeout},
		{name: "custom budget preserved", timeout: 250 * time.Millisecond, want: 250 * time.Millisecond},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &handler{readinessTimeout: tt.timeout}
			if got := h.readinessBudget(); got != tt.want {
				t.Errorf("readinessBudget() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReadyzReadyExactBody(t *testing.T) {
	repo := newReadyzRepo()
	store := newReadyzBlob()
	conv := newReadyzConverter()
	h := newReadyzHandler(repo, store, conv, time.Second)

	rec := serveReadyz(context.Background(), h)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != `{"status":"ready"}` {
		t.Errorf("body = %q, want exact ready body", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if repo.pingCalls.Load() != 1 || repo.rootCalls.Load() != 1 {
		t.Errorf("database calls = ping:%d root:%d, want 1 each", repo.pingCalls.Load(), repo.rootCalls.Load())
	}
	if store.pingCalls.Load() != 1 || conv.pingCalls.Load() != 1 {
		t.Errorf("dependency calls = blob:%d converter:%d, want 1 each", store.pingCalls.Load(), conv.pingCalls.Load())
	}
}

func TestReadyzRootOnlyAfterSuccessfulPing(t *testing.T) {
	t.Run("ping failure skips root", func(t *testing.T) {
		repo := newReadyzRepo()
		repo.pingFn = func(context.Context) error { return errors.New("database down") }
		h := newReadyzHandler(repo, newReadyzBlob(), newReadyzConverter(), time.Second)

		rec := serveReadyz(context.Background(), h)
		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		if repo.rootCalls.Load() != 0 {
			t.Errorf("Root called %d times after a failed ping, want 0", repo.rootCalls.Load())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessPostgresUnavailable}) {
			t.Errorf("errors = %v, want [%s]", body.Errors, readinessPostgresUnavailable)
		}
	})

	for _, tt := range []struct {
		name string
		root func(context.Context) (*repository.VFSNode, error)
	}{
		{name: "root error", root: func(context.Context) (*repository.VFSNode, error) {
			return nil, errors.New("root query failed")
		}},
		{name: "root nil", root: func(context.Context) (*repository.VFSNode, error) {
			return nil, nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := newReadyzRepo()
			repo.rootFn = tt.root
			h := newReadyzHandler(repo, newReadyzBlob(), newReadyzConverter(), time.Second)

			rec := serveReadyz(context.Background(), h)
			if rec.Code != 503 {
				t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
			}
			if repo.rootCalls.Load() != 1 {
				t.Errorf("Root calls = %d, want 1", repo.rootCalls.Load())
			}
			body := decodeReadyz(t, rec)
			if !slices.Contains(body.Errors, readinessLTREEUnavailable) {
				t.Errorf("errors = %v, want %s", body.Errors, readinessLTREEUnavailable)
			}
		})
	}
}

func TestBlobReadinessMessages(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{
			name: "access denied",
			err:  fmt.Errorf("s3 response: %w", blob.ErrAccessDenied),
			want: []string{readinessBlobAccessDenied},
		},
		{
			name: "unavailable",
			err:  fmt.Errorf("s3 transport: %w", blob.ErrUnavailable),
			want: []string{readinessBlobUnavailable},
		},
		{
			name: "not found keeps generic message",
			err:  fmt.Errorf("bucket: %w", blob.ErrNotFound),
			want: []string{readinessBlobUnavailable},
		},
		{
			name: "probe cleanup alone",
			err:  fmt.Errorf("cleanup: %w", blob.ErrProbeCleanup),
			want: []string{readinessBlobCleanupFailed},
		},
		{
			name: "access denied plus cleanup",
			err:  errors.Join(blob.ErrAccessDenied, blob.ErrProbeCleanup),
			want: []string{readinessBlobAccessDenied, readinessBlobCleanupFailed},
		},
		{
			name: "unavailable plus cleanup",
			err:  errors.Join(blob.ErrUnavailable, blob.ErrProbeCleanup),
			want: []string{readinessBlobUnavailable, readinessBlobCleanupFailed},
		},
		{
			name: "cleanup with deadline",
			err:  errors.Join(blob.ErrProbeCleanup, context.DeadlineExceeded),
			want: []string{readinessBlobCleanupFailed},
		},
		{
			name: "generic error preserves existing message",
			err:  errors.New("s3 host down"),
			want: []string{readinessBlobUnavailable},
		},
		{
			name: "deadline is not unreachable",
			err:  context.DeadlineExceeded,
			want: nil,
		},
		{
			name: "cancellation is not unreachable",
			err:  context.Canceled,
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := blobReadinessMessages(tt.err)
			if !slices.Equal(got, tt.want) {
				t.Errorf("blobReadinessMessages(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestBlobReadinessDiagnosticsDoNotLeakWrappedDetails(t *testing.T) {
	secret := "aws-secret-access-key-and-bucket"
	err := fmt.Errorf("%s: %w", secret, blob.ErrAccessDenied)

	messages := blobReadinessMessages(err)
	joined := strings.Join(messages, " ")
	if strings.Contains(joined, secret) {
		t.Errorf("readiness diagnostics leak wrapped details: %v", messages)
	}
	if !slices.Equal(messages, []string{readinessBlobAccessDenied}) {
		t.Errorf("messages = %v, want fixed access-denied diagnostic", messages)
	}
}

func TestReadinessContextHelpers(t *testing.T) {
	timedOut, canceled := readinessContextFailure(nil)
	if timedOut || canceled {
		t.Errorf("nil error = timedOut:%v canceled:%v, want false false", timedOut, canceled)
	}

	timedOut, canceled = readinessContextFailure(errors.Join(context.DeadlineExceeded, context.Canceled))
	if !timedOut || !canceled {
		t.Errorf("joined context errors = timedOut:%v canceled:%v, want true true", timedOut, canceled)
	}

	if got := readinessContextMessage(nil, false, false); got != readinessTimedOut {
		t.Errorf("empty context message = %q, want %q", got, readinessTimedOut)
	}
	if got := readinessContextMessage(context.DeadlineExceeded, false, true); got != readinessTimedOut {
		t.Errorf("deadline should win over a sibling cancellation: %q", got)
	}
	if got := readinessContextMessage(nil, false, true); got != readinessCanceled {
		t.Errorf("canceled flag = %q, want %q", got, readinessCanceled)
	}

	if got := readinessPanicMessage(readinessCheck(99)); got != "readiness check failed" {
		t.Errorf("unknown check panic message = %q", got)
	}
}

func TestRunReadinessCheckUnknownKind(t *testing.T) {
	results := make(chan readinessResult, 1)
	h := &handler{}
	h.runReadinessCheck(context.Background(), results, readinessCheck(99))

	result := <-results
	if result.check != readinessCheck(99) {
		t.Errorf("check = %v, want 99", result.check)
	}
	if len(result.messages) != 0 || result.timedOut || result.canceled {
		t.Errorf("unknown check result = %+v, want empty success", result)
	}
}

func TestCollectReadinessResultsDrainsBufferedFailuresAfterContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	results := make(chan readinessResult, 2)
	results <- readinessResult{check: readinessDatabase, messages: []string{readinessPostgresUnavailable}}
	results <- readinessResult{check: readinessBlobStore, messages: []string{readinessBlobUnavailable}}

	collected := collectReadinessResults(ctx, results, 3)

	if len(collected) != 2 {
		t.Fatalf("collected %d results, want 2 buffered failures", len(collected))
	}
	if got := collected[readinessDatabase].messages; !slices.Equal(got, []string{readinessPostgresUnavailable}) {
		t.Errorf("database messages = %v, want real failure preserved", got)
	}
	if got := collected[readinessBlobStore].messages; !slices.Equal(got, []string{readinessBlobUnavailable}) {
		t.Errorf("blob messages = %v, want real failure preserved", got)
	}
}

func TestCollectReadinessResultsReturnsIncompleteWhenContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	collected := collectReadinessResults(ctx, make(chan readinessResult), 2)
	if len(collected) != 0 {
		t.Errorf("collected = %v, want empty incomplete result", collected)
	}
}

func TestRunReadinessCheckDoesNotStartAfterContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	results := make(chan readinessResult, 1)
	h := &handler{}
	h.runReadinessCheck(ctx, results, readinessDatabase)

	result := <-results
	if !result.canceled {
		t.Errorf("canceled context result = %+v, want canceled marker", result)
	}
	if len(result.messages) != 0 {
		t.Errorf("canceled context should not call dependencies or add messages: %v", result.messages)
	}
}
