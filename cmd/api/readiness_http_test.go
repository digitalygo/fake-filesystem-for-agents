package main

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

func TestReadyzAlreadyDoneContextSkipsDependencies(t *testing.T) {
	tests := []struct {
		name   string
		parent func() (context.Context, context.CancelFunc)
		want   string
	}{
		{
			name: "already canceled",
			parent: func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx, cancel
			},
			want: readinessCanceled,
		},
		{
			name: "already expired deadline",
			parent: func() (context.Context, context.CancelFunc) {
				return context.WithDeadline(context.Background(), time.Now().Add(-time.Minute))
			},
			want: readinessTimedOut,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newReadyzRepo()
			store := newReadyzBlob()
			conv := newReadyzConverter()
			h := newReadyzHandler(repo, store, conv, time.Second)

			parent, cancel := tt.parent()
			defer cancel()
			rec := serveReadyz(parent, h)

			if rec.Code != 503 {
				t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
			}
			if repo.pingCalls.Load() != 0 || store.pingCalls.Load() != 0 || conv.pingCalls.Load() != 0 {
				t.Errorf("dependencies called on already-done context: repo=%d blob=%d converter=%d",
					repo.pingCalls.Load(), store.pingCalls.Load(), conv.pingCalls.Load())
			}
			if repo.rootCalls.Load() != 0 {
				t.Errorf("Root calls = %d, want 0", repo.rootCalls.Load())
			}
			body := decodeReadyz(t, rec)
			if !slices.Equal(body.Errors, []string{tt.want}) {
				t.Errorf("errors = %v, want [%s]", body.Errors, tt.want)
			}
		})
	}
}

func TestReadyzErrorsUseFixedDependencyOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		startedDB := make(chan struct{})
		startedBlob := make(chan struct{})
		startedConverter := make(chan struct{})
		releaseDB := make(chan struct{})
		releaseBlob := make(chan struct{})
		releaseConverter := make(chan struct{})

		repo := newReadyzRepo()
		repo.pingFn = func(context.Context) error {
			startedDB <- struct{}{}
			<-releaseDB
			return errors.New("postgres details")
		}
		store := newReadyzBlob()
		store.pingFn = func(context.Context) error {
			startedBlob <- struct{}{}
			<-releaseBlob
			return fmt.Errorf("aws internal detail: %w", blob.ErrAccessDenied)
		}
		conv := newReadyzConverter()
		conv.pingFn = func(context.Context) error {
			startedConverter <- struct{}{}
			<-releaseConverter
			return errors.New("converter details")
		}

		h := newReadyzHandler(repo, store, conv, time.Second)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			done <- serveReadyz(context.Background(), h)
		}()

		<-startedDB
		<-startedBlob
		<-startedConverter

		// Complete in reverse order; response ordering must stay fixed.
		close(releaseConverter)
		close(releaseBlob)
		close(releaseDB)
		rec := <-done

		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		if repo.rootCalls.Load() != 0 {
			t.Errorf("Root calls = %d after failed ping, want 0", repo.rootCalls.Load())
		}
		body := decodeReadyz(t, rec)
		want := []string{
			readinessPostgresUnavailable,
			readinessBlobAccessDenied,
			readinessConverterUnavailable,
		}
		if !slices.Equal(body.Errors, want) {
			t.Errorf("errors = %v, want fixed order %v", body.Errors, want)
		}
		if strings.Contains(rec.Body.String(), "aws internal detail") {
			t.Errorf("readiness body leaks dependency detail: %s", rec.Body.String())
		}
	})
}

func TestReadyzPanicRecovery(t *testing.T) {
	tests := []struct {
		name       string
		panicCheck readinessCheck
		want       string
	}{
		{name: "database panic", panicCheck: readinessDatabase, want: "database readiness check failed"},
		{name: "blob panic", panicCheck: readinessBlobStore, want: "blob storage readiness check failed"},
		{name: "converter panic", panicCheck: readinessConverter, want: "converter readiness check failed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newReadyzRepo()
			store := newReadyzBlob()
			conv := newReadyzConverter()
			panicValue := "raw-panic-detail"

			switch tt.panicCheck {
			case readinessDatabase:
				repo.pingFn = func(context.Context) error { panic(panicValue) }
			case readinessBlobStore:
				store.pingFn = func(context.Context) error { panic(panicValue) }
			case readinessConverter:
				conv.pingFn = func(context.Context) error { panic(panicValue) }
			}

			h := newReadyzHandler(repo, store, conv, time.Second)
			rec := serveReadyz(context.Background(), h)

			if rec.Code != 503 {
				t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
			}
			body := decodeReadyz(t, rec)
			if !slices.Equal(body.Errors, []string{tt.want}) {
				t.Errorf("errors = %v, want %v", body.Errors, tt.want)
			}
			if strings.Contains(rec.Body.String(), panicValue) || strings.Contains(rec.Body.String(), "panic") {
				t.Errorf("panic detail leaked into readiness body: %s", rec.Body.String())
			}
			if tt.panicCheck == readinessDatabase && repo.rootCalls.Load() != 0 {
				t.Errorf("Root calls = %d after database panic, want 0", repo.rootCalls.Load())
			}
		})
	}
}

