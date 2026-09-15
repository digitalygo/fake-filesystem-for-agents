package blob

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/s3prefix"
)

const (
	tempPrefix  = "tmp/"
	probePrefix = "ping/"
	hexHashLen  = 64
)

type s3Store struct {
	client *s3.Client
	bucket string
	// prefix is the mandatory physical key namespace. Logical keys are
	// relative to it; every S3 key operation applies "<prefix>/".
	prefix string
}

type S3Config struct {
	Endpoint     string
	AccessKeyID  string
	SecretKey    string
	Bucket       string
	Region       string
	UsePathStyle bool
	// Prefix is the mandatory physical key namespace (canonical s3prefix
	// grammar). Store operations keep caller keys logical and apply the
	// prefix only immediately before each S3 key operation.
	Prefix string
}

func NewS3Store(_ context.Context, cfg S3Config) (*s3Store, error) {
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("blob: s3 endpoint must not be empty")
	}
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("blob: s3 bucket must not be empty")
	}
	if err := s3prefix.Validate(cfg.Prefix); err != nil {
		return nil, fmt.Errorf("blob: s3 prefix: %w", err)
	}

	client := s3.New(s3.Options{
		Region:       cfg.Region,
		BaseEndpoint: aws.String(cfg.Endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretKey, ""),
		UsePathStyle: cfg.UsePathStyle,
	})

	return &s3Store{
		client: client,
		bucket: cfg.Bucket,
		prefix: cfg.Prefix,
	}, nil
}

func s3Err(op string) error {
	return fmt.Errorf("blob: s3 %s: operation failed", op)
}

// validateTempToken validates a logical temp token "tmp/<64-hex>/<hex>".
func validateTempToken(token string) error {
	if !strings.HasPrefix(token, tempPrefix) {
		return fmt.Errorf("%w: must start with tmp/ prefix", ErrInvalidArgument)
	}
	rest := token[len(tempPrefix):]
	hashHex, uploadID, found := strings.Cut(rest, "/")
	if !found {
		return fmt.Errorf("%w: missing separator", ErrInvalidArgument)
	}
	if len(hashHex) != hexHashLen || !isHex(hashHex) {
		return fmt.Errorf("%w: invalid hash component", ErrInvalidArgument)
	}
	if len(uploadID) == 0 || !isHex(uploadID) {
		return fmt.Errorf("%w: invalid upload id component", ErrInvalidArgument)
	}
	return nil
}

// validateCommittedKey validates a logical committed key: exactly 64
// lowercase hex characters with no separators.
func validateCommittedKey(key string) error {
	if len(key) != hexHashLen || !isHex(key) {
		return fmt.Errorf("%w: committed key must be 64 lowercase hex characters", ErrInvalidArgument)
	}
	return nil
}

// validateLogicalKey accepts only store-managed logical keys: a strict temp
// token or a committed content key. Foreign or arbitrary keys are rejected
// before any S3 call, so no key outside the store's namespaces can be
// addressed.
func validateLogicalKey(key string) error {
	if validateCommittedKey(key) == nil || validateTempToken(key) == nil {
		return nil
	}
	return fmt.Errorf("%w: key must be a temp token or a committed content key", ErrInvalidArgument)
}

// physical maps a validated logical key to the physical S3 key by applying
// the mandatory namespace prefix. This is the only place where the logical
// and physical key spaces meet.
func (s *s3Store) physical(logical string) string {
	return s.prefix + "/" + logical
}

// copySourceValue builds the URL-encoded CopySource value for the full
// "bucket/physical-key" source. Each path segment is percent-encoded while
// "/" separators are preserved, per the S3 CopyObject contract.
func copySourceValue(bucket, physicalKey string) string {
	return (&url.URL{Path: bucket + "/" + physicalKey}).EscapedPath()
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isS3NotFound(err error) bool {
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound
}

func isTransient(err error) bool {
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		if re.HTTPStatusCode() == 0 {
			return true
		}
		switch re.HTTPStatusCode() {
		case http.StatusInternalServerError,
			http.StatusServiceUnavailable,
			http.StatusBadGateway,
			http.StatusGatewayTimeout:
			return true
		}
	}
	return false
}

