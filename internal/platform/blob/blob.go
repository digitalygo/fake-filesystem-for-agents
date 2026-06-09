// Package blob defines the blob storage abstraction for binary payloads.
// Plan 2: explicit temp upload → commit/abort lifecycle with content-addressed keys.
package blob

import (
	"context"
	"errors"
	"io"
)

var (
	ErrNotFound        = errors.New("blob: object not found")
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
