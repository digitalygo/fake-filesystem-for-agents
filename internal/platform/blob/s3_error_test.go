package blob_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

type errorServer struct {
	statusCode int
}

func (e *errorServer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(e.statusCode)
}

func newErrorStore(t *testing.T, statusCode int) (blob.Store, func()) {
	t.Helper()
	srv := httptest.NewServer(&errorServer{statusCode: statusCode})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	store, err := blob.NewS3Store(ctx, blob.S3Config{
		Endpoint:     srv.URL,
		AccessKeyID:  "test-key",
		SecretKey:    "test-secret",
		Bucket:       "test-bucket",
		Region:       "us-east-1",
		UsePathStyle: true,
		Prefix:       testS3Prefix,
	})
	if err != nil {
		srv.Close()
		t.Fatalf("NewS3Store: %v", err)
	}

	return store, func() {
		srv.Close()
	}
}

func TestS3ConfigValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  blob.S3Config
	}{
		{"empty endpoint", blob.S3Config{Endpoint: "", Bucket: "b", Prefix: testS3Prefix}},
		{"empty bucket", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "", Prefix: testS3Prefix}},
		{"empty prefix", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: ""}},
		{"prefix with leading slash", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "/vfs/local"}},
		{"prefix with trailing slash", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "vfs/local/"}},
		{"prefix with repeated slash", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "vfs//local"}},
		{"prefix with uppercase", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "VFS/local"}},
		{"prefix with dots", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "vfs/../escape"}},
		{"prefix with whitespace", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "vfs local"}},
		{"prefix with percent encoding", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "vfs%2Flocal"}},
		{"prefix with hyphen start segment", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: "vfs/-local"}},
		{"prefix too long", blob.S3Config{Endpoint: "http://localhost:8333", Bucket: "b", Prefix: strings.Repeat("a", 129)}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := blob.NewS3Store(context.Background(), tt.cfg)
			if err == nil {
				t.Fatal("NewS3Store should reject invalid config")
			}
		})
	}
}

func TestS3ConfigAcceptsCanonicalPrefix(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(&errorServer{statusCode: http.StatusOK})
	defer srv.Close()

	for _, prefix := range []string{"vfs/alpha", "vfs/local", "a", "a-b/c-d"} {
		_, err := blob.NewS3Store(context.Background(), blob.S3Config{
			Endpoint:     srv.URL,
			AccessKeyID:  "k",
			SecretKey:    "s",
			Bucket:       "b",
			Region:       "us-east-1",
			UsePathStyle: true,
			Prefix:       prefix,
		})
		if err != nil {
			t.Errorf("NewS3Store with canonical prefix %q should succeed, got %v", prefix, err)
		}
	}
}

func TestGetDelegatesToOpen(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	content := []byte("get delegates to open")

	key, err := store.Put(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	rcGet, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer rcGet.Close()
	gotGet, _ := io.ReadAll(rcGet)

	rcOpen, err := store.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rcOpen.Close()
	gotOpen, _ := io.ReadAll(rcOpen)

	if !bytes.Equal(gotGet, gotOpen) {
		t.Error("Get and Open should return same content")
	}
}

func TestLargeBlobRoundTrip(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	content := bytes.Repeat([]byte("data"), 4096)

	key, err := store.Put(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	rc, err := store.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Error("round-trip content mismatch for large blob")
	}
}

func TestEmptyBlob(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()

	key, err := store.Put(ctx, bytes.NewReader(nil), 0)
	if err != nil {
		t.Fatalf("Put empty: %v", err)
	}

	rc, err := store.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("empty blob should be empty, got %d bytes", len(got))
	}
}

func TestStoreInterfaceCompliance(t *testing.T) {
	t.Parallel()

	mock := newMockS3Server()
	store, cleanup := newMockS3Store(t, mock)
	defer cleanup()

	var _ blob.Store = store
}

func TestMultipleTempUploadsThenCommitAll(t *testing.T) {
	t.Parallel()

	mock := newMockS3Server()
	store, cleanup := newMockS3Store(t, mock)
	defer cleanup()

	ctx := context.Background()
	contents := [][]byte{
		[]byte("first payload"),
		[]byte("second payload different"),
		[]byte("third"),
	}

	tokens := make([]string, len(contents))
	for i, c := range contents {
		tok, err := store.TempUpload(ctx, bytes.NewReader(c), int64(len(c)))
		if err != nil {
			t.Fatalf("TempUpload %d: %v", i, err)
		}
		tokens[i] = tok
	}

	keys := make([]string, len(tokens))
	for i, tok := range tokens {
		k, err := store.CommitTemp(ctx, tok)
		if err != nil {
			t.Fatalf("CommitTemp %d: %v", i, err)
		}
		keys[i] = k
	}

	for i, key := range keys {
		rc, err := store.Open(ctx, key)
		if err != nil {
			t.Fatalf("Open %d (key=%q): %v", i, key, err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if !bytes.Equal(got, contents[i]) {
			t.Errorf("content %d mismatch: got %q, want %q", i, string(got), string(contents[i]))
		}
	}
}

func TestTempUploadPutObjectError(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusInternalServerError)
	defer cleanup()

	ctx := context.Background()
	_, err := store.TempUpload(ctx, bytes.NewReader([]byte("data")), 4)
	if err == nil {
		t.Fatal("TempUpload should fail on server error")
	}
}

func TestAbortTempDeleteError(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusInternalServerError)
	defer cleanup()

	ctx := context.Background()
	err := store.AbortTemp(ctx, "tmp/"+strings.Repeat("a", 64)+"/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if err == nil {
		t.Fatal("AbortTemp should fail on server error")
	}
}

func TestDeleteError(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusInternalServerError)
	defer cleanup()

	ctx := context.Background()
	err := store.Delete(ctx, validHexKey())
	if err == nil {
		t.Fatal("Delete should fail on server error")
	}
}

func TestPingInternalError(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusInternalServerError)
	defer cleanup()

	ctx := context.Background()
	err := store.Ping(ctx)
	if err == nil {
		t.Fatal("Ping should fail on server error")
	}
}

// TestPingNotFoundError proves a missing bucket is still detected after the
// removal of HeadBucket: the probe write itself answers 404 (NoSuchBucket).
func TestPingNotFoundError(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusNotFound)
	defer cleanup()

	ctx := context.Background()
	err := store.Ping(ctx)
	if err == nil {
		t.Fatal("Ping against a missing bucket should fail")
	}
	if !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Ping should map the 404 probe write to ErrNotFound, got %v", err)
	}
}

func TestIsTransientServiceUnavailable(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusServiceUnavailable)
	defer cleanup()

	ctx := context.Background()
	err := store.Ping(ctx)
	if err == nil {
		t.Fatal("Ping should fail on 503")
	}
	// 503 is transient — retryTransient will retry and eventually fail
}
