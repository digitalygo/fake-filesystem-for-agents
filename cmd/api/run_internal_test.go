package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/httpserver"
)

func TestRun_ConfigValidationError(t *testing.T) {
	saved := saveRunEnv()
	defer restoreRunEnv(saved)
	os.Unsetenv("HTTP_PORT")
	os.Unsetenv("POSTGRES_DSN")
	os.Unsetenv("S3_ENDPOINT")
	os.Unsetenv("S3_ACCESS_KEY_ID")
	os.Unsetenv("S3_SECRET_ACCESS_KEY")
	os.Unsetenv("S3_BUCKET")
	os.Unsetenv("S3_KEY_PREFIX")
	os.Unsetenv("S3_REGION")

	rc := run()
	if rc != 1 {
		t.Errorf("expected exit code 1, got %d", rc)
	}
}

func TestRun_InvalidReadinessTimeoutFailsBeforeConnections(t *testing.T) {
	origDB := dbConnectFn
	origBlob := blobStoreFn
	defer func() {
		dbConnectFn = origDB
		blobStoreFn = origBlob
	}()

	dbCalled := false
	blobCalled := false
	dbConnectFn = func(context.Context, string) (*db.Pool, error) {
		dbCalled = true
		return &db.Pool{}, nil
	}
	blobStoreFn = func(context.Context, blob.S3Config) (blob.Store, error) {
		blobCalled = true
		return &stubStore{}, nil
	}

	saved := saveRunEnv()
	defer restoreRunEnv(saved)
	os.Setenv("READINESS_TIMEOUT", "0s")

	rc := run()
	if rc != 1 {
		t.Errorf("expected exit code 1 for invalid readiness timeout, got %d", rc)
	}
	if dbCalled {
		t.Error("database connection started before config validation")
	}
	if blobCalled {
		t.Error("blob store init started before config validation")
	}
}

func TestRun_DBConnectError(t *testing.T) {
	origDB := dbConnectFn
	defer func() { dbConnectFn = origDB }()
	dbConnectFn = func(ctx context.Context, dsn string) (*db.Pool, error) {
		return nil, context.DeadlineExceeded
	}

	saved := saveRunEnv()
	defer restoreRunEnv(saved)

	rc := run()
	if rc != 1 {
		t.Errorf("expected exit code 1 for db error, got %d", rc)
	}
}

func TestRun_BlobStoreError(t *testing.T) {
	origDB := dbConnectFn
	origBlob := blobStoreFn
	defer func() {
		dbConnectFn = origDB
		blobStoreFn = origBlob
	}()
	dbConnectFn = func(ctx context.Context, dsn string) (*db.Pool, error) {
		return &db.Pool{}, nil
	}
	blobStoreFn = func(ctx context.Context, cfg blob.S3Config) (blob.Store, error) {
		return nil, context.DeadlineExceeded
	}

	saved := saveRunEnv()
	defer restoreRunEnv(saved)

	rc := run()
	if rc != 1 {
		t.Errorf("expected exit code 1 for blob error, got %d", rc)
	}
}

func TestRun_Success(t *testing.T) {
	origDB := dbConnectFn
	origBlob := blobStoreFn
	origNotif := notifySigFn
	origListen := listenServeFn
	defer func() {
		dbConnectFn = origDB
		blobStoreFn = origBlob
		notifySigFn = origNotif
		listenServeFn = origListen
	}()

	dbConnectFn = func(ctx context.Context, dsn string) (*db.Pool, error) {
		return &db.Pool{}, nil // nil-safe Close prevents panic
	}
	blobStoreFn = func(ctx context.Context, cfg blob.S3Config) (blob.Store, error) {
		return &stubStore{}, nil
	}
	notifySigFn = func(ch chan<- os.Signal, sig ...os.Signal) {
		go func() { ch <- os.Interrupt }()
	}
	listenServeFn = func(srv *httpserver.Server, ctx context.Context) error {
		<-ctx.Done()
		return http.ErrServerClosed
	}

	saved := saveRunEnv()
	defer restoreRunEnv(saved)

	rc := run()
	if rc != 0 {
		t.Errorf("expected exit code 0, got %d", rc)
	}
}

func TestRun_WiresPrefixIntoBlobStore(t *testing.T) {
	origDB := dbConnectFn
	origBlob := blobStoreFn
	origNotif := notifySigFn
	origListen := listenServeFn
	defer func() {
		dbConnectFn = origDB
		blobStoreFn = origBlob
		notifySigFn = origNotif
		listenServeFn = origListen
	}()

	dbConnectFn = func(ctx context.Context, dsn string) (*db.Pool, error) {
		return &db.Pool{}, nil
	}
	var captured blob.S3Config
	blobStoreFn = func(ctx context.Context, cfg blob.S3Config) (blob.Store, error) {
		captured = cfg
		return &stubStore{}, nil
	}
	notifySigFn = func(ch chan<- os.Signal, sig ...os.Signal) {
		go func() { ch <- os.Interrupt }()
	}
	listenServeFn = func(srv *httpserver.Server, ctx context.Context) error {
		<-ctx.Done()
		return http.ErrServerClosed
	}

	saved := saveRunEnv()
	defer restoreRunEnv(saved)

	rc := run()
	if rc != 0 {
		t.Fatalf("expected exit code 0, got %d", rc)
	}
	if captured.Prefix != "vfs/local" {
		t.Errorf("blob store should receive the configured prefix, got %q", captured.Prefix)
	}
}

