// Package httpserver provides the HTTP server wrapper.
// Plan 1 bootstrap: basic Server type with safe timeout defaults and
// explicit host binding. Real routing added in later plans.
//
// The server binds to 127.0.0.1 by default for safety during development.
// Containerized deployments must use "0.0.0.0" to accept connections from
// other containers on the Docker network. See compose.yaml for the agreed
// host/port environment contract.
package httpserver

import (
	"context"
	"net"
	"net/http"
	"time"
)

// Server wraps the standard library HTTP server with safe timeout defaults.
type Server struct {
	srv   *http.Server
	ready bool
}

// New creates a Server bound to the given host and port with safe defaults.
// host should be "127.0.0.1" for local development or "0.0.0.0" for
// containerized deployment.
func New(host, port string, handler http.Handler) *Server {
	addr := net.JoinHostPort(host, port)
	return &Server{
		srv: &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadTimeout:       15 * time.Minute,
			ReadHeaderTimeout: 10 * time.Second,
			WriteTimeout:      15 * time.Minute,
			IdleTimeout:       60 * time.Second,
		},
	}
}

// ListenAndServe starts the HTTP server and blocks until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return s.srv.Shutdown(shutdownCtx)
	}
}

// SetReady marks the server as ready to serve traffic.
func (s *Server) SetReady() {
	s.ready = true
}

// Ready returns whether the server is ready.
func (s *Server) Ready() bool {
	return s.ready
}
