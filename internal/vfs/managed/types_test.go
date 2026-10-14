package managed

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExactUTF8Chunks(t *testing.T) {
	content := "aé文🙂\n"
	d := Document{TotalBytes: int64(len(content))}
	var got string
	var offset int64
	for {
		r, err := chunk(d, content, offset, 4)
		if err != nil {
			t.Fatal(err)
		}
		got += r.Content
		if r.IsComplete {
			if r.NextOffset != nil {
				t.Fatal("complete cursor")
			}
			break
		}
		offset = *r.NextOffset
	}
	if got != content {
		t.Fatal(got)
	}
	for _, c := range []struct {
		o int64
		l int
	}{{-1, 4}, {100, 4}, {2, 4}, {1, 1}, {0, -1}, {0, 8<<20 + 1}} {
		_, err := chunk(d, content, c.o, c.l)
		requireCode(t, err, "invalid_request")
	}
	r, err := chunk(d, content, int64(len(content)), 1)
	if err != nil || r.Content != "" || !r.IsComplete {
		t.Fatal(r, err)
	}
}
func TestValidationAndPolicyMatrix(t *testing.T) {
	for _, s := range []string{"", "a/b", "a\\b", "hello space", strings.Repeat("x", 201)} {
		if identifier(s) {
			t.Fatal(s)
		}
	}
	for _, p := range []string{"", "/a", "a//b", "../a", "a/../b", "a/./b", "a\\b", "a\x00b", "a/", string([]byte{0xff})} {
		if relative(p) {
			t.Fatal(p)
		}
	}
	for _, s := range []Scope{{Namespace: "..", WorkspaceID: "x"}, {Namespace: "x", WorkspaceID: "."}, {Namespace: "x/y", WorkspaceID: "z"}} {
		if s.validate() == nil {
			t.Fatal(s)
		}
	}
	for _, kind := range []string{"raw", "artifact", "bad"} {
		if validDocumentPath(kind, "../outside") {
			t.Fatal(kind)
		}
	}
	if validDocumentPath("raw", "artifacts/a") || validDocumentPath("artifact", "raw/a") || validDocumentPath("bad", "a") {
		t.Fatal("path policy")
	}
	zero := int64(0)
	base := Acquire{ExpectedFence: &zero, LeaseRequestID: "req", Resource: "path:artifacts/a.md", Holder: "worker", OperationID: "op", Priority: "retrieval"}
	if err := base.validate(); err != nil || base.TTLSeconds != 30 {
		t.Fatal(base, err)
	}
	cases := []Acquire{base, base, base, base, base, base, base}
	cases[0].ExpectedFence = nil
	cases[1].Resource = "wat"
	cases[2].LeaseRequestID = ""
	cases[3].Priority = "admin"
	cases[4].TTLSeconds = 301
	cases[5].TTLSeconds = -1
	negative := int64(-1)
	cases[6].ExpectedFence = &negative
	for _, a := range cases {
		if a.validate() == nil {
			t.Fatal(a)
		}
	}
	g := Grant{LeaseRequestID: "req", Resource: "path:artifacts/a.md", Holder: "worker", OperationID: "op", Fence: 1}
	m := Mutation{MutationID: "m", Operation: "create", Kind: "artifact", Path: "artifacts/a.md", Content: "ok", Grant: g}
	if err := m.validate(); err != nil {
		t.Fatal(err)
	}
	bad := []Mutation{m, m, m, m, m, m, m, m, m}
	bad[0].MutationID = ""
	bad[1].Grant = Grant{}
	bad[2].Content = "\x00"
	bad[3].Operation = "put"
	bad[4].Kind = "raw"
	bad[5].Handle = "unexpected"
	bad[6].ExpectedRevision = 1
	bad[7].Content = string([]byte{0xff})
	bad[8].Path = "/outside"
	for _, m := range bad {
		if m.validate() == nil {
			t.Fatal(m)
		}
	}
	for _, op := range []string{"update", "move", "delete"} {
		m.Operation = op
		m.Handle = "doc_handle"
		m.ExpectedRevision = 1
		m.Path = "artifacts/a.md"
		if err := m.validate(); err != nil {
			t.Fatal(err)
		}
		m.ExpectedRevision = 0
		if m.validate() == nil {
			t.Fatal(op)
		}
	}
	m.Operation = "move"
	m.ExpectedRevision = 1
	m.Path = "../a"
	if m.validate() == nil {
		t.Fatal("traversal")
	}
	if safeError(nil) != nil {
		t.Fatal("nil error")
	}
	if safeError(errors.New("database password")).Error() != "transient_failure: managed storage unavailable" {
		t.Fatal("error leaked")
	}
	p := Principal{Namespace: "envai", Workspaces: []string{"wsp"}, Capabilities: []string{"read"}}
	s := Scope{Namespace: "envai", WorkspaceID: "wsp"}
	for _, kind := range []string{"raw", "artifact"} {
		if p.mutation(s, Mutation{Operation: "delete"}, kind) == nil {
			t.Fatal("unauthorized")
		}
	}
	p.Capabilities = []string{"artifact_write"}
	if p.mutation(s, Mutation{Operation: "delete"}, "artifact") == nil {
		t.Fatal("delete permission")
	}
	if p.mutation(s, Mutation{Operation: "update"}, "artifact") != nil {
		t.Fatal("update permission")
	}
	if p.lease(s, Acquire{Priority: "outbox"}) == nil || p.lease(s, Acquire{Priority: "lifecycle"}) == nil || p.lease(s, Acquire{Priority: "admin"}) == nil {
		t.Fatal("priority escalated")
	}
	p.Workspaces = []string{"*"}
	if !p.allowed(s) || p.allowed(Scope{Namespace: "other", WorkspaceID: "wsp"}) {
		t.Fatal("scope")
	}
}
func TestCredentialConfigurationFailsClosed(t *testing.T) {
	token := "synthetic-test-token"
	p := Principal{TokenSHA256: digest(token), Namespace: "envai", Workspaces: []string{"wsp_fixture"}, Capabilities: []string{"read", "artifact_write", "lifecycle", "outbox"}}
	b, _ := json.Marshal([]Principal{p})
	ps, err := ParsePrincipals(string(b))
	if err != nil || len(ps) != 1 {
		t.Fatal(ps, err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	for _, header := range []string{"", "bearer token", "Bearer ", "Bearer wrong"} {
		r.Header.Set("Authorization", header)
		if _, ok := authenticate(r, ps); ok {
			t.Fatal(header)
		}
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if _, ok := authenticate(r, ps); !ok {
		t.Fatal("valid auth rejected")
	}
	malformed := []string{"invalid", "[{\"unknown\":1}]", "{}", "[] []"}
	for _, raw := range malformed {
		if _, err := ParsePrincipals(raw); err == nil {
			t.Fatal(raw)
		}
	}
	cases := []Principal{p, p, p, p, p, p, p, p}
	cases[0].TokenSHA256 = "short"
	cases[1].Namespace = "/"
	cases[2].Workspaces = nil
	cases[3].Capabilities = nil
	cases[4].Capabilities = []string{"admin"}
	cases[5].Workspaces = []string{"bad/path"}
	cases[6].TokenSHA256 = strings.ToUpper(p.TokenSHA256)
	cases[7].TokenSHA256 = strings.Repeat("x", 64)
	for _, p := range cases {
		b, _ := json.Marshal([]Principal{p})
		if _, err := ParsePrincipals(string(b)); err == nil {
			t.Fatal(string(b))
		}
	}
	b, _ = json.Marshal([]Principal{p, p})
	if _, err := ParsePrincipals(string(b)); err == nil {
		t.Fatal("duplicate token accepted")
	}
	if ps, err := ParsePrincipals(""); err != nil || len(ps) != 0 {
		t.Fatal(ps, err)
	}
}

func TestJSONContentRejectsLossyUnicodeReplacement(t *testing.T) {
	for _, raw := range []string{"{\"content\":\"" + string([]byte{0xff}) + "\"}", `{"content":"\ud800"}`, `{"content":"\udc00"}`, `{"content":"\ud800\u0041"}`, `{"content":"\u12"}`, `{"content":"\uZZZZ"}`, `{"content":"\ud800\uZZZZ"}`, `{"unknown":true}`} {
		var m Mutation
		if err := json.Unmarshal([]byte(raw), &m); err == nil {
			t.Fatal("lossy input accepted", raw)
		}
	}
	for raw, want := range map[string]string{`{"content":"\ud83d\ude00"}`: "😀", `{"content":"café 文 �"}`: "café 文 �", `{"content":"\\ud800"}`: `\ud800`, `{"content":"\n\t"}`: "\n\t"} {
		var m Mutation
		if err := json.Unmarshal([]byte(raw), &m); err != nil || m.Content != want {
			t.Fatal(raw, m.Content, err)
		}
	}
	// Exercise incomplete escapes at the custom decoding boundary, too.
	for _, raw := range []string{`{"content":"\u12`, `{"content":"\uZZZZ"}`, `{"content":"\ud800\uZZZZ"}`} {
		var m Mutation
		if err := m.UnmarshalJSON([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}
