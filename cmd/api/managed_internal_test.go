package main

import (
	"context"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
)

func TestRun_InvalidManagedCredentialsFailsClosed(t *testing.T) {
	origDB, origBlob := dbConnectFn, blobStoreFn
	defer func() { dbConnectFn = origDB; blobStoreFn = origBlob }()
	dbConnectFn = func(context.Context, string) (*db.Pool, error) { return &db.Pool{}, nil }
	blobStoreFn = func(context.Context, blob.S3Config) (blob.Store, error) { return &stubStore{}, nil }
	saved := saveRunEnv()
	defer restoreRunEnv(saved)
	t.Setenv("FFS_MANAGED_CREDENTIALS", `[{"token":"must-not-be-accepted"}]`)
	if rc := run(); rc != 1 {
		t.Fatalf("invalid managed credential configuration started server: %d", rc)
	}
}
