package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/config"
)

// Fixed readiness diagnostics. Dependency errors are never echoed: callers
// only see these stable category messages.
const (
	readinessPostgresUnavailable  = "postgres unreachable"
	readinessLTREEUnavailable     = "ltree persistence not ready"
	readinessBlobUnavailable      = "blob storage unreachable"
	readinessBlobAccessDenied     = "blob storage access denied"
	readinessBlobCleanupFailed    = "blob storage probe cleanup failed"
	readinessConverterUnavailable = "converter unreachable"
	readinessTimedOut             = "readiness check timed out"
	readinessCanceled             = "readiness check canceled"
)

type readinessCheck int

const (
	readinessDatabase readinessCheck = iota
	readinessBlobStore
	readinessConverter
)

type readinessResult struct {
	check    readinessCheck
	messages []string
	timedOut bool
	canceled bool
}

// readyz reports whether the API can serve traffic. Every dependency group
// runs concurrently under one total budget derived from the request context.
// The response is written even when a dependency ignores cancellation; known
// failures that arrive before the budget expires are preserved.
func (h *handler) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.readinessBudget())
	defer cancel()

	if err := ctx.Err(); err != nil {
		writeReadinessResponse(w, []string{readinessContextMessage(err, false, false)})
		return
	}

	checks := []readinessCheck{readinessDatabase, readinessBlobStore}
	if h.converter != nil {
		checks = append(checks, readinessConverter)
	}

	results := make(chan readinessResult, len(checks))
	for _, check := range checks {
		go h.runReadinessCheck(ctx, results, check)
	}

	collected := collectReadinessResults(ctx, results, len(checks))

	messages := make([]string, 0, len(checks)+1)
	incomplete := false
	sawTimeout := false
	sawCanceled := false
	for _, check := range checks {
		result, ok := collected[check]
		if !ok {
			incomplete = true
			continue
		}
		messages = append(messages, result.messages...)
		sawTimeout = sawTimeout || result.timedOut
		sawCanceled = sawCanceled || result.canceled
	}

	if err := ctx.Err(); err != nil {
		incomplete = true
	}

	// A timed-out or canceled shared context always means not ready, even when
	// every check happened to report success before the deadline fired.
	if incomplete || sawTimeout || sawCanceled {
		messages = append(messages, readinessContextMessage(ctx.Err(), sawTimeout, sawCanceled))
	}

	writeReadinessResponse(w, messages)
}

func (h *handler) runReadinessCheck(ctx context.Context, results chan<- readinessResult, check readinessCheck) {
	result := readinessResult{check: check}
	defer func() {
		if recover() != nil {
			result = readinessResult{check: check, messages: []string{readinessPanicMessage(check)}}
		}
		results <- result
	}()

	// Do not start a dependency call after the shared budget is already gone.
	if err := ctx.Err(); err != nil {
		result.timedOut, result.canceled = readinessContextFailure(err)
		return
	}

	switch check {
	case readinessDatabase:
		result = h.checkDatabaseReadiness(ctx)
	case readinessBlobStore:
		result = h.checkBlobReadiness(ctx)
	case readinessConverter:
		result = h.checkConverterReadiness(ctx)
	}
}

func (h *handler) checkDatabaseReadiness(ctx context.Context) readinessResult {
	result := readinessResult{check: readinessDatabase}

	if err := h.repo.Ping(ctx); err != nil {
		if timedOut, canceled := readinessContextFailure(err); timedOut || canceled {
			result.timedOut, result.canceled = timedOut, canceled
			return result
		}
		result.messages = []string{readinessPostgresUnavailable}
		return result
	}

	// Root is a downstream check: only run it when the ping succeeded and the
	// shared budget is still usable.
	if err := ctx.Err(); err != nil {
		result.timedOut, result.canceled = readinessContextFailure(err)
		return result
	}

	root, err := h.repo.Root(ctx)
	if err != nil {
		// Root can consume the shared budget, and a canceled parent can surface
		// through the query as a wrapped context error. That is a timeout or
		// cancellation, not evidence that ltree persistence is broken.
		if timedOut, canceled := readinessContextFailure(err); timedOut || canceled {
			result.timedOut, result.canceled = timedOut, canceled
			return result
		}
		result.messages = []string{readinessLTREEUnavailable}
		return result
	}
	if root == nil {
		result.messages = []string{readinessLTREEUnavailable}
		return result
	}

	return result
}

