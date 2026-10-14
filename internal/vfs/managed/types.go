// Package managed implements scoped, exact and fenced integration access to
// Markdown held in the existing FFS vfs_nodes table. It is not a second store.
package managed

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string        { return e.Code + ": " + e.Message }
func fail(code, message string) error { return &Error{Code: code, Message: message} }

type Scope struct {
	Namespace         string `json:"namespace"`
	WorkspaceID       string `json:"workspace_id"`
	RootPath          string `json:"root_path"`
	InventoryRevision int64  `json:"inventory_revision"`
}

func (s Scope) key() string { return s.Namespace + "/" + s.WorkspaceID }
func identifier(s string) bool {
	if s == "" || len(s) > 200 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}
func (s Scope) validate() error {
	if !identifier(s.Namespace) || !identifier(s.WorkspaceID) || s.Namespace == "." || s.Namespace == ".." || s.WorkspaceID == "." || s.WorkspaceID == ".." {
		return fail("forbidden_scope", "invalid namespace or workspace")
	}
	return nil
}
func (s Scope) root() string { return "/workspaces/" + s.WorkspaceID + "/wiki" }
func relative(p string) bool {
	if p == "" || len(p) > 4096 || !utf8.ValidString(p) || strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
func validDocumentPath(kind, p string) bool {
	if !relative(p) {
		return false
	}
	if kind == "artifact" {
		return strings.HasPrefix(p, "artifacts/")
	}
	return kind == "raw" && (strings.HasPrefix(p, "inbox/") || strings.HasPrefix(p, "raw/") || strings.HasPrefix(p, "outbox/"))
}
func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func hash(v any) string      { b, _ := json.Marshal(v); return digest(string(b)) }

type Document struct {
	Handle     string `json:"handle"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Revision   int64  `json:"revision"`
	Checksum   string `json:"checksum"`
	TotalBytes int64  `json:"total_bytes"`
}
type ReadResult struct {
	Document
	Content    string `json:"content"`
	Offset     int64  `json:"offset"`
	NextOffset *int64 `json:"next_offset"`
	IsComplete bool   `json:"is_complete"`
}

func chunk(d Document, content string, offset int64, limit int) (*ReadResult, error) {
	if limit == 0 {
		limit = 1 << 20
	}
	if offset < 0 || offset > int64(len(content)) || limit < 1 || limit > 8<<20 {
		return nil, fail("invalid_request", "invalid byte range")
	}
	if offset < int64(len(content)) && !utf8.RuneStart(content[offset]) {
		return nil, fail("invalid_request", "offset is inside a UTF-8 codepoint")
	}
	end := offset + int64(limit)
	if end > int64(len(content)) {
		end = int64(len(content))
	}
	for end < int64(len(content)) && end > offset && !utf8.RuneStart(content[end]) {
		end--
	}
	if end == offset && end < int64(len(content)) {
		return nil, fail("invalid_request", "limit is smaller than the next UTF-8 codepoint")
	}
	r := &ReadResult{Document: d, Content: content[offset:end], Offset: offset, IsComplete: end == int64(len(content))}
	if !r.IsComplete {
		r.NextOffset = &end
	}
	return r, nil
}

type Inventory struct {
	Entries           []Document `json:"entries"`
	InventoryRevision int64      `json:"inventory_revision"`
	ExaminedCount     int64      `json:"examined_count"`
	TotalCount        int64      `json:"total_count"`
	IsComplete        bool       `json:"is_complete"`
	NextCursor        *string    `json:"next_cursor"`
}
type InventoryQuery struct {
	Kind   string
	Query  string
	Cursor string
	Limit  int
}
type Grant struct {
	LeaseRequestID string    `json:"lease_request_id"`
	Resource       string    `json:"resource"`
	Holder         string    `json:"holder"`
	OperationID    string    `json:"operation_id"`
	Fence          int64     `json:"fence"`
	ExpiresAt      time.Time `json:"expires_at"`
}
type ResourceState struct {
	Resource string `json:"resource"`
	Fence    int64  `json:"fence"`
}

type Acquire struct {
	ExpectedFence  *int64 `json:"expected_fence"`
	LeaseRequestID string `json:"lease_request_id"`
	Resource       string `json:"resource"`
	Holder         string `json:"holder"`
	OperationID    string `json:"operation_id"`
	Priority       string `json:"priority"`
	TTLSeconds     int    `json:"ttl_seconds"`
}
type LeaseResult struct {
	Status string `json:"status"`
	Grant  *Grant `json:"grant"`
}
type LeaseChange struct {
	Grant      Grant `json:"grant"`
	TTLSeconds int   `json:"ttl_seconds,omitempty"`
}
type Mutation struct {
	MutationID       string `json:"mutation_id"`
	Operation        string `json:"operation"`
	Kind             string `json:"kind,omitempty"`
	Path             string `json:"path,omitempty"`
	Handle           string `json:"handle,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	Content          string `json:"content,omitempty"`
	Grant            Grant  `json:"grant"`
}
type Receipt struct {
	MutationID string `json:"mutation_id"`
	Status     string `json:"status"`
	Handle     string `json:"handle"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Revision   int64  `json:"revision"`
	Checksum   string `json:"checksum"`
	Deleted    bool   `json:"deleted"`
}

func (m Mutation) requestHash() string { m.Grant = Grant{}; return hash(m) }
func validateTTL(ttl *int) error {
	if *ttl == 0 {
		*ttl = 30
	}
	if *ttl < 1 || *ttl > 300 {
		return fail("invalid_request", "ttl_seconds must be 1..300")
	}
	return nil
}
func (g Grant) valid() bool {
	return identifier(g.LeaseRequestID) && identifier(g.Holder) && identifier(g.OperationID) && g.Fence > 0 && validResource(g.Resource)
}
func validResource(s string) bool {
	if strings.HasPrefix(s, "path:") {
		return relative(strings.TrimPrefix(s, "path:"))
	}
	return strings.HasPrefix(s, "handle:") && identifier(strings.TrimPrefix(s, "handle:"))
}
func (a *Acquire) validate() error {
	if a.ExpectedFence == nil || *a.ExpectedFence < 0 {
		return fail("invalid_request", "expected_fence is required and must be nonnegative")
	}
	if !identifier(a.LeaseRequestID) || !identifier(a.Holder) || !identifier(a.OperationID) || !validResource(a.Resource) {
		return fail("invalid_request", "invalid lease request")
	}
	if a.Priority != "retrieval" && a.Priority != "outbox" && a.Priority != "lifecycle" {
		return fail("invalid_request", "invalid priority")
	}
	return validateTTL(&a.TTLSeconds)
}
func (m Mutation) validate() error {
	if !identifier(m.MutationID) || !m.Grant.valid() || !utf8.ValidString(m.Content) || strings.ContainsRune(m.Content, 0) {
		return fail("invalid_request", "invalid mutation")
	}
	switch m.Operation {
	case "create":
		if !validDocumentPath(m.Kind, m.Path) || m.Handle != "" || m.ExpectedRevision != 0 || m.Kind == "raw" && !strings.HasPrefix(m.Path, "inbox/") {
			return fail("invalid_request", "invalid create")
		}
	case "update", "move", "delete":
		if !identifier(m.Handle) || m.ExpectedRevision < 1 {
			return fail("invalid_request", "handle and expected_revision required")
		}
		if m.Operation == "move" && !relative(m.Path) {
			return fail("invalid_request", "invalid move path")
		}
	default:
		return fail("invalid_request", "invalid operation")
	}
	return nil
}
func resourceFor(m Mutation) string {
	if m.Operation == "create" {
		return "path:" + m.Path
	}
	return "handle:" + m.Handle
}
func safeError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*Error); ok {
		return err
	}
	return fail("transient_failure", fmt.Sprint("managed storage unavailable"))
}