func TestRun_SuccessArchiveEnabled(t *testing.T) {
	origDB := dbConnectFn
	origBlob := blobStoreFn
	origNotif := notifySigFn
	origListen := listenServeFn
	defer func() {
		dbConnectFn = origDB
		blobStoreFn = origBlob
		notifySigFn = origNotif
		listenServeFn = origListen
	}()

	dbConnectFn = func(ctx context.Context, dsn string) (*db.Pool, error) {
		return &db.Pool{}, nil
	}
	blobStoreFn = func(ctx context.Context, cfg blob.S3Config) (blob.Store, error) {
		return &stubStore{}, nil
	}
	notifySigFn = func(ch chan<- os.Signal, sig ...os.Signal) {
		go func() { ch <- os.Interrupt }()
	}
	listenServeFn = func(srv *httpserver.Server, ctx context.Context) error {
		<-ctx.Done()
		return http.ErrServerClosed
	}

	saved := saveRunEnv()
	os.Setenv("ARCHIVE_JOBS_ENABLED", "true")
	defer restoreRunEnv(saved)

	rc := run()
	if rc != 0 {
		t.Errorf("expected exit code 0, got %d", rc)
	}
}

func TestRun_ListenError(t *testing.T) {
	origDB := dbConnectFn
	origBlob := blobStoreFn
	origListen := listenServeFn
	defer func() {
		dbConnectFn = origDB
		blobStoreFn = origBlob
		listenServeFn = origListen
	}()

	dbConnectFn = func(ctx context.Context, dsn string) (*db.Pool, error) {
		return &db.Pool{}, nil
	}
	blobStoreFn = func(ctx context.Context, cfg blob.S3Config) (blob.Store, error) {
		return &stubStore{}, nil
	}
	listenServeFn = func(srv *httpserver.Server, ctx context.Context) error {
		return http.ErrServerClosed
	}

	saved := saveRunEnv()
	defer restoreRunEnv(saved)

	rc := run()
	if rc != 0 {
		t.Errorf("expected exit code 0 for ErrServerClosed, got %d", rc)
	}
}

// stubStore is a minimal blob.Store for testing run() wiring.
type stubStore struct{}

func (s *stubStore) TempUpload(_ context.Context, _ io.Reader, _ int64) (string, error) {
	return "", nil
}
func (s *stubStore) CommitTemp(_ context.Context, _ string) (string, error)      { return "", nil }
func (s *stubStore) AbortTemp(_ context.Context, _ string) error                 { return nil }
func (s *stubStore) Open(_ context.Context, _ string) (io.ReadCloser, error)     { return nil, nil }
func (s *stubStore) Delete(_ context.Context, _ string) error                    { return nil }
func (s *stubStore) Ping(_ context.Context) error                                { return nil }
func (s *stubStore) Put(_ context.Context, _ io.Reader, _ int64) (string, error) { return "", nil }
func (s *stubStore) Get(_ context.Context, _ string) (io.ReadCloser, error)      { return nil, nil }

func saveRunEnv() map[string]string {
	vars := []string{"HTTP_PORT", "POSTGRES_DSN", "S3_ENDPOINT", "S3_ACCESS_KEY_ID",
		"S3_SECRET_ACCESS_KEY", "S3_BUCKET", "S3_KEY_PREFIX", "S3_REGION", "ARCHIVE_JOBS_ENABLED",
		"READINESS_TIMEOUT"}
	saved := make(map[string]string)
	for _, k := range vars {
		saved[k] = os.Getenv(k)
	}
	os.Setenv("HTTP_PORT", "8080")
	os.Setenv("POSTGRES_DSN", "postgres://u:p@localhost:5432/db")
	os.Setenv("S3_ENDPOINT", "http://localhost:9000")
	os.Setenv("S3_ACCESS_KEY_ID", "ak")
	os.Setenv("S3_SECRET_ACCESS_KEY", "sk")
	os.Setenv("S3_BUCKET", "b")
	os.Setenv("S3_KEY_PREFIX", "vfs/local")
	os.Setenv("S3_REGION", "us-east-1")
	os.Setenv("READINESS_TIMEOUT", "15s")
	return saved
}

func restoreRunEnv(saved map[string]string) {
	for k, v := range saved {
		if v == "" {
			os.Unsetenv(k)
		} else {
			os.Setenv(k, v)
		}
	}
}
