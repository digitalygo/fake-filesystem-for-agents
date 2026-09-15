package blob_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

// recordedRequest captures one S3 request seen by the recording mock.
type recordedRequest struct {
	Method     string
	Key        string // decoded object key with bucket segment stripped
	CopySource string // raw x-amz-copy-source header
	BodyLen    int
}

// recordingS3Server stores objects by full physical key and records requests.
type recordingS3Server struct {
	mu       sync.Mutex
	objects  map[string][]byte
	requests []recordedRequest

	// failDeleteUnder makes DELETE requests for keys with this prefix fail.
	failDeleteUnder string
}

func newRecordingS3Server() *recordingS3Server {
	return &recordingS3Server{objects: make(map[string][]byte)}
}

func (m *recordingS3Server) record(r *recordedRequest) {
	m.mu.Lock()
	m.requests = append(m.requests, *r)
	m.mu.Unlock()
}

func (m *recordingS3Server) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.SplitN(path, "/", 2)

	m.mu.Lock()
	if _, ok := m.objects[parts[0]]; !ok && len(parts) > 0 {
		m.objects[parts[0]] = nil // bucket exists implicitly
	}
	m.mu.Unlock()

	if len(parts) < 2 {
		http.Error(w, "key required", http.StatusBadRequest)
		return
	}
	key := parts[1]

	switch r.Method {
	case http.MethodGet:
		m.mu.Lock()
		data, ok := m.objects[key]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)

	case http.MethodPut:
		if copySrc := r.Header.Get("x-amz-copy-source"); copySrc != "" {
			body, _ := io.ReadAll(r.Body)
			m.record(&recordedRequest{Method: r.Method, Key: key, CopySource: copySrc, BodyLen: len(body)})
			srcKey := decodeCopySourceKey(copySrc)
			m.mu.Lock()
			srcData, ok := m.objects[srcKey]
			if ok {
				m.objects[key] = srcData
			}
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult><ETag>"abc"</ETag><LastModified>2024-01-01T00:00:00Z</LastModified></CopyObjectResult>`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		m.record(&recordedRequest{Method: r.Method, Key: key, BodyLen: len(body)})
		m.mu.Lock()
		m.objects[key] = body
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)

	case http.MethodDelete:
		m.record(&recordedRequest{Method: r.Method, Key: key})
		m.mu.Lock()
		fail := m.failDeleteUnder != "" && strings.HasPrefix(key, m.failDeleteUnder)
		if !fail {
			delete(m.objects, key)
		}
		m.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (m *recordingS3Server) snapshot() []recordedRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]recordedRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func (m *recordingS3Server) remaining() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var keys []string
	for k := range m.objects {
		if strings.Contains(k, "/") { // skip the bucket marker
			keys = append(keys, k)
		}
	}
	return keys
}

// decodeCopySourceKey decodes an URL-encoded CopySource and returns the key
// part after the bucket segment.
func decodeCopySourceKey(copySource string) string {
	decoded, err := url.PathUnescape(strings.TrimPrefix(copySource, "/"))
	if err != nil {
		return copySource
	}
	parts := strings.SplitN(decoded, "/", 2)
	if len(parts) == 2 {
		return parts[1]
	}
	return decoded
}

func newRecordingStore(t *testing.T, srv *recordingS3Server) blob.Store {
	t.Helper()
	httpSrv := httptest.NewServer(http.HandlerFunc(srv.serve))
	t.Cleanup(httpSrv.Close)
	return newRecordingStoreWithEndpoint(t, httpSrv.URL)
}

// newRecordingStoreWithEndpoint builds a store against an existing endpoint,
// for tests that need a bespoke request handler (e.g. permission matrices).
func newRecordingStoreWithEndpoint(t *testing.T, endpoint string) blob.Store {
	t.Helper()

	store, err := blob.NewS3Store(context.Background(), blob.S3Config{
		Endpoint:     endpoint,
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
	return store
}

func TestTempUploadWritesPhysicalKeyUnderPrefix(t *testing.T) {
	t.Parallel()

	srv := newRecordingS3Server()
	store := newRecordingStore(t, srv)

	content := []byte("physical vs logical")
	token, err := store.TempUpload(context.Background(), bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}
	if !strings.HasPrefix(token, "tmp/") {
		t.Fatalf("token should be logical, got %q", token)
	}

	physical := testS3Prefix + "/" + token
	srv.mu.Lock()
	data, ok := srv.objects[physical]
	srv.mu.Unlock()
	if !ok {
		t.Fatalf("object not stored at physical key %q", physical)
	}
	if !bytes.Equal(data, content) {
		t.Errorf("stored content = %q, want %q", string(data), string(content))
	}
	if strings.Contains(token, testS3Prefix) {
		t.Errorf("returned token must not contain the physical prefix, got %q", token)
	}
}

func TestCommitTempPhysicalKeysAndCopySource(t *testing.T) {
	t.Parallel()

	srv := newRecordingS3Server()
	store := newRecordingStore(t, srv)

	content := []byte("copy source encoding test")
	token, err := store.TempUpload(context.Background(), bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}

	key, err := store.CommitTemp(context.Background(), token)
	if err != nil {
		t.Fatalf("CommitTemp: %v", err)
	}
	if strings.Contains(key, testS3Prefix) || strings.Contains(key, "/") {
		t.Errorf("committed key must be logical and unprefixed, got %q", key)
	}

	wantCopySource := "test-bucket/" + testS3Prefix + "/tmp/"
	var sawCopy, sawDest, sawDelete bool
	for _, req := range srv.snapshot() {
		if req.CopySource != "" {
			sawCopy = true
			decoded, decErr := url.PathUnescape(req.CopySource)
			if decErr != nil {
				t.Fatalf("CopySource must be valid URL encoding: %v", decErr)
			}
			if decoded != "test-bucket/"+testS3Prefix+"/"+token {
				t.Errorf("decoded CopySource = %q, want %q", decoded, "test-bucket/"+testS3Prefix+"/"+token)
			}
			if !strings.HasPrefix(req.CopySource, wantCopySource) {
				t.Errorf("CopySource %q should reference physical temp key under %s", req.CopySource, wantCopySource)
			}
			// CopyObject itself performs the destination write.
			if req.Key == testS3Prefix+"/"+key {
				sawDest = true
			}
			continue
		}
		if req.Method == http.MethodDelete && req.Key == testS3Prefix+"/"+token {
			sawDelete = true
		}
	}
	if !sawCopy {
		t.Error("CommitTemp must issue a copy against the physical source key")
	}
	if !sawDest {
		t.Errorf("CommitTemp must write the physical destination key %q", testS3Prefix+"/"+key)
	}
	if !sawDelete {
		t.Errorf("CommitTemp must delete the physical source key %q", testS3Prefix+"/"+token)
	}

	rc, err := store.Open(context.Background(), key)
	if err != nil {
		t.Fatalf("Open committed key: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, content) {
		t.Errorf("round-trip content = %q, want %q", string(got), string(content))
	}
}

func TestPingProbeWritesZeroBytesAndAlwaysCleansUp(t *testing.T) {
	t.Parallel()

	srv := newRecordingS3Server()
	store := newRecordingStore(t, srv)
	ctx := context.Background()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("second Ping: %v", err)
	}

	var probeKeys []string
	for _, req := range srv.snapshot() {
		if strings.HasPrefix(req.Key, testS3Prefix+"/ping/") {
			if req.Method == http.MethodPut {
				if req.BodyLen != 0 {
					t.Errorf("probe object must be zero bytes, got %d", req.BodyLen)
				}
				probeKeys = append(probeKeys, req.Key)
			}
		}
	}
	if len(probeKeys) != 2 {
		t.Fatalf("expected one probe write per Ping, got %d: %v", len(probeKeys), probeKeys)
	}
	if probeKeys[0] == probeKeys[1] {
		t.Error("probe keys must be unique per Ping call")
	}

	for _, probe := range probeKeys {
		deleted := false
		for _, req := range srv.snapshot() {
			if req.Method == http.MethodDelete && req.Key == probe {
				deleted = true
			}
		}
		if !deleted {
			t.Errorf("successful probe write %q must always be followed by cleanup", probe)
		}
	}

	if left := srv.remaining(); len(left) != 0 {
		t.Errorf("no probe object may persist after Ping, leftover: %v", left)
	}
}

// TestPingSucceedsWhenHeadDenied proves Ping needs no bucket-level
// permissions: the server rejects every bucket-level request with 403 and only
// permits object writes and deletes under the configured prefix, yet Ping
// succeeds and cleans up its probe object.
func TestPingSucceedsWhenHeadDenied(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	headDenied, putCount, deleteCount := 0, 0, 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(path, "/", 2)

		// Deny every bucket-level request, exactly as prefix-scoped
		// credentials without s3:ListBucket/s3:GetBucketLocation would.
		if len(parts) < 2 {
			mu.Lock()
			headDenied++
			mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			return
		}
		key := parts[1]

		// Object operations outside the prefix are forbidden too.
		allowed := strings.HasPrefix(key, testS3Prefix+"/")

		switch r.Method {
		case http.MethodPut:
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mu.Lock()
			putCount++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			mu.Lock()
			deleteCount++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(srv.Close)

	store := newRecordingStoreWithEndpoint(t, srv.URL)

	if err := store.Ping(context.Background()); err != nil {
		t.Fatalf("Ping must succeed with only prefixed Put/Delete allowed, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if headDenied != 0 {
		t.Errorf("Ping must not issue bucket-level requests, got %d", headDenied)
	}
	if putCount != 1 || deleteCount != 1 {
		t.Errorf("Ping must issue exactly one prefixed Put and Delete, got %d puts / %d deletes", putCount, deleteCount)
	}
}

func TestPingFailsWhenProbeDeleteForbidden(t *testing.T) {
	t.Parallel()

	srv := newRecordingS3Server()
	srv.failDeleteUnder = testS3Prefix + "/ping/"
	store := newRecordingStore(t, srv)

	err := store.Ping(context.Background())
	if err == nil {
		t.Fatal("Ping must fail when probe cleanup is not permitted")
	}
	msg := err.Error()
	for _, leaked := range []string{testS3Prefix, "test-bucket", "test-key", "test-secret", "/ping/"} {
		if strings.Contains(msg, leaked) {
			t.Errorf("Ping error leaks %q: %s", leaked, msg)
		}
	}

	// Cleanup must still have been attempted after the successful write.
	attempted := false
	for _, req := range srv.snapshot() {
		if req.Method == http.MethodDelete && strings.HasPrefix(req.Key, testS3Prefix+"/ping/") {
			attempted = true
		}
	}
	if !attempted {
		t.Error("cleanup must be attempted even when it fails")
	}
}

func TestPingProbeNotAddressable(t *testing.T) {
	t.Parallel()

	srv := newRecordingS3Server()
	store := newRecordingStore(t, srv)

	if err := store.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	var probeLogical string
	for _, req := range srv.snapshot() {
		if req.Method == http.MethodPut && strings.HasPrefix(req.Key, testS3Prefix+"/ping/") {
			probeLogical = strings.TrimPrefix(req.Key, testS3Prefix+"/")
		}
	}
	if probeLogical == "" {
		t.Fatal("no probe object recorded")
	}

	ctx := context.Background()
	if _, err := store.Open(ctx, probeLogical); !errors.Is(err, blob.ErrInvalidArgument) {
		t.Errorf("Open on probe key %q must be rejected, got %v", probeLogical, err)
	}
	if err := store.Delete(ctx, probeLogical); !errors.Is(err, blob.ErrInvalidArgument) {
		t.Errorf("Delete on probe key %q must be rejected, got %v", probeLogical, err)
	}
}

func TestScopeEscapeRejection(t *testing.T) {
	t.Parallel()

	srv := newRecordingS3Server()
	store := newRecordingStore(t, srv)
	ctx := context.Background()

	physicalKey := testS3Prefix + "/" + validHexKey()
	escapes := []string{
		physicalKey,                    // physical key passed as logical
		"../escape",                    // traversal
		"tmp/../../secret",             // traversal through temp namespace
		"TMP/" + validHexKey(),         // wrong-case temp prefix
		"a/" + validHexKey(),           // foreign namespace
		validHexKey() + "/extra",       // suffix
		"",                             // empty
		"abc",                          // short non-hex
		validHexKey() + "ff",           // too long
		strings.ToUpper(validHexKey()), // uppercase hex
		validHexKey() + "\n",           // trailing newline
		"tmp/",                         // bare temp prefix
	}

	ops := []struct {
		name string
		call func(key string) error
	}{
		{"Open", func(key string) error { _, err := store.Open(ctx, key); return err }},
		{"Get", func(key string) error { _, err := store.Get(ctx, key); return err }},
		{"Delete", func(key string) error { return store.Delete(ctx, key) }},
		{"CommitTemp", func(key string) error { _, err := store.CommitTemp(ctx, key); return err }},
		{"AbortTemp", func(key string) error { return store.AbortTemp(ctx, key) }},
	}

	for _, op := range ops {
		op := op
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			for _, key := range escapes {
				err := op.call(key)
				if err == nil {
					t.Errorf("%s(%q) must be rejected", op.name, key)
					continue
				}
				if !errors.Is(err, blob.ErrInvalidArgument) {
					t.Errorf("%s(%q) must return ErrInvalidArgument, got %v", op.name, key, err)
				}
			}
		})
	}

	if got := len(srv.snapshot()); got != 0 {
		t.Errorf("rejected keys must never reach S3, got %d requests", got)
	}
}
