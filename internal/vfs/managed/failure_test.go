package managed

import (
	"testing"
)

func TestManagedValidationConflictsAndDatabaseFailures(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "artifacts/a.md", "artifact", "content", "create")
	_, err := s.Read(ctx, scope, "bad/id", "", 0, 0)
	requireCode(t, err, "invalid_request")
	_, err = s.Read(ctx, scope, "", "../a", 0, 0)
	requireCode(t, err, "invalid_request")
	for _, q := range []InventoryQuery{{Kind: "file"}, {Limit: -1}, {Limit: 1001}, {Query: string(make([]byte, 4097))}, {Cursor: "not-base64!"}} {
		_, err = s.Inventory(ctx, scope, q)
		requireCode(t, err, "invalid_request")
	}
	missing := Scope{Namespace: "envai", WorkspaceID: "wsp_missing"}
	_, err = s.Inventory(ctx, missing, InventoryQuery{})
	requireCode(t, err, "not_found")
	_, err = s.Resource(ctx, missing, "handle:doc_x")
	requireCode(t, err, "not_found")
	_, err = s.Resource(ctx, scope, "bad-resource")
	requireCode(t, err, "invalid_request")
	_, err = s.Receipt(ctx, scope, "invalid/id")
	requireCode(t, err, "invalid_request")
	zero := int64(0)
	a := Acquire{ExpectedFence: &zero, LeaseRequestID: "badpath", Resource: "path:elsewhere/a", Holder: "worker", OperationID: "op", Priority: "retrieval"}
	_, err = s.Acquire(ctx, p, scope, a)
	requireCode(t, err, "invalid_request")
	a.Resource = "path:artifacts/a.md"
	one := int64(1)
	a.ExpectedFence = &one
	_, err = s.Acquire(ctx, p, scope, a)
	requireCode(t, err, "already_exists")
	a.Resource = "handle:doc_missing"
	a.ExpectedFence = &zero
	_, err = s.Acquire(ctx, p, scope, a)
	requireCode(t, err, "not_found")
	a.Resource = "handle:" + r.Handle
	a.ExpectedFence = nil
	_, err = s.Acquire(ctx, p, scope, a)
	requireCode(t, err, "invalid_request")
	a.ExpectedFence = &zero
	noPower := p
	noPower.Capabilities = nil
	_, err = s.Acquire(ctx, noPower, scope, a)
	requireCode(t, err, "forbidden_scope")
	g := lease(t, s, scope, p, "handle:"+r.Handle, "valid", "retrieval")
	wrong := g
	wrong.Holder = "wrong"
	if err = s.Release(ctx, p, scope, wrong); err == nil {
		t.Fatal("forged release")
	}
	_, err = s.Renew(ctx, noPower, scope, LeaseChange{Grant: g})
	requireCode(t, err, "forbidden_scope")
	_, err = s.Renew(ctx, p, scope, LeaseChange{Grant: g, TTLSeconds: 301})
	requireCode(t, err, "invalid_request")
	_, err = s.Renew(ctx, p, scope, LeaseChange{})
	requireCode(t, err, "lease_lost")
	if err = s.Release(ctx, p, scope, Grant{}); err == nil {
		t.Fatal("invalid release")
	}
	other := p
	other.Namespace = "other"
	_, err = s.Renew(ctx, other, scope, LeaseChange{Grant: g})
	requireCode(t, err, "forbidden_scope")
	if err = s.Release(ctx, other, scope, g); err == nil {
		t.Fatal("wrong namespace release")
	}
	base := Mutation{MutationID: "invalid", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "new", Grant: g}
	invalid := base
	invalid.Kind = "raw"
	_, err = s.Mutate(ctx, p, scope, invalid)
	requireCode(t, err, "invalid_request")
	invalid = base
	invalid.Grant.Resource = "path:artifacts/a.md"
	_, err = s.Mutate(ctx, p, scope, invalid)
	requireCode(t, err, "lease_lost")
	invalid = base
	invalid.Operation = "move"
	invalid.Path = "raw/escape.md"
	_, err = s.Mutate(ctx, p, scope, invalid)
	requireCode(t, err, "forbidden_scope")
	invalid.Path = "artifacts/a.md"
	_, err = s.Mutate(ctx, p, scope, invalid)
	requireCode(t, err, "already_exists")
	invalid = base
	invalid.MutationID = ""
	_, err = s.Mutate(ctx, p, scope, invalid)
	requireCode(t, err, "invalid_request")
	// Parent files cannot silently turn into directories during creation.
	nested := lease(t, s, scope, p, "path:artifacts/a.md/nested.md", "nested", "retrieval")
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "nested", Operation: "create", Kind: "artifact", Path: "artifacts/a.md/nested.md", Grant: nested})
	requireCode(t, err, "already_exists")
	// A corrupt persisted receipt is surfaced as failure; never rewritten.
	if _, err = s.pool.Exec(ctx, `UPDATE vfs_managed_receipts SET receipt='"corrupt"'::jsonb WHERE mutation_id='create'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Receipt(ctx, scope, "create"); err == nil {
		t.Fatal("corrupt receipt ignored")
	}
	replay := Mutation{MutationID: "create", Operation: "create", Kind: "artifact", Path: "artifacts/a.md", Content: "content", Grant: g}
	if _, err = s.Mutate(ctx, p, scope, replay); err == nil {
		t.Fatal("corrupt replay ignored")
	}
	// Loss of the database is a real infrastructural failure for every surface.
	s.pool.Close()
	for name, fn := range map[string]func() error{
		"read":      func() error { _, e := s.Read(ctx, scope, r.Handle, "", 0, 0); return e },
		"register":  func() error { _, e := s.Register(ctx, scope, ""); return e },
		"inventory": func() error { _, e := s.Inventory(ctx, scope, InventoryQuery{}); return e },
		"receipt":   func() error { _, e := s.Receipt(ctx, scope, "id"); return e },
		"resource":  func() error { _, e := s.Resource(ctx, scope, "handle:"+r.Handle); return e },
		"acquire":   func() error { _, e := s.Acquire(ctx, p, scope, a); return e },
		"renew":     func() error { _, e := s.Renew(ctx, p, scope, LeaseChange{Grant: g}); return e },
		"release":   func() error { return s.Release(ctx, p, scope, g) },
		"mutation":  func() error { _, e := s.Mutate(ctx, p, scope, base); return e },
	} {
		if e := fn(); e == nil {
			t.Fatal(name, "silently succeeded with database unavailable")
		}
	}
}
func TestInvalidScopeFailsBeforeDatabaseAccess(t *testing.T) {
	s := NewStore(nil)
	scope := Scope{Namespace: "bad/name", WorkspaceID: "wsp"}
	calls := []func() error{func() error { _, e := s.begin(ctx, scope); return e }, func() error { _, e := s.Register(ctx, scope, ""); return e }, func() error { _, e := s.Read(ctx, scope, "x", "", 0, 0); return e }, func() error { _, e := s.Inventory(ctx, scope, InventoryQuery{}); return e }, func() error { _, e := s.Resource(ctx, scope, "handle:x"); return e }, func() error { _, e := s.Receipt(ctx, scope, "x"); return e }}
	for _, fn := range calls {
		requireCode(t, fn(), "forbidden_scope")
	}
}
