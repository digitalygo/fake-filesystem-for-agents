// Package blob defines the blob storage abstraction for binary payloads.
// Plan 1 bootstrap: interface only — real S3/MinIO adapter added in later plans.
package blob

import (
	"context"
	"io"
)

// Store is the interface for binary blob storage operations.
type Store interface {
	// Put stores data and returns a storage key.
	Put(ctx context.Context, data io.Reader, size int64) (key string, err error)

	// Get retrieves data for the given storage key.
	Get(ctx context.Context, key string) (io.ReadCloser, error)

	// Delete removes the blob identified by key.
	Delete(ctx context.Context, key string) error

	// Ping verifies the store is reachable.
	Ping(ctx context.Context) error
}
