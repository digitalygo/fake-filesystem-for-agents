package managed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeBackend struct {
	err    error
	queued bool
	calls  int
}

func (f *fakeBackend) Register(context.Context, Scope, string) (*Scope, error) {
	f.calls++
	return &Scope{}, f.err
}
func (f *fakeBackend) Read(context.Context, Scope, string, string, int64, int) (*ReadResult, error) {
	f.calls++
	return &ReadResult{IsComplete: true}, f.err
}
func (f *fakeBackend) Inventory(context.Context, Scope, InventoryQuery) (*Inventory, error) {
	f.calls++
	return &Inventory{Entries: []Document{}, IsComplete: true}, f.err
}
func (f *fakeBackend) Receipt(context.Context, Scope, string) (*Receipt, error) {
	f.calls++
	return &Receipt{Status: "applied"}, f.err
}
func (f *fakeBackend) Resource(context.Context, Scope, string) (*ResourceState, error) {
	f.calls++
	return &ResourceState{}, f.err
}
func (f *fakeBackend) Acquire(context.Context, Principal, Scope, Acquire) (*LeaseResult, error) {
	f.calls++
	status := "granted"
	if f.queued {
		status = "queued"
	}
	return &LeaseResult{Status: status}, f.err
}
func (f *fakeBackend) Renew(context.Context, Principal, Scope, LeaseChange) (*LeaseResult, error) {
	f.calls++
	return &LeaseResult{Status: "granted"}, f.err
}
func (f *fakeBackend) Release(context.Context, Principal, Scope, Grant) error {
	f.calls++
	return f.err
}
func (f *fakeBackend) Mutate(context.Context, Principal, Scope, Mutation) (*Receipt, error) {
	f.calls++
	return &Receipt{Status: "applied"}, f.err
}
func request(h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestHTTPRoutesAuthenticationStrictJSONAndErrors(t *testing.T) {
	f := &fakeBackend{}
	token := "synthetic-http-token"
	p := Principal{TokenSHA256: digest(token), Namespace: "envai", Workspaces: []string{"wsp_fixture"}, Capabilities: []string{"read", "artifact_write", "outbox", "lifecycle"}}
	h := NewHandler(f, []Principal{p})
	base := "/v1/managed/envai/wsp_fixture"
	routes := []struct{ method, path, body string }{{"POST", "/scope", "{}"}, {"GET", "/documents/doc_x", ""}, {"GET", "/documents?path=artifacts/a.md", ""}, {"GET", "/inventory", ""}, {"GET", "/mutations/id", ""}, {"GET", "/leases/resource?resource=path:artifacts/a.md", ""}, {"POST", "/mutations", "{}"}, {"POST", "/leases/acquire", "{}"}, {"POST", "/leases/renew", "{}"}, {"POST", "/leases/release", "{}"}}
	for _, r := range routes {
		t.Run(r.path, func(t *testing.T) {
			w := request(h, r.method, base+r.path, r.body, token)
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Code, w.Body.String())
			}
			before := f.calls
			w = request(h, r.method, base+r.path, r.body, "")
			if w.Code != 401 || f.calls != before {
				t.Fatal("unauthenticated dispatch")
			}
			f.err = errors.New("secret database address")
			w = request(h, r.method, base+r.path, r.body, token)
			if w.Code != 503 || strings.Contains(w.Body.String(), "secret") {
				t.Fatal(w.Code, w.Body.String())
			}
			f.err = nil
		})
	}
	for _, r := range routes {
		if r.method != "POST" {
			continue
		}
		for _, body := range []string{"", "[]", "{", "{} {}", "{} trailing", "{\"unexpected\":true}"} {
			w := request(h, r.method, base+r.path, body, token)
			if w.Code != 400 {
				t.Fatalf("%s %q: %d", r.path, body, w.Code)
			}
		}
	}
	for _, path := range []string{"/documents/doc_x?offset=wat", "/documents/doc_x?limit=wat", "/documents/doc_x?limit=0", "/documents/doc_x?limit=99999999", "/inventory?limit=wat", "/inventory?limit=0", "/inventory?limit=1001"} {
		w := request(h, "GET", base+path, "", token)
		if w.Code != 400 {
			t.Fatal(path, w.Code)
		}
	}
	f.queued = true
	w := request(h, "POST", base+"/leases/acquire", "{}", token)
	if w.Code != 202 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/v1/managed/other/wsp_fixture/inventory", "/v1/managed/envai/wsp_other/inventory", "/v1/managed/envai/bad%20space/inventory"} {
		w := request(h, "GET", path, "", token)
		if w.Code != 403 {
			t.Fatal(path, w.Code)
		}
	}
	p.Capabilities = []string{"read"}
	h = NewHandler(f, []Principal{p})
	w = request(h, "POST", base+"/scope", "{}", token)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	for code, status := range map[string]int{"not_found": 404, "invalid_request": 400, "immutable": 403, "forbidden_scope": 403, "revision_conflict": 409, "already_exists": 409, "lease_lost": 409, "idempotency_conflict": 409, "transient_failure": 503} {
		w := httptest.NewRecorder()
		respondError(w, fail(code, "failure"))
		if w.Code != status {
			t.Fatal(code, w.Code)
		}
	}
}
func TestHTTPRealManagedRoundTrip(t *testing.T) {
	s, scope, p := setup(t)
	p.TokenSHA256 = digest("integration-test-token")
	h := NewHandler(s, []Principal{p})
	base := "/v1/managed/" + scope.key()
	token := "integration-test-token"
	w := request(h, "POST", base+"/scope", "{}", token)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = request(h, "GET", base+"/leases/resource?resource=path:inbox/raw.md", "", token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"fence":0`) {
		t.Fatal(w.Code, w.Body.String())
	}
	body := `{"lease_request_id":"wire","expected_fence":0,"resource":"path:inbox/raw.md","holder":"worker","operation_id":"op","priority":"lifecycle","ttl_seconds":30}`
	w = request(h, "POST", base+"/leases/acquire", body, token)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	mutation := `{"mutation_id":"wire","operation":"create","kind":"raw","path":"inbox/raw.md","content":"# Exact café\n","grant":{"lease_request_id":"wire","resource":"path:inbox/raw.md","holder":"worker","operation_id":"op","fence":1}}`
	w = request(h, "POST", base+"/mutations", mutation, token)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	original := w.Body.String()
	w = request(h, "GET", base+"/mutations/wire", "", token)
	if w.Code != 200 || w.Body.String() != original {
		t.Fatal("status is not exact receipt", w.Body.String(), original)
	}
	w = request(h, "GET", base+"/documents?path=inbox/raw.md", "", token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"content":"# Exact café\n"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
