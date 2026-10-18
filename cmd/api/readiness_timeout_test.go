package main

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestReadyzAllSlowDependenciesShareOneBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 100 * time.Millisecond
		startedDB := make(chan struct{}, 1)
		startedBlob := make(chan struct{}, 1)
		startedConverter := make(chan struct{}, 1)

		repo := newReadyzRepo()
		repo.pingFn = func(ctx context.Context) error {
			startedDB <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		store := newReadyzBlob()
		store.pingFn = func(ctx context.Context) error {
			startedBlob <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		conv := newReadyzConverter()
		conv.pingFn = func(ctx context.Context) error {
			startedConverter <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}

		h := newReadyzHandler(repo, store, conv, budget)
		start := time.Now()
		rec := serveReadyz(context.Background(), h)
		elapsed := time.Since(start)

		if elapsed != budget {
			t.Errorf("elapsed = %v, want one shared budget %v", elapsed, budget)
		}
		if len(startedDB) != 1 || len(startedBlob) != 1 || len(startedConverter) != 1 {
			t.Errorf("checks did not all start concurrently: db=%d blob=%d converter=%d",
				len(startedDB), len(startedBlob), len(startedConverter))
		}
		if repo.rootCalls.Load() != 0 {
			t.Errorf("Root called %d times after ping timed out, want 0", repo.rootCalls.Load())
		}
		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessTimedOut}) {
			t.Errorf("errors = %v, want only the timeout diagnostic", body.Errors)
		}
	})
}

func TestReadyzHealthyConverterWhileBlobUsesBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 80 * time.Millisecond
		startedBlob := make(chan struct{}, 1)

		repo := newReadyzRepo()
		store := newReadyzBlob()
		store.pingFn = func(ctx context.Context) error {
			startedBlob <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		conv := newReadyzConverter()
		conv.pingFn = func(context.Context) error { return nil }

		h := newReadyzHandler(repo, store, conv, budget)
		start := time.Now()
		rec := serveReadyz(context.Background(), h)
		elapsed := time.Since(start)

		if elapsed != budget {
			t.Errorf("elapsed = %v, want %v", elapsed, budget)
		}
		if len(startedBlob) != 1 {
			t.Error("blob check did not start")
		}
		if conv.pingCalls.Load() != 1 {
			t.Errorf("converter ping calls = %d, want 1", conv.pingCalls.Load())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessTimedOut}) {
			t.Errorf("errors = %v, want only the timeout diagnostic", body.Errors)
		}
		if slices.Contains(body.Errors, readinessConverterUnavailable) {
			t.Errorf("healthy converter mislabeled unreachable: %v", body.Errors)
		}
	})
}

func TestReadyzMixedRealFailureAndTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 120 * time.Millisecond
		startedConverter := make(chan struct{}, 1)

		repo := newReadyzRepo()
		store := newReadyzBlob()
		store.pingFn = func(context.Context) error { return errors.New("s3 transport failed") }
		conv := newReadyzConverter()
		conv.pingFn = func(ctx context.Context) error {
			startedConverter <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}

		h := newReadyzHandler(repo, store, conv, budget)
		rec := serveReadyz(context.Background(), h)

		if len(startedConverter) != 1 {
			t.Error("converter check did not start")
		}
		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		body := decodeReadyz(t, rec)
		want := []string{readinessBlobUnavailable, readinessTimedOut}
		if !slices.Equal(body.Errors, want) {
			t.Errorf("errors = %v, want %v", body.Errors, want)
		}
		if slices.Contains(body.Errors, readinessConverterUnavailable) {
			t.Errorf("converter mislabeled unreachable after shared-budget timeout: %v", body.Errors)
		}
	})
}

func TestReadyzParentEarlierDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const parentBudget = 75 * time.Millisecond
		started := make(chan struct{}, 3)

		repo := newReadyzRepo()
		repo.pingFn = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		store := newReadyzBlob()
		store.pingFn = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		conv := newReadyzConverter()
		conv.pingFn = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}

		parent, cancel := context.WithTimeout(context.Background(), parentBudget)
		defer cancel()

		h := newReadyzHandler(repo, store, conv, time.Hour)
		start := time.Now()
		rec := serveReadyz(parent, h)
		elapsed := time.Since(start)

		if elapsed != parentBudget {
			t.Errorf("elapsed = %v, want parent deadline %v", elapsed, parentBudget)
		}
		if len(started) != 3 {
			t.Errorf("started checks = %d, want 3", len(started))
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessTimedOut}) {
			t.Errorf("errors = %v, want timeout diagnostic", body.Errors)
		}
	})
}

func TestReadyzParentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 3)

		repo := newReadyzRepo()
		repo.pingFn = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		store := newReadyzBlob()
		store.pingFn = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		conv := newReadyzConverter()
		conv.pingFn = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}

		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-started
			<-started
			<-started
			cancel()
		}()

		h := newReadyzHandler(repo, store, conv, time.Hour)
		rec := serveReadyz(parent, h)

		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessCanceled}) {
			t.Errorf("errors = %v, want cancellation diagnostic", body.Errors)
		}
		if slices.Contains(body.Errors, readinessTimedOut) {
			t.Errorf("cancellation mislabeled as timeout: %v", body.Errors)
		}
	})
}

