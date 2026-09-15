package blob_test

import (
	"bytes"
	"context"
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

type mockS3Server struct {
	mu      sync.RWMutex
	objects map[string]map[string][]byte
}

func newMockS3Server() *mockS3Server {
	return &mockS3Server{
		objects: make(map[string]map[string][]byte),
	}
}

func (m *mockS3Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.SplitN(path, "/", 2)

	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	bucket := parts[0]

	if r.Method == http.MethodHead && len(parts) == 1 {
		m.mu.RLock()
		_, ok := m.objects[bucket]
		m.mu.RUnlock()
		if ok {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
		return
	}

	if len(parts) < 2 {
		http.Error(w, "key required", http.StatusBadRequest)
		return
	}
	key := parts[1]

	switch r.Method {
	case http.MethodGet:
		m.mu.RLock()
		bucketObjs, ok := m.objects[bucket]
		if !ok {
			m.mu.RUnlock()
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, ok := bucketObjs[key]
		m.mu.RUnlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, data))
		w.WriteHeader(http.StatusOK)
		w.Write(data)

	case http.MethodPut:
		if copySrc := r.Header.Get("x-amz-copy-source"); copySrc != "" {
			srcKey := extractCopySourceKey(copySrc)
			m.mu.RLock()
			bucketObjs, ok := m.objects[bucket]
			if !ok {
				m.mu.RUnlock()
				w.WriteHeader(http.StatusNotFound)
				return
			}
			srcData, ok := bucketObjs[srcKey]
			m.mu.RUnlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			m.mu.Lock()
			if m.objects[bucket] == nil {
				m.objects[bucket] = make(map[string][]byte)
			}
			m.objects[bucket][key] = srcData
			m.mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"abc123"</ETag><LastModified>2024-01-01T00:00:00Z</LastModified></CopyObjectResult>`))
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		m.mu.Lock()
		if m.objects[bucket] == nil {
			m.objects[bucket] = make(map[string][]byte)
		}
		m.objects[bucket][key] = body
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)

	case http.MethodDelete:
		m.mu.Lock()
		if bucketObjs, ok := m.objects[bucket]; ok {
			delete(bucketObjs, key)
		}
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func extractCopySourceKey(copySource string) string {
	cs := strings.TrimPrefix(copySource, "/")
	parts := strings.SplitN(cs, "/", 2)
	if len(parts) == 2 {
		return parts[1]
	}
	return cs
}

func newMockS3Store(t *testing.T, mockSrv *mockS3Server) (blob.Store, func()) {
	t.Helper()
	srv := httptest.NewServer(mockSrv)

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

// testS3Prefix is the physical namespace used by all unit-level stores.
const testS3Prefix = "vfs/local"

// validHexKey returns a structurally valid logical committed key.
func validHexKey() string {
	return strings.Repeat("ab", 32)
}

type errorReader struct{}

func (e *errorReader) Read(_ []byte) (int, error) {
	return 0, errors.New("simulated read error")
}

func validTempToken() string {
	return "tmp/" + strings.Repeat("a", 32) + strings.Repeat("0", 32) + "/1234567890abcdef1234567890abcdef"
}

func TestTempUploadCommitOpen(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	content := []byte("hello from plan 2")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}
	if token == "" {
		t.Fatal("TempUpload returned empty token")
	}
	if !strings.HasPrefix(token, "tmp/") {
		t.Errorf("temp token should start with 'tmp/', got %q", token)
	}
	if strings.Contains(token, testS3Prefix) {
		t.Errorf("temp token must stay logical, got %q", token)
	}

	key, err := store.CommitTemp(ctx, token)
	if err != nil {
		t.Fatalf("CommitTemp: %v", err)
	}
	if key == "" {
		t.Fatal("CommitTemp returned empty key")
	}
	if len(key) != 64 || strings.ContainsAny(key, "/-_") {
		t.Errorf("committed key should be bare 64-char hex, got %q", key)
	}
	if strings.Contains(key, testS3Prefix) {
		t.Errorf("committed key must stay logical and unprefixed, got %q", key)
	}

	rc, err := store.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read from Open: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("content = %q, want %q", string(got), string(content))
	}
}

func TestTempUploadCommitIdempotentKey(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	content := []byte("deterministic content")

	token1, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload 1: %v", err)
	}

	token2, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload 2: %v", err)
	}

	if token1 == token2 {
		t.Error("two temp uploads of same content should generate different tokens")
	}

	key1, err := store.CommitTemp(ctx, token1)
	if err != nil {
		t.Fatalf("CommitTemp 1: %v", err)
	}

	key2, err := store.CommitTemp(ctx, token2)
	if err != nil {
		t.Fatalf("CommitTemp 2: %v", err)
	}

	if key1 != key2 {
		t.Errorf("same content should produce same final key: %q != %q", key1, key2)
	}
}

func TestTempUploadAbortDoesNotPersist(t *testing.T) {
	t.Parallel()

	mock := newMockS3Server()
	store, cleanup := newMockS3Store(t, mock)
	defer cleanup()

	ctx := context.Background()
	content := []byte("data that will be aborted")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}

	if err := store.AbortTemp(ctx, token); err != nil {
		t.Fatalf("AbortTemp: %v", err)
	}

	_, err = store.Open(ctx, token)
	if err == nil {
		t.Error("Open on aborted temp token should fail")
	}

	parts := strings.Split(strings.TrimPrefix(token, "tmp/"), "/")
	if len(parts) >= 1 {
		finalKey := parts[0]
		_, err = store.Open(ctx, finalKey)
		if err == nil {
			t.Errorf("final key %q should not exist after abort", finalKey)
		}
	}
}

func TestPutGetDelete(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	content := []byte("put get delete test content")

	key, err := store.Put(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if key == "" {
		t.Fatal("Put returned empty key")
	}

	rc, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read from Get: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("Get content = %q, want %q", string(got), string(content))
	}

	if err := store.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	_, err = store.Get(ctx, key)
	if err == nil {
		t.Error("Get after Delete should fail")
	}
}

func TestPingSuccess(t *testing.T) {
	t.Parallel()

	mock := newMockS3Server()
	store, cleanup := newMockS3Store(t, mock)
	defer cleanup()

	ctx := context.Background()
	if _, err := store.TempUpload(ctx, bytes.NewReader([]byte("ping test")), 9); err != nil {
		t.Fatalf("TempUpload to seed bucket: %v", err)
	}

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestPingFailure(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	s, err := blob.NewS3Store(ctx, blob.S3Config{
		Endpoint: "http://127.0.0.1:19999",
		Bucket:   "nonexistent",
		Region:   "us-east-1",
		Prefix:   testS3Prefix,
	})
	if err == nil {
		if err := s.Ping(ctx); err == nil {
			t.Fatal("Ping should fail with nonexistent endpoint")
		}
	}
}

func TestOpenNotFound(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	_, err := store.Open(ctx, validHexKey())
	if err == nil {
		t.Fatal("Open on nonexistent key should fail")
	}
	if !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Open should return ErrNotFound, got %v", err)
	}
}

func TestGetNotFound(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	_, err := store.Get(ctx, validHexKey())
	if err == nil {
		t.Fatal("Get on nonexistent key should fail")
	}
	if !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Get should return ErrNotFound, got %v", err)
	}
}

func TestCommitTempInvalidToken(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()

	tests := []struct {
		name  string
		token string
	}{
		{"empty prefix only", "tmp/"},
		{"no tmp prefix", "not-tmp-key"},
		{"hash too short", "tmp/abc/upload"},
		{"non-hex hash", "tmp/" + strings.Repeat("g", 64) + "/uploadid"},
		{"no separator", "tmp/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"empty upload id", "tmp/" + strings.Repeat("a", 64) + "/"},
		{"non-hex upload id", "tmp/" + strings.Repeat("a", 64) + "/nothex!!"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := store.CommitTemp(ctx, tt.token)
			if err == nil {
				t.Fatal("CommitTemp should fail for invalid token")
			}
			if !errors.Is(err, blob.ErrInvalidArgument) {
				t.Errorf("CommitTemp should return ErrInvalidArgument, got %v", err)
			}
		})
	}
}

func TestCommitTempSourceNotFound(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	_, err := store.CommitTemp(ctx, validTempToken())
	if err == nil {
		t.Fatal("CommitTemp on nonexistent temp object should fail")
	}
}

func TestTempUploadReadError(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	_, err := store.TempUpload(ctx, &errorReader{}, 0)
	if err == nil {
		t.Fatal("TempUpload with error reader should fail")
	}
}

func TestPutReadError(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	_, err := store.Put(ctx, &errorReader{}, 0)
	if err == nil {
		t.Fatal("Put with error reader should fail")
	}
}

func TestDeleteNonExistent(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	err := store.Delete(ctx, validHexKey())
	if err != nil {
		t.Fatalf("Delete on nonexistent key should not error (S3 semantics): %v", err)
	}
}

func TestAbortTempNonExistent(t *testing.T) {
	t.Parallel()

	store, cleanup := newMockS3Store(t, newMockS3Server())
	defer cleanup()

	ctx := context.Background()
	err := store.AbortTemp(ctx, validTempToken())
	if err != nil {
		t.Logf("AbortTemp on nonexistent (acceptable): %v", err)
	}
}
