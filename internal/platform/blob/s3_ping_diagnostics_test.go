package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	pingDiagnosticBucket    = "diagnostic-bucket"
	pingDiagnosticPrefix    = "vfs/diagnostic"
	pingDiagnosticAccessKey = "AKIA-DIAGNOSTIC-KEY"
	pingDiagnosticSecret    = "diagnostic-secret-value"
	pingDiagnosticSignedURL = "https://s3.invalid/diagnostic-bucket/vfs/diagnostic/ping/abc?X-Amz-Signature=deadbeef"
	pingDiagnosticRequestID = "REQUEST-ID-DIAGNOSTIC"

	pingDiagnosticNetworkDetail = "dial tcp 10.0.0.1:443: i/o timeout"
)

type pingRoundTripFunc func(*http.Request) (*http.Response, error)

func (f pingRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newPingDiagnosticStore(rt http.RoundTripper) *s3Store {
	client := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String("http://s3.diagnostic.invalid"),
		Credentials: credentials.NewStaticCredentialsProvider(
			pingDiagnosticAccessKey, pingDiagnosticSecret, "",
		),
		UsePathStyle: true,
		HTTPClient:   &http.Client{Transport: rt},
	})
	return &s3Store{
		client: client,
		bucket: pingDiagnosticBucket,
		prefix: pingDiagnosticPrefix,
	}
}

func pingDiagnosticResponse(r *http.Request, status int, body string) *http.Response {
	header := make(http.Header)
	if body != "" {
		header.Set("Content-Type", "application/xml")
	}
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        header,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

func pingDiagnosticHTTPError(status int, cause error) error {
	return &awshttp.ResponseError{
		ResponseError: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{
				Response: &http.Response{StatusCode: status},
			},
			Err: cause,
		},
	}
}

func assertNoPingLeak(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	msg := err.Error()
	for _, leaked := range []string{
		pingDiagnosticBucket,
		pingDiagnosticPrefix,
		pingDiagnosticAccessKey,
		pingDiagnosticSecret,
		pingDiagnosticSignedURL,
		pingDiagnosticRequestID,
		pingDiagnosticNetworkDetail,
		"X-Amz-Signature",
		"/ping/",
		"StatusCode",
		"RequestID",
	} {
		if strings.Contains(msg, leaked) {
			t.Errorf("Ping error leaks %q: %s", leaked, msg)
		}
	}
}

func TestPingPreCanceledContextSkipsS3(t *testing.T) {
	t.Parallel()

	canceledCtx, cancelCanceled := context.WithCancel(context.Background())
	cancelCanceled()
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDeadline()

	tests := []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"canceled", canceledCtx, context.Canceled},
		{"deadline exceeded", deadlineCtx, context.DeadlineExceeded},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return pingDiagnosticResponse(r, http.StatusOK, ""), nil
			}))

			err := store.Ping(tt.ctx)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Ping error = %v, want %v", err, tt.want)
			}
			if calls.Load() != 0 {
				t.Errorf("pre-canceled context must not perform I/O, got %d requests", calls.Load())
			}
			assertNoPingLeak(t, err)
		})
	}
}

func TestPingPutContextCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	var calls atomic.Int32
	store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))

	go func() {
		<-started
		cancel()
	}()

	err := store.Ping(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Ping error = %v, want context.Canceled", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Ping error must not be reported as a deadline: %v", err)
	}
	if calls.Load() != 1 {
		t.Errorf("Ping write attempts = %d, want 1", calls.Load())
	}
	if !strings.Contains(err.Error(), "ping write") {
		t.Errorf("Ping error should name the write stage, got %v", err)
	}
	assertNoPingLeak(t, err)
}

func TestPingPutContextDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		var calls atomic.Int32
		store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			<-r.Context().Done()
			return nil, r.Context().Err()
		}))

		err := store.Ping(ctx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Ping error = %v, want context.DeadlineExceeded", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("Ping error must not be reported as cancellation: %v", err)
		}
		if calls.Load() != 1 {
			t.Errorf("Ping write attempts = %d, want 1", calls.Load())
		}
		if !strings.Contains(err.Error(), "ping write") {
			t.Errorf("Ping error should name the write stage, got %v", err)
		}
		assertNoPingLeak(t, err)
	})
}

func TestPingCleanupContextCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var puts, deletes atomic.Int32
	store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case http.MethodPut:
			puts.Add(1)
			return pingDiagnosticResponse(r, http.StatusOK, ""), nil
		case http.MethodDelete:
			deletes.Add(1)
			cancel()
			<-r.Context().Done()
			return nil, r.Context().Err()
		default:
			t.Errorf("unexpected S3 method %s", r.Method)
			return pingDiagnosticResponse(r, http.StatusMethodNotAllowed, ""), nil
		}
	}))

	err := store.Ping(ctx)
	if !errors.Is(err, ErrProbeCleanup) {
		t.Fatalf("Ping cleanup error = %v, want ErrProbeCleanup", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Ping cleanup error = %v, want context.Canceled cause", err)
	}
	if puts.Load() != 1 || deletes.Load() != 1 {
		t.Errorf("Ping requests = %d puts / %d deletes, want 1 / 1", puts.Load(), deletes.Load())
	}
	if !strings.Contains(err.Error(), "ping cleanup") {
		t.Errorf("Ping error should name the cleanup stage, got %v", err)
	}
	assertNoPingLeak(t, err)
}

func TestPingCleanupContextDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		var puts, deletes atomic.Int32
		store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.Method {
			case http.MethodPut:
				puts.Add(1)
				return pingDiagnosticResponse(r, http.StatusOK, ""), nil
			case http.MethodDelete:
				deletes.Add(1)
				<-r.Context().Done()
				return nil, r.Context().Err()
			default:
				t.Errorf("unexpected S3 method %s", r.Method)
				return pingDiagnosticResponse(r, http.StatusMethodNotAllowed, ""), nil
			}
		}))

		err := store.Ping(ctx)
		if !errors.Is(err, ErrProbeCleanup) {
			t.Fatalf("Ping cleanup error = %v, want ErrProbeCleanup", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Ping cleanup error = %v, want context.DeadlineExceeded cause", err)
		}
		if puts.Load() != 1 || deletes.Load() != 1 {
			t.Errorf("Ping requests = %d puts / %d deletes, want 1 / 1", puts.Load(), deletes.Load())
		}
		assertNoPingLeak(t, err)
	})
}
