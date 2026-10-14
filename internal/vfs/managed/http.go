package managed

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

type Backend interface {
	Resource(context.Context, Scope, string) (*ResourceState, error)
	Register(context.Context, Scope, string) (*Scope, error)
	Read(context.Context, Scope, string, string, int64, int) (*ReadResult, error)
	Inventory(context.Context, Scope, InventoryQuery) (*Inventory, error)
	Receipt(context.Context, Scope, string) (*Receipt, error)
	Acquire(context.Context, Principal, Scope, Acquire) (*LeaseResult, error)
	Renew(context.Context, Principal, Scope, LeaseChange) (*LeaseResult, error)
	Release(context.Context, Principal, Scope, Grant) error
	Mutate(context.Context, Principal, Scope, Mutation) (*Receipt, error)
}
type Handler struct {
	backend    Backend
	principals []Principal
	mux        *http.ServeMux
}

func NewHandler(backend Backend, principals []Principal) http.Handler {
	h := &Handler{backend: backend, principals: principals, mux: http.NewServeMux()}
	const base = "/v1/managed/{namespace}/{workspace_id}"
	h.mux.HandleFunc("POST "+base+"/scope", h.scope)
	h.mux.HandleFunc("GET "+base+"/leases/resource", h.resource)
	h.mux.HandleFunc("GET "+base+"/documents/{handle}", h.read)
	h.mux.HandleFunc("GET "+base+"/documents", h.read)
	h.mux.HandleFunc("GET "+base+"/inventory", h.inventory)
	h.mux.HandleFunc("GET "+base+"/mutations/{mutation_id}", h.receipt)
	h.mux.HandleFunc("POST "+base+"/mutations", h.mutate)
	h.mux.HandleFunc("POST "+base+"/leases/acquire", h.acquire)
	h.mux.HandleFunc("POST "+base+"/leases/renew", h.renew)
	h.mux.HandleFunc("POST "+base+"/leases/release", h.release)
	return h
}
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A 1 GB plaintext body can expand sixfold as escaped JSON. This is a
	// transport bound, not silent content truncation. PostgreSQL's own text
	// size constraint can still return a typed failure for oversized content.
	r.Body = http.MaxBytesReader(w, r.Body, 6_001_048_576)
	h.mux.ServeHTTP(w, r)
}
func scopeFrom(r *http.Request) Scope {
	return Scope{Namespace: r.PathValue("namespace"), WorkspaceID: r.PathValue("workspace_id")}
}
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, capability string) (Principal, Scope, bool) {
	p, ok := authenticate(r, h.principals)
	scope := scopeFrom(r)
	if !ok {
		respond(w, http.StatusUnauthorized, map[string]any{"error": &Error{Code: "forbidden_scope", Message: "service authentication required"}})
		return p, scope, false
	}
	if err := scope.validate(); err != nil {
		respondError(w, err)
		return p, scope, false
	}
	if !p.allowed(scope) || capability != "" && !p.has(capability) {
		respondError(w, fail("forbidden_scope", "service capability does not permit this action"))
		return p, scope, false
	}
	return p, scope, true
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		respondError(w, fail("invalid_request", "invalid JSON request"))
		return false
	}
	var trailing any
	if err := d.Decode(&trailing); !errors.Is(err, io.EOF) {
		respondError(w, fail("invalid_request", "request must contain exactly one JSON value"))
		return false
	}
	return true
}
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func respondError(w http.ResponseWriter, err error) {
	e, ok := safeError(err).(*Error)
	if !ok {
		e = &Error{Code: "transient_failure", Message: "managed storage unavailable"}
	}
	status := http.StatusServiceUnavailable
	switch e.Code {
	case "invalid_request":
		status = 400
	case "not_found":
		status = 404
	case "already_exists", "revision_conflict", "lease_lost", "idempotency_conflict":
		status = 409
	case "immutable", "forbidden_scope":
		status = 403
	}
	respond(w, status, map[string]any{"error": e})
}
func (h *Handler) scope(w http.ResponseWriter, r *http.Request) {
	_, s, ok := h.authorize(w, r, "lifecycle")
	if !ok {
		return
	}
	var req struct {
		RootPath string `json:"root_path"`
	}
	if !decode(w, r, &req) {
		return
	}
	out, err := h.backend.Register(r.Context(), s, req.RootPath)
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
func integer(r *http.Request, key string, defaultValue int64) (int64, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return defaultValue, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fail("invalid_request", "invalid numeric query parameter")
	}
	return n, nil
}
func (h *Handler) read(w http.ResponseWriter, r *http.Request) {
	_, s, ok := h.authorize(w, r, "read")
	if !ok {
		return
	}
	offset, err := integer(r, "offset", 0)
	if err != nil {
		respondError(w, err)
		return
	}
	limit, err := integer(r, "limit", 1<<20)
	if err != nil || limit < 1 || limit > 8<<20 {
		respondError(w, fail("invalid_request", "invalid read limit"))
		return
	}
	out, err := h.backend.Read(r.Context(), s, r.PathValue("handle"), r.URL.Query().Get("path"), offset, int(limit))
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
func (h *Handler) inventory(w http.ResponseWriter, r *http.Request) {
	_, s, ok := h.authorize(w, r, "read")
	if !ok {
		return
	}
	limit, err := integer(r, "limit", 100)
	if err != nil || limit < 1 || limit > 1000 {
		respondError(w, fail("invalid_request", "invalid inventory limit"))
		return
	}
	out, err := h.backend.Inventory(r.Context(), s, InventoryQuery{Kind: r.URL.Query().Get("kind"), Query: r.URL.Query().Get("query"), Cursor: r.URL.Query().Get("cursor"), Limit: int(limit)})
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
func (h *Handler) receipt(w http.ResponseWriter, r *http.Request) {
	_, s, ok := h.authorize(w, r, "read")
	if !ok {
		return
	}
	out, err := h.backend.Receipt(r.Context(), s, r.PathValue("mutation_id"))
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
func (h *Handler) mutate(w http.ResponseWriter, r *http.Request) {
	p, s, ok := h.authorize(w, r, "")
	if !ok {
		return
	}
	var req Mutation
	if !decode(w, r, &req) {
		return
	}
	out, err := h.backend.Mutate(r.Context(), p, s, req)
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
func (h *Handler) acquire(w http.ResponseWriter, r *http.Request) {
	p, s, ok := h.authorize(w, r, "")
	if !ok {
		return
	}
	var req Acquire
	if !decode(w, r, &req) {
		return
	}
	out, err := h.backend.Acquire(r.Context(), p, s, req)
	if err != nil {
		respondError(w, err)
		return
	}
	status := 200
	if out.Status == "queued" {
		status = 202
	}
	respond(w, status, out)
}
func (h *Handler) renew(w http.ResponseWriter, r *http.Request) {
	p, s, ok := h.authorize(w, r, "")
	if !ok {
		return
	}
	var req LeaseChange
	if !decode(w, r, &req) {
		return
	}
	out, err := h.backend.Renew(r.Context(), p, s, req)
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
func (h *Handler) release(w http.ResponseWriter, r *http.Request) {
	p, s, ok := h.authorize(w, r, "")
	if !ok {
		return
	}
	var req LeaseChange
	if !decode(w, r, &req) {
		return
	}
	if err := h.backend.Release(r.Context(), p, s, req.Grant); err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, map[string]bool{"released": true})
}

func (h *Handler) resource(w http.ResponseWriter, r *http.Request) {
	_, s, ok := h.authorize(w, r, "read")
	if !ok {
		return
	}
	out, err := h.backend.Resource(r.Context(), s, r.URL.Query().Get("resource"))
	if err != nil {
		respondError(w, err)
		return
	}
	respond(w, 200, out)
}