func (h *handler) checkBlobReadiness(ctx context.Context) readinessResult {
	result := readinessResult{check: readinessBlobStore}

	err := h.blob.Ping(ctx)
	if err == nil {
		return result
	}

	// An internal transport deadline can wrap a cleanup marker while the shared
	// request context is still live. Keep both categories so cleanup is not
	// hidden and the failure is not mislabeled as unreachable storage.
	result.timedOut, result.canceled = readinessContextFailure(err)
	if messages := blobReadinessMessages(err); len(messages) > 0 {
		result.messages = messages
		return result
	}
	return result
}

func (h *handler) checkConverterReadiness(ctx context.Context) readinessResult {
	result := readinessResult{check: readinessConverter}

	err := h.converter.Ping(ctx)
	if err == nil {
		return result
	}
	if timedOut, canceled := readinessContextFailure(err); timedOut || canceled {
		result.timedOut, result.canceled = timedOut, canceled
		return result
	}
	result.messages = []string{readinessConverterUnavailable}
	return result
}

func collectReadinessResults(ctx context.Context, results <-chan readinessResult, expected int) map[readinessCheck]readinessResult {
	collected := make(map[readinessCheck]readinessResult, expected)
	for len(collected) < expected {
		select {
		case result := <-results:
			collected[result.check] = result
		case <-ctx.Done():
			// Keep every result already available so real failures observed
			// before the deadline stay failures instead of becoming timeouts.
			for {
				select {
				case result := <-results:
					collected[result.check] = result
				default:
					return collected
				}
			}
		}
	}
	return collected
}

func blobReadinessMessages(err error) []string {
	messages := make([]string, 0, 2)

	switch {
	case errors.Is(err, blob.ErrAccessDenied):
		messages = append(messages, readinessBlobAccessDenied)
	case errors.Is(err, blob.ErrUnavailable), errors.Is(err, blob.ErrNotFound):
		messages = append(messages, readinessBlobUnavailable)
	}

	if errors.Is(err, blob.ErrProbeCleanup) {
		messages = append(messages, readinessBlobCleanupFailed)
	}
	if len(messages) > 0 {
		return messages
	}

	// Context failures are reported as timeout/cancellation by the caller, not
	// as an unreachable storage service.
	if timedOut, canceled := readinessContextFailure(err); timedOut || canceled {
		return nil
	}
	return []string{readinessBlobUnavailable}
}

func readinessContextFailure(err error) (timedOut, canceled bool) {
	if err == nil {
		return false, false
	}
	return errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled)
}

func readinessContextMessage(err error, timedOut, canceled bool) string {
	switch {
	case errors.Is(err, context.Canceled):
		return readinessCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return readinessTimedOut
	case canceled:
		return readinessCanceled
	default:
		return readinessTimedOut
	}
}

func readinessPanicMessage(check readinessCheck) string {
	switch check {
	case readinessDatabase:
		return "database readiness check failed"
	case readinessBlobStore:
		return "blob storage readiness check failed"
	case readinessConverter:
		return "converter readiness check failed"
	default:
		return "readiness check failed"
	}
}

func (h *handler) readinessBudget() time.Duration {
	if h.readinessTimeout <= 0 {
		return config.DefaultReadinessTimeout
	}
	return h.readinessTimeout
}

func writeReadinessResponse(w http.ResponseWriter, messages []string) {
	w.Header().Set("Content-Type", "application/json")
	if len(messages) == 0 {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"status":"ready"}`)
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "not ready",
		"errors": messages,
	})
}
