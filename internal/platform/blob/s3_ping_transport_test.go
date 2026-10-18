package blob

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type pingTimeoutError struct {
	message string
}

func (e pingTimeoutError) Error() string   { return e.message }
func (e pingTimeoutError) Timeout() bool   { return true }
func (e pingTimeoutError) Temporary() bool { return true }

type pingConnectionError struct {
	message string
}

func (e pingConnectionError) Error() string         { return e.message }
func (e pingConnectionError) ConnectionError() bool { return true }

func pingTransportTimeout(op string) error {
	return &url.Error{
		Op:  op,
		URL: pingDiagnosticSignedURL,
		Err: pingTimeoutError{message: pingDiagnosticNetworkDetail},
	}
}

func TestPingClassifiesTransportFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want error
	}{
		{"timeout", pingTimeoutError{message: pingDiagnosticNetworkDetail}, context.DeadlineExceeded},
		{"connection", errors.New("connection refused for " + pingDiagnosticSignedURL), ErrUnavailable},
		{"dns", &net.DNSError{Err: "no such host", Name: pingDiagnosticBucket, Server: pingDiagnosticSignedURL}, ErrUnavailable},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return nil, tt.err
			}))

			err := store.Ping(context.Background())
			if !errors.Is(err, tt.want) {
				t.Fatalf("Ping error = %v, want %v", err, tt.want)
			}
			if errors.Is(err, ErrAccessDenied) || errors.Is(err, ErrNotFound) {
				t.Errorf("transport failure mapped too specifically: %v", err)
			}
			if tt.want == context.DeadlineExceeded {
				if errors.Is(err, ErrUnavailable) {
					t.Errorf("network timeout must not be reported as unavailable: %v", err)
				}
				if errors.Is(err, context.Canceled) {
					t.Errorf("network timeout must not be reported as cancellation: %v", err)
				}
			} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				t.Errorf("non-timeout transport failure mapped to a context cause: %v", err)
			}
			if !strings.Contains(err.Error(), pingStageWrite) {
				t.Errorf("Ping error should name the write stage, got %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("Ping write attempts = %d, want 1", calls.Load())
			}
			assertNoPingLeak(t, err)
		})
	}
}

func TestPingTransportTimeoutOnWrite(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, pingTransportTimeout(r.Method)
	}))

	err := store.Ping(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Ping error = %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("network timeout must not be reported as unavailable: %v", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("network timeout must not be reported as cancellation: %v", err)
	}
	if got, want := err.Error(), fmt.Sprintf("blob: s3 %s: %v", pingStageWrite, context.DeadlineExceeded); got != want {
		t.Errorf("Ping error = %q, want %q", got, want)
	}
	if calls.Load() != 1 {
		t.Errorf("Ping write attempts = %d, want 1", calls.Load())
	}
	assertNoPingLeak(t, err)
}

func TestPingTransportTimeoutOnCleanup(t *testing.T) {
	t.Parallel()

	var puts, deletes atomic.Int32
	store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case http.MethodPut:
			puts.Add(1)
			return pingDiagnosticResponse(r, http.StatusOK, ""), nil
		case http.MethodDelete:
			deletes.Add(1)
			return nil, pingTransportTimeout(r.Method)
		default:
			t.Errorf("unexpected S3 method %s", r.Method)
			return pingDiagnosticResponse(r, http.StatusMethodNotAllowed, ""), nil
		}
	}))

	err := store.Ping(context.Background())
	if !errors.Is(err, ErrProbeCleanup) {
		t.Fatalf("Ping cleanup error = %v, want ErrProbeCleanup", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Ping cleanup error = %v, want context.DeadlineExceeded cause", err)
	}
	if errors.Is(err, ErrUnavailable) {
		t.Errorf("network timeout must not be reported as unavailable: %v", err)
	}
	if errors.Is(err, ErrAccessDenied) || errors.Is(err, ErrNotFound) {
		t.Errorf("network timeout mapped too specifically: %v", err)
	}
	if !strings.Contains(err.Error(), pingStageCleanup) {
		t.Errorf("Ping error should name the cleanup stage, got %v", err)
	}
	if puts.Load() != 1 || deletes.Load() != 1 {
		t.Errorf("Ping requests = %d puts / %d deletes, want 1 / 1", puts.Load(), deletes.Load())
	}
	assertNoPingLeak(t, err)
}

func TestPingContextCauseRecognition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want error
	}{
		{"plain error", errors.New("failure"), nil},
		{"wrapped cancel", fmt.Errorf("outer: %w", context.Canceled), context.Canceled},
		{"wrapped deadline", fmt.Errorf("outer: %w", context.DeadlineExceeded), context.DeadlineExceeded},
		{"smithy canceled", &smithy.CanceledError{}, context.Canceled},
		{"deadline wins", fmt.Errorf("both: %w and %w", context.Canceled, context.DeadlineExceeded), context.DeadlineExceeded},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := pingContextCause(tt.err); got != tt.want {
				t.Errorf("pingContextCause(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestPingNetworkTimeoutRecognition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"net timeout", pingTimeoutError{message: "timeout"}, true},
		{"url timeout", pingTransportTimeout(http.MethodPut), true},
		{"wrapped timeout", fmt.Errorf("outer: %w", pingTimeoutError{message: "timeout"}), true},
		{"dns timeout", &net.DNSError{Err: "timeout", Name: pingDiagnosticBucket, IsTimeout: true}, true},
		{"dns not found", &net.DNSError{Err: "no such host", Name: pingDiagnosticBucket}, false},
		{"connection", pingConnectionError{message: "connection"}, false},
		{"plain error", errors.New("plain"), false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isPingNetworkTimeout(tt.err); got != tt.want {
				t.Errorf("isPingNetworkTimeout(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestPingTransportFailureRecognition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"request send", &smithyhttp.RequestSendError{Err: errors.New("send failed")}, true},
		{"connection flag", pingConnectionError{message: "connection"}, true},
		{"url error", &url.Error{Op: "Get", URL: "https://s3.invalid", Err: errors.New("failed")}, true},
		{"net error", pingTimeoutError{message: "timeout"}, true},
		{"plain error", errors.New("plain"), false},
		{"context error", context.Canceled, false},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isPingTransportFailure(tt.err); got != tt.want {
				t.Errorf("isPingTransportFailure(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
