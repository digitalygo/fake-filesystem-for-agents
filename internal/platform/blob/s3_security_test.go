package blob_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

func TestAbortTempRejectsNonTempKey(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()

	err := store.AbortTemp(ctx, "committed-key-without-tmp-prefix")
	if err == nil {
		t.Fatal("AbortTemp on non-temp key should fail")
	}
	if !errors.Is(err, blob.ErrInvalidArgument) {
		t.Errorf("AbortTemp should return ErrInvalidArgument, got %v", err)
	}
}

func TestAbortTempRejectsInvalidTokenFormat(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()

	tests := []struct {
		name  string
		token string
	}{
		{"no tmp prefix", "abc/def"},
		{"no separator", "tmp/noslash"},
		{"short hash", "tmp/short/upload"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := store.AbortTemp(ctx, tt.token)
			if err == nil {
				t.Fatal("AbortTemp should fail for invalid token")
			}
			if !errors.Is(err, blob.ErrInvalidArgument) {
				t.Errorf("AbortTemp should return ErrInvalidArgument, got %v", err)
			}
		})
	}
}

func TestPutCleanupOnCommitFailure(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	objects := make(map[string][]byte)
	copyCalled := false
	var deletedKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(path, "/", 2)
		if len(parts) < 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key := parts[1]

		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("x-amz-copy-source") != "" {
				copyCalled = true
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			mu.Lock()
			deletedKey = key
			delete(objects, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case http.MethodHead:
			mu.Lock()
			_, ok := objects[key]
			mu.Unlock()
			if ok {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	store, err := blob.NewS3Store(context.Background(), blob.S3Config{
		Endpoint:     srv.URL,
		AccessKeyID:  "test-key",
		SecretKey:    "test-secret",
		Bucket:       "test-bucket",
		Region:       "us-east-1",
		UsePathStyle: true,
		Prefix:       testS3Prefix,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	content := []byte("cleanup-test-data")
	_, err = store.Put(ctx, bytes.NewReader(content), int64(len(content)))
	if err == nil {
		t.Fatal("Put should fail when commit fails")
	}
	if !copyCalled {
		t.Error("CopyObject should have been called")
	}
	if deletedKey == "" {
		t.Error("AbortTemp should have been called to clean up temp object")
	}
	if !strings.HasPrefix(deletedKey, testS3Prefix+"/tmp/") {
		t.Errorf("deleted key should be a physical temp key under %s, got %q", testS3Prefix, deletedKey)
	}
}

func TestErrorsDoNotLeakInternals(t *testing.T) {
	t.Parallel()

	store, cleanup := newErrorStore(t, http.StatusInternalServerError)
	defer cleanup()

	ctx := context.Background()
	token := validTempToken()

	leakChecks := []struct {
		name string
		err  error
	}{
		{"TempUpload", func() error { _, e := store.TempUpload(ctx, bytes.NewReader([]byte("x")), 1); return e }()},
		{"CommitTemp", func() error { _, e := store.CommitTemp(ctx, token); return e }()},
		{"AbortTemp", func() error { return store.AbortTemp(ctx, token) }()},
		{"Open", func() error { _, e := store.Open(ctx, validHexKey()); return e }()},
		{"Get", func() error { _, e := store.Get(ctx, validHexKey()); return e }()},
		{"Delete", func() error { return store.Delete(ctx, validHexKey()) }()},
		{"Ping", func() error { return store.Ping(ctx) }()},
	}

	forbidden := []string{"test-bucket", "test-key", "test-secret", testS3Prefix, "PutObject", "CopyObject", "StatusCode", "RequestID", "HostID"}

	for _, lc := range leakChecks {
		lc := lc
		t.Run(lc.name, func(t *testing.T) {
			t.Parallel()
			if lc.err == nil {
				t.Skip("no error triggered")
				return
			}
			msg := lc.err.Error()
			for _, leaked := range forbidden {
				if strings.Contains(msg, leaked) {
					t.Errorf("error for %s leaks %q: %s", lc.name, leaked, msg)
				}
			}
			if strings.Contains(msg, token) {
				t.Errorf("error for %s leaks temp token: %s", lc.name, msg)
			}
		})
	}
}

func TestCommitTempPreservesSharedKeyOnTempDeleteFailure(t *testing.T) {
	t.Parallel()

	content := []byte("delete-failure-test")
	dstHash := sha256.Sum256(content)
	sharedKey := hex.EncodeToString(dstHash[:])
	// The same content is already committed and may be referenced by other files.
	objects := map[string][]byte{testS3Prefix + "/" + sharedKey: content}
	var mu sync.Mutex
	var deleteKeys []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(path, "/", 2)
		if len(parts) < 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key := parts[1]

		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.WriteHeader(http.StatusOK)
			w.Write(data)
		case http.MethodPut:
			if copySrc := r.Header.Get("x-amz-copy-source"); copySrc != "" {
				srcKey := extractCopySourceKey(copySrc)
				mu.Lock()
				srcData, ok := objects[srcKey]
				if ok {
					objects[key] = srcData
				}
				mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"abc"</ETag><LastModified>2024-01-01T00:00:00Z</LastModified></CopyObjectResult>`))
				return
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			mu.Lock()
			deleteKeys = append(deleteKeys, key)
			mu.Unlock()
			if strings.HasPrefix(key, testS3Prefix+"/tmp/") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			mu.Lock()
			delete(objects, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	store, err := blob.NewS3Store(context.Background(), blob.S3Config{
		Endpoint:     srv.URL,
		AccessKeyID:  "test-key",
		SecretKey:    "test-secret",
		Bucket:       "test-bucket",
		Region:       "us-east-1",
		UsePathStyle: true,
		Prefix:       testS3Prefix,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	ctx := context.Background()
	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}

	key, err := store.CommitTemp(ctx, token)
	if err == nil {
		t.Fatal("CommitTemp should fail when temp delete fails")
	}
	if key != "" {
		t.Errorf("CommitTemp should return empty key on failure, got %q", key)
	}

	mu.Lock()
	deletes := append([]string(nil), deleteKeys...)
	mu.Unlock()
	if len(deletes) == 0 {
		t.Fatal("CommitTemp did not attempt temp cleanup")
	}
	for _, deleted := range deletes {
		if want := testS3Prefix + "/" + token; deleted != want {
			t.Errorf("unexpected DELETE for %q; only the temp object %q may be deleted", deleted, want)
		}
	}

	rc, err := store.Open(ctx, sharedKey)
	if err != nil {
		t.Fatalf("previously committed shared object is no longer readable: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("shared object = %q, err = %v; want %q", got, err, content)
	}
}

func TestTempUploadRetryOnTransientError(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	objects := make(map[string][]byte)
	var putAttempts int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(path, "/", 2)
		if len(parts) < 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key := parts[1]

		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.WriteHeader(http.StatusOK)
			w.Write(data)
		case http.MethodPut:
			if r.Header.Get("x-amz-copy-source") != "" {
				mu.Lock()
				putAttempts++
				attempt := putAttempts
				mu.Unlock()
				if attempt == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				srcKey := extractCopySourceKey(r.Header.Get("x-amz-copy-source"))
				mu.Lock()
				srcData, ok := objects[srcKey]
				if ok {
					objects[key] = srcData
				}
				mu.Unlock()
				if !ok {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"abc"</ETag><LastModified>2024-01-01T00:00:00Z</LastModified></CopyObjectResult>`))
				return
			}
			mu.Lock()
			putAttempts++
			attempt := putAttempts
			mu.Unlock()
			if attempt == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			mu.Lock()
			delete(objects, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	store, err := blob.NewS3Store(context.Background(), blob.S3Config{
		Endpoint:     srv.URL,
		AccessKeyID:  "test-key",
		SecretKey:    "test-secret",
		Bucket:       "test-bucket",
		Region:       "us-east-1",
		UsePathStyle: true,
		Prefix:       testS3Prefix,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	ctx := context.Background()
	content := []byte("retry-test-data")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload should succeed after retry: %v", err)
	}
	if token == "" {
		t.Fatal("TempUpload returned empty token")
	}

	mu.Lock()
	attempts := putAttempts
	mu.Unlock()
	if attempts < 2 {
		t.Errorf("expected at least 2 Put attempts, got %d", attempts)
	}

	key, err := store.CommitTemp(ctx, token)
	if err != nil {
		t.Fatalf("CommitTemp: %v", err)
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
		t.Errorf("content = %q, want %q", string(got), string(content))
	}
}

func TestTempUploadNoRetryOnNonTransient(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	store, err := blob.NewS3Store(context.Background(), blob.S3Config{
		Endpoint:     srv.URL,
		AccessKeyID:  "test-key",
		SecretKey:    "test-secret",
		Bucket:       "test-bucket",
		Region:       "us-east-1",
		UsePathStyle: true,
		Prefix:       testS3Prefix,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	ctx := context.Background()
	_, err = store.TempUpload(ctx, bytes.NewReader([]byte("x")), 1)
	if err == nil {
		t.Fatal("TempUpload should fail on 403")
	}
}

func TestCommitTempReportsCleanupErrorWhenEveryDeleteFails(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(path, "/", 2)
		if len(parts) < 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("x-amz-copy-source") != "" {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"abc"</ETag><LastModified>2024-01-01T00:00:00Z</LastModified></CopyObjectResult>`))
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			if !strings.HasPrefix(parts[1], testS3Prefix+"/tmp/") {
				t.Errorf("unexpected DELETE outside the temp namespace: %q", parts[1])
			}
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	store, err := blob.NewS3Store(context.Background(), blob.S3Config{
		Endpoint:     srv.URL,
		AccessKeyID:  "test-key",
		SecretKey:    "test-secret",
		Bucket:       "test-bucket",
		Region:       "us-east-1",
		UsePathStyle: true,
		Prefix:       testS3Prefix,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	ctx := context.Background()
	content := []byte("persistent-delete-failure")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}

	key, err := store.CommitTemp(ctx, token)
	if err == nil || err.Error() != "blob: s3 commit temp: cleanup failed" {
		t.Fatalf("CommitTemp error = %v, want sanitized cleanup error", err)
	}
	if key != "" {
		t.Errorf("CommitTemp should return empty key on failure, got %q", key)
	}
}
