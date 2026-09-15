//go:build feature

package feature

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

func TestBlobTempUploadAbortLifecycle(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	content := []byte("temp upload abort lifecycle test data")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}
	if token == "" {
		t.Fatal("TempUpload returned empty token")
	}
	if !strings.HasPrefix(token, "tmp/") {
		t.Errorf("temp token must start with 'tmp/', got %q", token)
	}

	t.Run("temp object reachable before abort", func(t *testing.T) {
		rc, err := store.Open(ctx, token)
		if err != nil {
			t.Fatalf("Open before abort: %v", err)
		}
		defer rc.Close()
		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read temp object: %v", err)
		}
		if !bytes.Equal(got, content) {
			t.Errorf("temp content = %q, want %q", string(got), string(content))
		}
	})

	if err := store.AbortTemp(ctx, token); err != nil {
		t.Fatalf("AbortTemp: %v", err)
	}

	t.Run("temp object gone after abort", func(t *testing.T) {
		_, err := store.Open(ctx, token)
		if err == nil {
			t.Error("Open on aborted temp token must fail — orphan detected")
		}
	})

	parts := strings.Split(strings.TrimPrefix(token, "tmp/"), "/")
	if len(parts) >= 1 {
		finalKey := parts[0]
		t.Run("final key not leaked after abort-only", func(t *testing.T) {
			_, err := store.Open(ctx, finalKey)
			if err == nil {
				t.Errorf("final key %q must not exist after abort — orphan detected", finalKey)
			}
		})
	}
}

func TestBlobTempUploadCommitLifecycle(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	content := []byte("temp upload commit lifecycle test")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}

	key, err := store.CommitTemp(ctx, token)
	if err != nil {
		t.Fatalf("CommitTemp: %v", err)
	}
	if key == "" {
		t.Fatal("CommitTemp returned empty key")
	}
	if len(key) != 64 || strings.ContainsAny(key, "/-_ ") {
		t.Errorf("committed key must be bare 64-char lowercase hex, got %q", key)
	}

	t.Run("temp token gone after commit", func(t *testing.T) {
		_, err := store.Open(ctx, token)
		if err == nil {
			t.Error("Open on committed temp token must fail — cleanup missed")
		}
	})

	t.Run("final key reachable after commit", func(t *testing.T) {
		rc, err := store.Open(ctx, key)
		if err != nil {
			t.Fatalf("Open final key: %v", err)
		}
		defer rc.Close()
		got, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("read final object: %v", err)
		}
		if !bytes.Equal(got, content) {
			t.Errorf("final content = %q, want %q", string(got), string(content))
		}
	})

	t.Run("delete final key after commit", func(t *testing.T) {
		if err := store.Delete(ctx, key); err != nil {
			t.Fatalf("Delete final key: %v", err)
		}
		_, err := store.Open(ctx, key)
		if err == nil {
			t.Error("Open after delete must fail — key not cleaned up")
		}
	})
}

func TestBlobPutDeletesNoOrphans(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	content := []byte("put-no-orphans-test")

	key, err := store.Put(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("Put: %v", err)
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
		t.Errorf("Put/Get content = %q, want %q", string(got), string(content))
	}

	if err := store.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	t.Run("key gone after Put+Delete", func(t *testing.T) {
		_, err := store.Get(ctx, key)
		if err == nil {
			t.Error("Get after Delete must fail — orphan detected")
		}
	})

	t.Run("no tmp/ leftovers after Put", func(t *testing.T) {
		_, err := store.Get(ctx, "tmp/"+key+"/dummy")
		if err == nil {
			t.Error("no tmp/ prefix key should persist after Put alone")
		}
	})
}

func TestBlobCommitTempRejectsInvalidTokens(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	invalidTokens := []string{
		"tmp/",
		"not-a-temp-key",
		"tmp/short/upload",
		"tmp/" + strings.Repeat("g", 64) + "/upload",
	}

	for _, tok := range invalidTokens {
		_, err := store.CommitTemp(ctx, tok)
		if err == nil {
			t.Errorf("CommitTemp should reject token %q", tok)
		}
		if !errors.Is(err, blob.ErrInvalidArgument) {
			t.Errorf("CommitTemp for %q should return ErrInvalidArgument, got %v", tok, err)
		}
	}
}

func TestBlobAbortTempRejectsNonTempKeys(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := store.AbortTemp(ctx, "committed-permanent-key")
	if err == nil {
		t.Fatal("AbortTemp on non-temp key must fail")
	}
	if !errors.Is(err, blob.ErrInvalidArgument) {
		t.Errorf("AbortTemp should return ErrInvalidArgument, got %v", err)
	}
}

func TestBlobErrorsDoNotExposeInternals(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	content := []byte("error-sanitization test")
	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}

	// Retrieve config env vars to check they don't leak into error messages.
	s3Endpoint := envOrDefault("S3_ENDPOINT", "http://localhost:8333")
	s3Bucket := envOrDefault("S3_BUCKET", "vfs-blobs")
	s3Key := envOrDefault("S3_ACCESS_KEY_ID", "fake-api-key")

	// Delete the temp object to trigger a Not Found on Open.
	if err := store.AbortTemp(ctx, token); err != nil {
		t.Fatalf("AbortTemp: %v", err)
	}

	_, openErr := store.Open(ctx, token)
	if openErr == nil {
		t.Fatal("Open after abort must fail")
	}
	msg := openErr.Error()
	for _, leaked := range []string{s3Endpoint, s3Bucket, s3Key, token} {
		if strings.Contains(msg, leaked) {
			t.Errorf("Open error leaks %q: %s", leaked, msg)
		}
	}

	_, commitErr := store.CommitTemp(ctx, "not-a-temp-token")
	if commitErr == nil {
		t.Fatal("CommitTemp with invalid token must fail")
	}
	commitMsg := commitErr.Error()
	for _, leaked := range []string{s3Endpoint, s3Bucket, s3Key, "not-a-temp-token"} {
		if strings.Contains(commitMsg, leaked) {
			t.Errorf("CommitTemp error leaks %q: %s", leaked, commitMsg)
		}
	}

	abortErr := store.AbortTemp(ctx, "permanent-key")
	if abortErr == nil {
		t.Fatal("AbortTemp on non-temp key must fail")
	}
	abortMsg := abortErr.Error()
	for _, leaked := range []string{s3Endpoint, s3Bucket, s3Key, "permanent-key"} {
		if strings.Contains(abortMsg, leaked) {
			t.Errorf("AbortTemp error leaks %q: %s", leaked, abortMsg)
		}
	}
}
