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
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/s3prefix"
)

const (
	tempPrefix  = "tmp/"
	probePrefix = "ping/"
	hexHashLen  = 64

	pingStageWrite   = "ping write"
	pingStageCleanup = "ping cleanup"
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

// Ping verifies prefix-level write and delete permissions using object-level
// operations only, so credentials scoped to objects under the configured
// prefix need no bucket-level permissions. It writes a unique zero-byte probe
// object under the configured prefix and attempts cleanup with the same
// context. Cleanup is best effort within the caller's total budget: if the
// context expires after the write, the probe object may remain. Ping never
// extends its budget with a background context. A missing bucket is still
// detected through the write's 404 response. Errors stay sanitized: no bucket,
// prefix, key, credential, request ID, or transport text is ever included.
func (s *s3Store) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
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
	}, func(o *s3.Options) {
		// A readiness probe reports the observed failure promptly; the SDK's
		// normal retry behavior remains in place for data operations.
		o.RetryMaxAttempts = 1
	})
	if err != nil {
		return classifyPingError(ctx, pingStageWrite, err)
	}

	// Write succeeded; always attempt cleanup so a probe object does not
	// persist when the caller's context still has budget.
	_, err = s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(probeKey),
	}, func(o *s3.Options) {
		o.RetryMaxAttempts = 1
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProbeCleanup, classifyPingError(ctx, pingStageCleanup, err))
	}
	return nil
}

// pingResponseStatus extracts an HTTP status from a response error without
// inspecting or retaining the wrapped service error text.
func pingResponseStatus(err error) (int, bool) {
	var responseErr *awshttp.ResponseError
	if errors.As(err, &responseErr) {
		return responseErr.HTTPStatusCode(), true
	}
	var smithyResponseErr *smithyhttp.ResponseError
	if errors.As(err, &smithyResponseErr) {
		return smithyResponseErr.HTTPStatusCode(), true
	}
	return 0, false
}

// pingContextCause preserves wrapped context causes. Response errors are
// classified before this check so a real S3 answer is not relabeled as a
// timeout merely because the parent context expired after the response.
func pingContextCause(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var canceled interface{ CanceledError() bool }
	if errors.As(err, &canceled) && canceled.CanceledError() {
		return context.Canceled
	}
	return nil
}

// isPingThrottle recognizes service-side throttling and request timeout codes,
// including responses that carry them with a non-429 status.
func isPingThrottle(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "Throttling", "ThrottlingException", "ThrottledException",
		"RequestThrottledException", "TooManyRequestsException",
		"ProvisionedThroughputExceededException", "TransactionInProgressException",
		"RequestLimitExceeded", "BandwidthLimitExceeded", "LimitExceededException",
		"RequestThrottled", "SlowDown", "PriorRequestNotComplete",
		"EC2ThrottledException", "RequestTimeout", "RequestTimeoutException":
		return true
	default:
		return false
	}
}

// isPingNetworkTimeout recognizes a genuine network timeout. Standard context
// causes are classified before this helper, so it only reports timeouts from
// the transport or network stack that do not carry a context cause.
func isPingNetworkTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// isPingTransportFailure recognizes connection and timeout failures produced by
// the HTTP transport or the SDK's request sender.
func isPingTransportFailure(err error) bool {
	var sendErr *smithyhttp.RequestSendError
	if errors.As(err, &sendErr) {
		return true
	}
	var connectionErr interface{ ConnectionError() bool }
	if errors.As(err, &connectionErr) && connectionErr.ConnectionError() {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// classifyPingError maps an S3 call failure to a safe sentinel-based error.
// It never wraps the original AWS or network error, whose text may contain
// signed URLs, credentials, object keys, content, or request identifiers.
func classifyPingError(ctx context.Context, stage string, err error) error {
	if status, ok := pingResponseStatus(err); ok && status != 0 {
		switch {
		case status == http.StatusNotFound:
			return fmt.Errorf("%w: %s: bucket not found", ErrNotFound, stage)
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return fmt.Errorf("%w: %s", ErrAccessDenied, stage)
		case status == http.StatusRequestTimeout ||
			status == http.StatusTooManyRequests ||
			(status >= 500 && status <= 599) || isPingThrottle(err):
			return fmt.Errorf("%w: %s", ErrUnavailable, stage)
		default:
			return fmt.Errorf("blob: s3 %s: operation failed", stage)
		}
	}

	if cause := pingContextCause(err); cause != nil {
		return fmt.Errorf("blob: s3 %s: %w", stage, cause)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("blob: s3 %s: %w", stage, ctxErr)
	}
	if isPingNetworkTimeout(err) {
		// An internal transport deadline is a timeout even when the shared
		// context is still live. Wrap only the standard sentinel so readiness
		// reports a timeout, never the raw network error with its transport
		// details.
		return fmt.Errorf("blob: s3 %s: %w", stage, context.DeadlineExceeded)
	}
	if isPingTransportFailure(err) || isPingThrottle(err) {
		return fmt.Errorf("%w: %s", ErrUnavailable, stage)
	}
	return fmt.Errorf("blob: s3 %s: operation failed", stage)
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