func retryTransient(ctx context.Context, op func() error) error {
	const maxAttempts = 5
	const baseDelay = 200 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := baseDelay * time.Duration(1<<uint(attempt-1))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		lastErr = op()
		if lastErr == nil {
			return nil
		}
		if !isTransient(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

func (s *s3Store) TempUpload(ctx context.Context, data io.Reader, _ int64) (string, error) {
	buf, err := io.ReadAll(data)
	if err != nil {
		return "", fmt.Errorf("blob: s3 temp upload: read failed")
	}

	hash := sha256.Sum256(buf)
	hashHex := hex.EncodeToString(hash[:])

	uploadID, err := randomHex(16)
	if err != nil {
		return "", fmt.Errorf("blob: s3 temp upload: id generation failed")
	}

	// Logical temp token; the physical object lives under "<prefix>/".
	tempKey := tempPrefix + hashHex + "/" + uploadID

	err = retryTransient(ctx, func() error {
		_, e := s.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:        aws.String(s.bucket),
			Key:           aws.String(s.physical(tempKey)),
			Body:          bytes.NewReader(buf),
			ContentLength: aws.Int64(int64(len(buf))),
		})
		return e
	})
	if err != nil {
		return "", s3Err("temp upload")
	}

	return tempKey, nil
}

func (s *s3Store) CommitTemp(ctx context.Context, tempToken string) (string, error) {
	if err := validateTempToken(tempToken); err != nil {
		return "", err
	}

	rest := tempToken[len(tempPrefix):]
	hashHex, _, _ := strings.Cut(rest, "/")

	srcKey := s.physical(tempToken)
	dstKey := s.physical(hashHex)

	err := retryTransient(ctx, func() error {
		_, e := s.client.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket:     aws.String(s.bucket),
			CopySource: aws.String(copySourceValue(s.bucket, srcKey)),
			Key:        aws.String(dstKey),
		})
		return e
	})
	if err != nil {
		return "", s3Err("commit temp")
	}

	_, delErr := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(srcKey),
	})
	if delErr != nil {
		_, rbErr := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: aws.String(s.bucket),
			Key:    aws.String(dstKey),
		})
		if rbErr != nil {
			return "", fmt.Errorf("blob: s3 commit temp: cleanup failed")
		}
		return "", fmt.Errorf("blob: s3 commit temp: rolled back")
	}

	// Logical committed key: bare 64 lowercase hex, no namespace prefix.
	return hashHex, nil
}

func (s *s3Store) AbortTemp(ctx context.Context, tempToken string) error {
	if err := validateTempToken(tempToken); err != nil {
		return err
	}

	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.physical(tempToken)),
	})
	if err != nil {
		return s3Err("abort temp")
	}
	return nil
}

func (s *s3Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validateLogicalKey(key); err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.physical(key)),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil, ErrNotFound
		}
		return nil, s3Err("open")
	}
	return out.Body, nil
}

func (s *s3Store) Delete(ctx context.Context, key string) error {
	if err := validateLogicalKey(key); err != nil {
		return err
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(s.physical(key)),
	})
	if err != nil {
		return s3Err("delete")
	}
	return nil
}

// Ping verifies bucket reachability and prefix-level write and delete
// permissions. It writes a unique zero-byte probe object under the configured
// prefix and always attempts cleanup after a successful write, so no probe
// object persists by design. Errors stay sanitized: no bucket, prefix, key,
// or credential details are ever included.
func (s *s3Store) Ping(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(s.bucket),
	})
	if err != nil {
		if isS3NotFound(err) {
			return fmt.Errorf("%w: bucket not found", ErrNotFound)
		}
		return s3Err("ping")
	}

	probeID, err := randomHex(16)
	if err != nil {
		return s3Err("ping")
	}
	// "ping/<random>" is deliberately not a valid logical key, so callers can
	// never address the probe object through Open, Get, or Delete.
	probeKey := s.physical(probePrefix + probeID)

	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(probeKey),
		Body:          bytes.NewReader(nil),
		ContentLength: aws.Int64(0),
	})
	if err != nil {
		if isS3NotFound(err) {
			return fmt.Errorf("%w: bucket not found", ErrNotFound)
		}
		return s3Err("ping")
	}

	// Write succeeded — always attempt cleanup so no probe object persists.
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(probeKey),
	}); err != nil {
		return s3Err("ping cleanup")
	}
	return nil
}

func (s *s3Store) Put(ctx context.Context, data io.Reader, size int64) (string, error) {
	token, err := s.TempUpload(ctx, data, size)
	if err != nil {
		return "", err
	}
	key, err := s.CommitTemp(ctx, token)
	if err != nil {
		_ = s.AbortTemp(context.Background(), token)
		return "", err
	}
	return key, nil
}

func (s *s3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.Open(ctx, key)
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
