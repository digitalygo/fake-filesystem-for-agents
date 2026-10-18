package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

type readyzRepo struct {
	*hRepo
	pingFn    func(context.Context) error
	rootFn    func(context.Context) (*repository.VFSNode, error)
	pingCalls atomic.Int32
	rootCalls atomic.Int32
}

func newReadyzRepo() *readyzRepo {
	return &readyzRepo{hRepo: &hRepo{
		nodes: map[string]*repository.VFSNode{
			"/": {
				ID:           "root-id",
				AbsolutePath: "/",
				Kind:         domain.KindDirectory,
				CreatedAt:    time.Unix(0, 0),
				UpdatedAt:    time.Unix(0, 0),
			},
		},
		blobs:  map[string]*repository.BlobRecord{},
		rootOK: true,
	}}
}

func (r *readyzRepo) Ping(ctx context.Context) error {
	r.pingCalls.Add(1)
	if r.pingFn != nil {
		return r.pingFn(ctx)
	}
	return r.hRepo.Ping(ctx)
}

func (r *readyzRepo) Root(ctx context.Context) (*repository.VFSNode, error) {
	r.rootCalls.Add(1)
	if r.rootFn != nil {
		return r.rootFn(ctx)
	}
	return r.hRepo.Root(ctx)
}

type readyzBlob struct {
	*hBlob
	pingFn    func(context.Context) error
	pingCalls atomic.Int32
}

func newReadyzBlob() *readyzBlob {
	return &readyzBlob{hBlob: &hBlob{data: map[string][]byte{}}}
}

func (b *readyzBlob) Ping(ctx context.Context) error {
	b.pingCalls.Add(1)
	if b.pingFn != nil {
		return b.pingFn(ctx)
	}
	return b.hBlob.Ping(ctx)
}

type readyzConverter struct {
	convertOKConverter
	pingFn    func(context.Context) error
	pingCalls atomic.Int32
}

func newReadyzConverter() *readyzConverter {
	return &readyzConverter{}
}

func (c *readyzConverter) Ping(ctx context.Context) error {
	c.pingCalls.Add(1)
	if c.pingFn != nil {
		return c.pingFn(ctx)
	}
	return nil
}

var _ converter.Converter = (*readyzConverter)(nil)

func newReadyzHandler(repo repository.Repository, store blob.Store, conv converter.Converter, timeout time.Duration) *handler {
	return &handler{
		repo:             repo,
		blob:             store,
		converter:        conv,
		readinessTimeout: timeout,
	}
}

type readyzResponse struct {
	Status string   `json:"status"`
	Errors []string `json:"errors"`
}

func serveReadyz(ctx context.Context, h *handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.readyz(rec, req)
	return rec
}

func decodeReadyz(t *testing.T, rec *httptest.ResponseRecorder) readyzResponse {
	t.Helper()
	var body readyzResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode readiness body %q: %v", rec.Body.String(), err)
	}
	return body
}
