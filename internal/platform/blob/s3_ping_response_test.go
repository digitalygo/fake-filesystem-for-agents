package blob

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestPingClassifiesWriteResponses(t *testing.T) {
	t.Parallel()

	const slowDownBody = `<?xml version="1.0" encoding="UTF-8"?><Error><Code>SlowDown</Code><Message>Reduce your request rate</Message><RequestId>` + pingDiagnosticRequestID + `</RequestId></Error>`

	tests := []struct {
		name        string
		status      int
		body        string
		want        error
		wantGeneric bool
	}{
		{"unauthorized", http.StatusUnauthorized, "", ErrAccessDenied, false},
		{"forbidden", http.StatusForbidden, "", ErrAccessDenied, false},
		{"not found", http.StatusNotFound, "", ErrNotFound, false},
		{"internal error", http.StatusInternalServerError, "", ErrUnavailable, false},
		{"bad gateway", http.StatusBadGateway, "", ErrUnavailable, false},
		{"service unavailable", http.StatusServiceUnavailable, "", ErrUnavailable, false},
		{"gateway timeout", http.StatusGatewayTimeout, "", ErrUnavailable, false},
		{"request timeout", http.StatusRequestTimeout, "", ErrUnavailable, false},
		{"too many requests", http.StatusTooManyRequests, "", ErrUnavailable, false},
		{"slow down with 400", http.StatusBadRequest, slowDownBody, ErrUnavailable, false},
		{"unknown status", http.StatusTeapot, "unknown response " + pingDiagnosticSignedURL, nil, true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32
			store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return pingDiagnosticResponse(r, tt.status, tt.body), nil
			}))

			err := store.Ping(context.Background())
			if err == nil {
				t.Fatal("Ping should fail")
			}
			if tt.wantGeneric {
				for _, sentinel := range []error{ErrAccessDenied, ErrUnavailable, ErrNotFound, ErrProbeCleanup} {
					if errors.Is(err, sentinel) {
						t.Errorf("unknown response must not map to %v: %v", sentinel, err)
					}
				}
			} else if !errors.Is(err, tt.want) {
				t.Errorf("Ping error = %v, want %v", err, tt.want)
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
}

func TestPingClassifiesCleanupResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		status    int
		want      error
		generic   bool
		sentinels []error
	}{
		{"forbidden", http.StatusForbidden, ErrAccessDenied, false, nil},
		{"not found", http.StatusNotFound, ErrNotFound, false, nil},
		{"internal error", http.StatusInternalServerError, ErrUnavailable, false, nil},
		{"unknown", http.StatusTeapot, nil, true, []error{ErrAccessDenied, ErrUnavailable, ErrNotFound}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var puts, deletes atomic.Int32
			store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.Method {
				case http.MethodPut:
					puts.Add(1)
					return pingDiagnosticResponse(r, http.StatusOK, ""), nil
				case http.MethodDelete:
					deletes.Add(1)
					return pingDiagnosticResponse(r, tt.status, "cleanup body "+pingDiagnosticSignedURL), nil
				default:
					t.Errorf("unexpected S3 method %s", r.Method)
					return pingDiagnosticResponse(r, http.StatusMethodNotAllowed, ""), nil
				}
			}))

			err := store.Ping(context.Background())
			if !errors.Is(err, ErrProbeCleanup) {
				t.Fatalf("Ping cleanup error = %v, want ErrProbeCleanup", err)
			}
			if tt.generic {
				for _, sentinel := range tt.sentinels {
					if errors.Is(err, sentinel) {
						t.Errorf("unknown cleanup failure must not map to %v: %v", sentinel, err)
					}
				}
			} else if !errors.Is(err, tt.want) {
				t.Errorf("Ping cleanup error = %v, want %v", err, tt.want)
			}
			if puts.Load() != 1 || deletes.Load() != 1 {
				t.Errorf("Ping requests = %d puts / %d deletes, want 1 / 1", puts.Load(), deletes.Load())
			}
			if !strings.Contains(err.Error(), "ping cleanup") {
				t.Errorf("Ping error should name the cleanup stage, got %v", err)
			}
			assertNoPingLeak(t, err)
		})
	}
}

func TestPingResponseErrorBeatsCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		return pingDiagnosticResponse(r, http.StatusForbidden, "denied "+pingDiagnosticRequestID), nil
	}))

	err := store.Ping(ctx)
	if !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("Ping error = %v, want ErrAccessDenied", err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("real response error must not become a context timeout: %v", err)
	}
	assertNoPingLeak(t, err)
}

func TestPingResponseErrorBeatsDeadlineNearExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		store := newPingDiagnosticStore(pingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			// Let the deadline expire while the request is in flight, then
			// return the service's actual answer.
			<-r.Context().Done()
			return pingDiagnosticResponse(r, http.StatusServiceUnavailable, ""), nil
		}))

		err := store.Ping(ctx)
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Ping error = %v, want ErrUnavailable", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("real response error must not become a context timeout: %v", err)
		}
		assertNoPingLeak(t, err)
	})
}

func TestClassifyPingErrorResponseStatusBeatsNetworkTimeout(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	timeoutErr := pingTransportTimeout(http.MethodPut)

	tests := []struct {
		name    string
		status  int
		want    error
		generic bool
	}{
		{"unauthorized", http.StatusUnauthorized, ErrAccessDenied, false},
		{"forbidden", http.StatusForbidden, ErrAccessDenied, false},
		{"not found", http.StatusNotFound, ErrNotFound, false},
		{"request timeout", http.StatusRequestTimeout, ErrUnavailable, false},
		{"too many requests", http.StatusTooManyRequests, ErrUnavailable, false},
		{"internal error", http.StatusInternalServerError, ErrUnavailable, false},
		{"bad gateway", http.StatusBadGateway, ErrUnavailable, false},
		{"service unavailable", http.StatusServiceUnavailable, ErrUnavailable, false},
		{"gateway timeout", http.StatusGatewayTimeout, ErrUnavailable, false},
		{"unclassified client error", http.StatusBadRequest, nil, true},
	}

	contexts := []struct {
		name string
		ctx  context.Context
	}{
		{"live context", context.Background()},
		{"canceled parent", canceledCtx},
	}

	for _, tt := range tests {
		tt := tt
		for _, cc := range contexts {
			cc := cc
			t.Run(tt.name+"/"+cc.name, func(t *testing.T) {
				t.Parallel()

				err := classifyPingError(cc.ctx, pingStageWrite, pingDiagnosticHTTPError(tt.status, timeoutErr))
				if tt.generic {
					for _, sentinel := range []error{ErrAccessDenied, ErrUnavailable, ErrNotFound, ErrProbeCleanup} {
						if errors.Is(err, sentinel) {
							t.Errorf("unclassified response must not map to %v: %v", sentinel, err)
						}
					}
				} else if !errors.Is(err, tt.want) {
					t.Errorf("classifyPingError error = %v, want %v", err, tt.want)
				}
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
					t.Errorf("real HTTP response must not become a context cause: %v", err)
				}
				if !strings.Contains(err.Error(), pingStageWrite) {
					t.Errorf("error should name the write stage, got %v", err)
				}
				assertNoPingLeak(t, err)
			})
		}
	}
}
