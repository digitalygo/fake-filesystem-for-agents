// Package blob defines the blob storage abstraction for binary payloads.
// Plan 2: explicit temp upload → commit/abort lifecycle with content-addressed keys.
package blob

import (
	"context"
	"errors"
	"io"
)

var (
	// ErrNotFound reports a missing blob object or bucket.
	ErrNotFound = errors.New("blob: object not found")
	// ErrAccessDenied reports an S3 request rejected with HTTP 401 or 403.
	// It does not assert an IAM policy as the root cause.
	ErrAccessDenied = errors.New("blob: access denied")
	// ErrUnavailable reports a retryable storage failure: a 5xx response,
	// throttling, or a transport failure.
	ErrUnavailable = errors.New("blob: storage unavailable")
	// ErrProbeCleanup marks a readiness probe whose write succeeded but whose
	// cleanup failed. It is combined with a safe cause such as ErrAccessDenied,
	// ErrUnavailable, ErrNotFound, or a context cancellation error.
	ErrProbeCleanup = errors.New("blob: probe cleanup failed")

	ErrInvalidArgument = errors.New("blob: invalid argument")
)

type Store interface {
	TempUpload(ctx context.Context, data io.Reader, size int64) (tempToken string, err error)

	CommitTemp(ctx context.Context, tempToken string) (key string, err error)

	AbortTemp(ctx context.Context, tempToken string) error

	Open(ctx context.Context, key string) (io.ReadCloser, error)

	Delete(ctx context.Context, key string) error

	Ping(ctx context.Context) error

	Put(ctx context.Context, data io.Reader, size int64) (key string, err error)

	Get(ctx context.Context, key string) (io.ReadCloser, error)
}