func TestReadyzRootNotCalledWhenBudgetExhaustedAfterPing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 50 * time.Millisecond

		repo := newReadyzRepo()
		repo.pingFn = func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}
		h := newReadyzHandler(repo, newReadyzBlob(), newReadyzConverter(), budget)

		rec := serveReadyz(context.Background(), h)
		if repo.pingCalls.Load() != 1 {
			t.Errorf("ping calls = %d, want 1", repo.pingCalls.Load())
		}
		if repo.rootCalls.Load() != 0 {
			t.Errorf("Root calls = %d, want 0 after exhausted budget", repo.rootCalls.Load())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessTimedOut}) {
			t.Errorf("errors = %v, want timeout diagnostic", body.Errors)
		}
	})
}

func TestReadyzRootTimeoutIsNotLTREEFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 60 * time.Millisecond
		rootStarted := make(chan struct{}, 1)

		repo := newReadyzRepo()
		repo.pingFn = func(context.Context) error { return nil }
		repo.rootFn = func(ctx context.Context) (*repository.VFSNode, error) {
			rootStarted <- struct{}{}
			<-ctx.Done()
			return nil, fmt.Errorf("root query: %w", ctx.Err())
		}
		h := newReadyzHandler(repo, newReadyzBlob(), newReadyzConverter(), budget)

		start := time.Now()
		rec := serveReadyz(context.Background(), h)
		elapsed := time.Since(start)

		if len(rootStarted) != 1 {
			t.Errorf("root check did not start")
		}
		if elapsed != budget {
			t.Errorf("elapsed = %v, want %v", elapsed, budget)
		}
		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessTimedOut}) {
			t.Errorf("errors = %v, want timeout diagnostic", body.Errors)
		}
		if slices.Contains(body.Errors, readinessLTREEUnavailable) {
			t.Errorf("root timeout mislabeled as ltree failure: %v", body.Errors)
		}
	})
}

func TestReadyzRootCancellationIsNotLTREEFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rootStarted := make(chan struct{}, 1)

		repo := newReadyzRepo()
		repo.pingFn = func(context.Context) error { return nil }
		repo.rootFn = func(ctx context.Context) (*repository.VFSNode, error) {
			rootStarted <- struct{}{}
			<-ctx.Done()
			return nil, fmt.Errorf("root query: %w", ctx.Err())
		}
		h := newReadyzHandler(repo, newReadyzBlob(), newReadyzConverter(), time.Hour)

		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			done <- serveReadyz(parent, h)
		}()

		<-rootStarted
		cancel()
		rec := <-done

		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessCanceled}) {
			t.Errorf("errors = %v, want cancellation diagnostic", body.Errors)
		}
		if slices.Contains(body.Errors, readinessLTREEUnavailable) {
			t.Errorf("root cancellation mislabeled as ltree failure: %v", body.Errors)
		}
		if slices.Contains(body.Errors, readinessTimedOut) {
			t.Errorf("root cancellation mislabeled as timeout: %v", body.Errors)
		}
	})
}

func TestReadyzIgnoresLateResultFromUncancelableDependency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 40 * time.Millisecond
		started := make(chan struct{}, 1)
		release := make(chan struct{})

		repo := newReadyzRepo()
		store := newReadyzBlob()
		store.pingFn = func(context.Context) error {
			started <- struct{}{}
			<-release
			return errors.New("late storage failure")
		}
		h := newReadyzHandler(repo, store, newReadyzConverter(), budget)

		done := make(chan *httptest.ResponseRecorder, 1)
		start := time.Now()
		go func() {
			done <- serveReadyz(context.Background(), h)
		}()

		<-started
		rec := <-done
		elapsed := time.Since(start)
		close(release)

		if elapsed != budget {
			t.Errorf("response waited %v for an uncancelable dependency, want %v", elapsed, budget)
		}
		if rec.Code != 503 {
			t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
		}
		body := decodeReadyz(t, rec)
		if !slices.Equal(body.Errors, []string{readinessTimedOut}) {
			t.Errorf("errors = %v, want timeout diagnostic before the late result", body.Errors)
		}
	})
}

func TestReadyzSlowDependenciesCompleteInsideSharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 100 * time.Millisecond

		repo := newReadyzRepo()
		repo.pingFn = func(context.Context) error {
			time.Sleep(60 * time.Millisecond)
			return nil
		}
		repo.rootFn = func(ctx context.Context) (*repository.VFSNode, error) {
			time.Sleep(20 * time.Millisecond)
			return repo.hRepo.Root(ctx)
		}
		store := newReadyzBlob()
		store.pingFn = func(context.Context) error {
			time.Sleep(70 * time.Millisecond)
			return nil
		}
		conv := newReadyzConverter()
		conv.pingFn = func(context.Context) error {
			time.Sleep(50 * time.Millisecond)
			return nil
		}

		h := newReadyzHandler(repo, store, conv, budget)
		start := time.Now()
		rec := serveReadyz(context.Background(), h)
		elapsed := time.Since(start)

		if elapsed != 80*time.Millisecond {
			t.Errorf("elapsed = %v, want concurrent completion at 80ms", elapsed)
		}
		if rec.Code != 200 {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Body.String(); got != `{"status":"ready"}` {
			t.Errorf("body = %q, want exact ready body", got)
		}
	})
}
