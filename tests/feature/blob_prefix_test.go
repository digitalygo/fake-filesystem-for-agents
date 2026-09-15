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

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
)

func s3Prefix() string {
	return envOrDefault("S3_KEY_PREFIX", "vfs/local")
}

// newRawS3Client builds a direct S3 client for inspecting physical keys,
// bypassing the blob store abstraction.
func newRawS3Client(t *testing.T) *s3.Client {
	t.Helper()

	client := s3.New(s3.Options{
		Region:       envOrDefault("S3_REGION", "us-east-1"),
		BaseEndpoint: aws.String(envOrDefault("S3_ENDPOINT", "http://localhost:8333")),
		Credentials: credentials.NewStaticCredentialsProvider(
			envOrDefault("S3_ACCESS_KEY_ID", "fake-api-key"),
			envOrDefault("S3_SECRET_ACCESS_KEY", "fake-api-secret"),
			"",
		),
		UsePathStyle: envOrDefault("S3_USE_PATH_STYLE", "true") == "true",
	})
	return client
}

// listPhysicalKeys returns all object keys under the given physical prefix.
func listPhysicalKeys(t *testing.T, client *s3.Client, prefix string) []string {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var keys []string
	paginator := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{
		Bucket: aws.String(envOrDefault("S3_BUCKET", "vfs-blobs")),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			t.Fatalf("list objects under %q: %v", prefix, err)
		}
		for _, obj := range page.Contents {
			keys = append(keys, aws.ToString(obj.Key))
		}
	}
	return keys
}

func deletePhysicalKeys(t *testing.T, client *s3.Client, keys []string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, key := range keys {
		if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: aws.String(envOrDefault("S3_BUCKET", "vfs-blobs")),
			Key:    aws.String(key),
		}); err != nil {
			t.Fatalf("delete leftover %q: %v", key, err)
		}
	}
}

func TestBlobPingProbeLeavesNoObject(t *testing.T) {
	store := newBlobStore(t)
	client := newRawS3Client(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	probePrefix := s3Prefix() + "/ping/"

	// Defensive cleanup so a previous interrupted run cannot fail this test.
	deletePhysicalKeys(t, client, listPhysicalKeys(t, client, probePrefix))

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	remaining := listPhysicalKeys(t, client, probePrefix)
	if len(remaining) != 0 {
		t.Errorf("Ping probe objects must not persist, leftover keys: %v", remaining)
	}

	// Repeated readiness probes must each write a fresh probe and clean up.
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("second Ping: %v", err)
	}
	if remaining := listPhysicalKeys(t, client, probePrefix); len(remaining) != 0 {
		t.Errorf("second Ping left probe objects: %v", remaining)
	}
}

func TestBlobKeysAreLogicalUnderNamespace(t *testing.T) {
	store := newBlobStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	prefix := s3Prefix()
	content := []byte("logical namespace check")

	token, err := store.TempUpload(ctx, bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatalf("TempUpload: %v", err)
	}
	if strings.Contains(token, prefix) {
		t.Errorf("temp token must not contain the physical prefix %q, got %q", prefix, token)
	}
	if !strings.HasPrefix(token, "tmp/") {
		t.Errorf("temp token must start with tmp/, got %q", token)
	}

	key, err := store.CommitTemp(ctx, token)
	if err != nil {
		t.Fatalf("CommitTemp: %v", err)
	}
	if len(key) != 64 || strings.ContainsAny(key, "/-_ ") {
		t.Errorf("committed key must be bare 64-char hex, got %q", key)
	}
	if strings.Contains(key, prefix) {
		t.Errorf("committed key must not contain the physical prefix %q, got %q", prefix, key)
	}

	rc, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("content = %q, want %q", string(got), string(content))
	}

	if err := store.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestBlobRejectsForeignKeys(t *testing.T) {
	store := newBlobStore(t)
	client := newRawS3Client(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	prefix := s3Prefix()
	physicalKey := prefix + "/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// Seed a real object at the physical key so a scoping failure would
	// actually return content rather than a miss.
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(envOrDefault("S3_BUCKET", "vfs-blobs")),
		Key:    aws.String(physicalKey),
		Body:   bytes.NewReader([]byte("must not be reachable")),
	}); err != nil {
		t.Fatalf("seed physical object: %v", err)
	}
	t.Cleanup(func() {
		deleteCtx, deleteCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer deleteCancel()
		_, _ = client.DeleteObject(deleteCtx, &s3.DeleteObjectInput{
			Bucket: aws.String(envOrDefault("S3_BUCKET", "vfs-blobs")),
			Key:    aws.String(physicalKey),
		})
	})

	rejected := []string{
		physicalKey,   // physical key passed as logical
		"../escape",   // traversal
		"tmp/../../x", // traversal through temp namespace
		"a/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", // foreign namespace
	}
	for _, key := range rejected {
		if _, err := store.Open(ctx, key); !errors.Is(err, blob.ErrInvalidArgument) {
			t.Errorf("Open(%q) must be rejected with ErrInvalidArgument, got %v", key, err)
		}
		if err := store.Delete(ctx, key); !errors.Is(err, blob.ErrInvalidArgument) {
			t.Errorf("Delete(%q) must be rejected with ErrInvalidArgument, got %v", key, err)
		}
	}
}
