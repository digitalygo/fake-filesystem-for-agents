package httpserver_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/httpserver"
)

func TestNew_ReturnsNonNil(t *testing.T) {
	t.Parallel()
	s := httpserver.New("127.0.0.1", "8080", http.NewServeMux())
	if s == nil {
		t.Fatal("New() returned nil")
	}
}

func TestReady_DefaultFalse(t *testing.T) {
	t.Parallel()
	s := httpserver.New("127.0.0.1", "8080", http.NewServeMux())
	if s.Ready() {
		t.Error("server should not be ready before SetReady()")
	}
}

func TestSetReady(t *testing.T) {
	t.Parallel()
	s := httpserver.New("127.0.0.1", "8080", http.NewServeMux())
	s.SetReady()
	if !s.Ready() {
		t.Error("server should be ready after SetReady()")
	}
}

func TestListenAndServe_ShutdownOnCancel(t *testing.T) {
	t.Parallel()
	s := httpserver.New("127.0.0.1", "0", http.NewServeMux())

	ctx, cancel := context.WithCancel(context.Background())

	errCh := make(chan error, 1)
	go func() {
		errCh <- s.ListenAndServe(ctx)
	}()

	// Give the server a moment to start listening.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			t.Errorf("unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not shut down in time")
	}
}

func TestNew_RequiresHostAndPort(t *testing.T) {
	t.Parallel()
	// Zero port: OS assigns a random port — should still work.
	s := httpserver.New("127.0.0.1", "0", http.NewServeMux())
	if s == nil {
		t.Fatal("New with port '0' returned nil")
	}
}