func TestReadyzBlobAccessDeniedIsSafeAndNotReady(t *testing.T) {
	repo := newReadyzRepo()
	store := newReadyzBlob()
	store.pingFn = func(context.Context) error {
		return fmt.Errorf("bucket secret detail: %w", blob.ErrAccessDenied)
	}
	h := newReadyzHandler(repo, store, nil, time.Second)

	rec := serveReadyz(context.Background(), h)
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	body := decodeReadyz(t, rec)
	if !slices.Equal(body.Errors, []string{readinessBlobAccessDenied}) {
		t.Errorf("errors = %v, want fixed access-denied diagnostic", body.Errors)
	}
	if strings.Contains(rec.Body.String(), "bucket secret detail") {
		t.Errorf("readiness body leaks S3 detail: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "permission") {
		t.Errorf("readiness body implies a live permissions verdict: %s", rec.Body.String())
	}
}

func TestReadyzBlobCleanupWithContextFailureKeepsBothCategories(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		want  string
	}{
		{name: "wrapped deadline plus cleanup", cause: context.DeadlineExceeded, want: readinessTimedOut},
		{name: "wrapped cancellation plus cleanup", cause: context.Canceled, want: readinessCanceled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newReadyzRepo()
			store := newReadyzBlob()
			store.pingFn = func(context.Context) error {
				return errors.Join(
					fmt.Errorf("probe cleanup: %w", blob.ErrProbeCleanup),
					fmt.Errorf("transport: %w", tt.cause),
				)
			}
			h := newReadyzHandler(repo, store, newReadyzConverter(), time.Second)

			// The request context stays live; the context failure comes from the
			// dependency transport, not from the shared readiness budget.
			rec := serveReadyz(context.Background(), h)
			if rec.Code != 503 {
				t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
			}
			body := decodeReadyz(t, rec)
			want := []string{readinessBlobCleanupFailed, tt.want}
			if !slices.Equal(body.Errors, want) {
				t.Errorf("errors = %v, want %v", body.Errors, want)
			}
			if slices.Contains(body.Errors, readinessBlobUnavailable) {
				t.Errorf("cleanup plus context failure mislabeled as unreachable storage: %v", body.Errors)
			}
		})
	}
}

func TestReadyzBlobRealResponseStatusWithCleanupStaysReal(t *testing.T) {
	repo := newReadyzRepo()
	store := newReadyzBlob()
	store.pingFn = func(context.Context) error {
		return errors.Join(
			fmt.Errorf("probe write: %w", blob.ErrAccessDenied),
			fmt.Errorf("probe cleanup: %w", blob.ErrProbeCleanup),
		)
	}
	h := newReadyzHandler(repo, store, newReadyzConverter(), time.Second)

	rec := serveReadyz(context.Background(), h)
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	body := decodeReadyz(t, rec)
	want := []string{readinessBlobAccessDenied, readinessBlobCleanupFailed}
	if !slices.Equal(body.Errors, want) {
		t.Errorf("errors = %v, want real response status and cleanup %v", body.Errors, want)
	}
}

func TestReadyzBlobCleanupDiagnostics(t *testing.T) {
	repo := newReadyzRepo()
	store := newReadyzBlob()
	store.pingFn = func(context.Context) error {
		return errors.Join(blob.ErrUnavailable, blob.ErrProbeCleanup)
	}
	h := newReadyzHandler(repo, store, nil, time.Second)

	rec := serveReadyz(context.Background(), h)
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	body := decodeReadyz(t, rec)
	want := []string{readinessBlobUnavailable, readinessBlobCleanupFailed}
	if !slices.Equal(body.Errors, want) {
		t.Errorf("errors = %v, want %v", body.Errors, want)
	}
}
