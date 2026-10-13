package managed

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/migrations"
)

var ctx = context.Background()

func setup(t *testing.T) (*Store, Scope, Principal) {
	t.Helper()
	dsn := os.Getenv("FFS_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("POSTGRES_DSN")
	}
	if dsn == "" {
		t.Skip("set FFS_TEST_DSN for real PostgreSQL managed integration tests")
	}
	admin, err := db.Connect(ctx, db.DefaultConfig(dsn))
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("managed_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name+",public")
	u.RawQuery = q.Encode()
	pool, err := db.Connect(ctx, db.DefaultConfig(u.String()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close(); _, _ = admin.Exec(ctx, "DROP SCHEMA "+name+" CASCADE"); admin.Close() })
	files, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".sql") {
			continue
		}
		data, err := migrations.FS.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		up := strings.Split(string(data), "-- +goose Down")[0]
		if _, err = pool.Exec(ctx, up); err != nil {
			t.Fatalf("migration %s: %v", f.Name(), err)
		}
	}
	s := NewStore(pool)
	scope := Scope{Namespace: "envai", WorkspaceID: "wsp_fixture"}
	principal := Principal{Namespace: "envai", Workspaces: []string{"wsp_fixture"}, Capabilities: []string{"read", "artifact_write", "lifecycle", "outbox"}}
	if _, err = s.Register(ctx, scope, ""); err != nil {
		t.Fatal(err)
	}
	return s, scope, principal
}
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	e, ok := err.(*Error)
	if !ok || e.Code != code {
		t.Fatalf("error %v, expected %s", err, code)
	}
}
func lease(t *testing.T, s *Store, scope Scope, p Principal, resource, id, priority string) Grant {
	t.Helper()
	state, err := s.Resource(ctx, scope, resource)
	if err != nil {
		t.Fatal(err)
	}
	a := Acquire{ExpectedFence: &state.Fence, LeaseRequestID: id, Resource: resource, Holder: "worker", OperationID: "op", Priority: priority, TTLSeconds: 30}
	r, err := s.Acquire(ctx, p, scope, a)
	if err != nil {
		t.Fatal(err)
	}
	if r.Grant == nil {
		t.Fatalf("queued %s", id)
	}
	return *r.Grant
}
func create(t *testing.T, s *Store, scope Scope, p Principal, path, kind, content, id string) *Receipt {
	t.Helper()
	priority := "retrieval"
	if kind == "raw" {
		priority = "lifecycle"
	}
	g := lease(t, s, scope, p, "path:"+path, id+"_lease", priority)
	r, err := s.Mutate(ctx, p, scope, Mutation{MutationID: id, Operation: "create", Kind: kind, Path: path, Content: content, Grant: g})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestExactReadsIdentityCASAndReceiptRecovery(t *testing.T) {
	s, scope, p := setup(t)
	text := strings.Repeat("line café 文\n", 1200) + "last line without newline"
	r := create(t, s, scope, p, "artifacts/a.md", "artifact", text, "create")
	d, err := s.Read(ctx, scope, r.Handle, "", 0, 0)
	if err != nil || d.Content != text || !d.IsComplete || d.Checksum != digest(text) {
		t.Fatalf("exact read: %#v %v", d, err)
	}
	byPath, err := s.Read(ctx, scope, "", "artifacts/a.md", 0, 7)
	if err != nil || byPath.IsComplete || byPath.NextOffset == nil {
		t.Fatalf("partial read: %#v %v", byPath, err)
	}
	rest, err := s.Read(ctx, scope, r.Handle, "", *byPath.NextOffset, 0)
	if err != nil || byPath.Content+rest.Content != text {
		t.Fatal("range lost bytes", err)
	}
	g := lease(t, s, scope, p, "handle:"+r.Handle, "move_lease", "retrieval")
	m := Mutation{MutationID: "move", Operation: "move", Handle: r.Handle, ExpectedRevision: 1, Path: "artifacts/sub/moved.md", Grant: g}
	moved, err := s.Mutate(ctx, p, scope, m)
	if err != nil || moved.Handle != r.Handle || moved.Revision != 2 {
		t.Fatalf("move: %#v %v", moved, err)
	}
	replay, err := s.Mutate(ctx, p, scope, m)
	if err != nil || *replay != *moved {
		t.Fatalf("replay: %#v %v", replay, err)
	}
	status, err := s.Receipt(ctx, scope, "move")
	if err != nil || *status != *moved {
		t.Fatalf("lost response status: %#v %v", status, err)
	}
	m.Path = "artifacts/other.md"
	_, err = s.Mutate(ctx, p, scope, m)
	requireCode(t, err, "idempotency_conflict")
	if err = s.Release(ctx, p, scope, g); err != nil {
		t.Fatal("release after auto-release", err)
	}
	g = lease(t, s, scope, p, "handle:"+r.Handle, "update_lease", "retrieval")
	m = Mutation{MutationID: "stale", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "stale", Grant: g}
	_, err = s.Mutate(ctx, p, scope, m)
	requireCode(t, err, "revision_conflict")
	m.MutationID = "update"
	m.ExpectedRevision = 2
	m.Content = "current"
	updated, err := s.Mutate(ctx, p, scope, m)
	if err != nil || updated.Revision != 3 {
		t.Fatal(err)
	}
	g = lease(t, s, scope, p, "handle:"+r.Handle, "delete_lease", "outbox")
	deleted, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "delete", Operation: "delete", Handle: r.Handle, ExpectedRevision: 3, Grant: g})
	if err != nil || !deleted.Deleted || deleted.Revision != 4 {
		t.Fatal(deleted, err)
	}
	_, err = s.Read(ctx, scope, r.Handle, "", 0, 0)
	requireCode(t, err, "not_found")
	replacement := create(t, s, scope, p, "artifacts/sub/moved.md", "artifact", "replacement", "replace")
	if replacement.Handle == r.Handle {
		t.Fatal("ABA handle reused")
	}
	g = lease(t, s, scope, p, "handle:"+replacement.Handle, "aba_lease", "retrieval")
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "aba", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "bad", Grant: g})
	requireCode(t, err, "not_found")
	_, err = s.Receipt(ctx, scope, "unknown")
	requireCode(t, err, "not_found")
}
func TestImmutableRAWAndScopeSecurity(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "inbox/source.md", "raw", "immutable", "raw")
	g := lease(t, s, scope, p, "handle:"+r.Handle, "raw_mutate", "lifecycle")
	_, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "raw_update", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "changed", Grant: g})
	requireCode(t, err, "immutable")
	untrusted := p
	untrusted.Capabilities = []string{"read", "artifact_write"}
	_, err = s.Mutate(ctx, untrusted, scope, Mutation{MutationID: "raw_delete", Operation: "delete", Handle: r.Handle, ExpectedRevision: 1, Grant: g})
	requireCode(t, err, "forbidden_scope")
	moved, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "outbox", Operation: "move", Handle: r.Handle, ExpectedRevision: 1, Path: "outbox/source.md", Grant: g})
	if err != nil {
		t.Fatal(err)
	}
	g = lease(t, s, scope, p, "handle:"+r.Handle, "raw_restore", "lifecycle")
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "restore", Operation: "move", Handle: r.Handle, ExpectedRevision: moved.Revision, Path: "raw/source.md", Grant: g})
	requireCode(t, err, "immutable")
	other := Scope{Namespace: "envai", WorkspaceID: "wsp_other"}
	_, err = s.Read(ctx, other, r.Handle, "", 0, 0)
	requireCode(t, err, "not_found")
	_, err = s.Mutate(ctx, p, other, Mutation{})
	requireCode(t, err, "forbidden_scope")
	_, err = s.Register(ctx, scope, "/workspaces/other/wiki")
	requireCode(t, err, "forbidden_scope")
	_, err = s.Register(ctx, Scope{Namespace: "..", WorkspaceID: "wsp_test"}, "")
	requireCode(t, err, "forbidden_scope")
	if _, err = s.Register(ctx, scope, scope.root()); err != nil {
		t.Fatal("idempotent scope", err)
	}
	// Same physical root cannot be adopted by another namespace.
	_, err = s.Register(ctx, Scope{Namespace: "other", WorkspaceID: scope.WorkspaceID}, "")
	requireCode(t, err, "already_exists")
}
func TestInventoryBeyondLegacyCapsAndRevisionCursor(t *testing.T) {
	s, scope, p := setup(t)
	// Batch fixture seeding uses the actual mutation API, not an alternative store.
	const documents = 1005
	for i := 0; i < documents; i++ {
		create(t, s, scope, p, fmt.Sprintf("artifacts/%03d.md", i), "artifact", "needle 文", fmt.Sprintf("c%d", i))
	}
	// Exercise the maximum transport page as well as multi-page iteration: a
	// corpus beyond both old 200-match and 1,000-entry caps must not truncate.
	first, err := s.Inventory(ctx, scope, InventoryQuery{Kind: "artifact", Query: "needle", Limit: 1000})
	if err != nil || len(first.Entries) != 1000 || first.IsComplete || first.NextCursor == nil {
		t.Fatal(first, err)
	}
	last, err := s.Inventory(ctx, scope, InventoryQuery{Kind: "artifact", Query: "needle", Limit: 1000, Cursor: *first.NextCursor})
	if err != nil || len(last.Entries) != 5 || !last.IsComplete || last.NextCursor != nil {
		t.Fatal(last, err)
	}
	query := InventoryQuery{Kind: "artifact", Query: "needle", Limit: 29}
	seen := map[string]bool{}
	var cursor string
	for {
		query.Cursor = cursor
		page, err := s.Inventory(ctx, scope, query)
		if err != nil {
			t.Fatal(err)
		}
		if page.TotalCount != documents || page.ExaminedCount != documents {
			t.Fatal(page)
		}
		for _, d := range page.Entries {
			if seen[d.Handle] {
				t.Fatal("duplicate")
			}
			seen[d.Handle] = true
		}
		if page.IsComplete {
			break
		}
		cursor = *page.NextCursor
	}
	if len(seen) != documents {
		t.Fatalf("omitted inventory entries %d", len(seen))
	}
	page, err := s.Inventory(ctx, scope, InventoryQuery{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	create(t, s, scope, p, "inbox/new.md", "raw", "other", "new")
	_, err = s.Inventory(ctx, scope, InventoryQuery{Limit: 1, Cursor: *page.NextCursor})
	requireCode(t, err, "revision_conflict")
	_, err = s.Inventory(ctx, scope, InventoryQuery{Kind: "raw", Cursor: *page.NextCursor})
	requireCode(t, err, "invalid_request")
	// Restart after invalidation and enumerate the entire new view, including
	// the document added between pages rather than resuming stale ordinals.
	restarted := map[string]bool{}
	cursor = ""
	for {
		page, restartErr := s.Inventory(ctx, scope, InventoryQuery{Limit: 1000, Cursor: cursor})
		if restartErr != nil || page.TotalCount != documents+1 || page.ExaminedCount != documents+1 {
			t.Fatal(page, restartErr)
		}
		for _, d := range page.Entries {
			if restarted[d.Handle] {
				t.Fatal("duplicate after restart")
			}
			restarted[d.Handle] = true
		}
		if page.IsComplete {
			break
		}
		cursor = *page.NextCursor
	}
	if len(restarted) != documents+1 {
		t.Fatalf("restart omitted entries: %d", len(restarted))
	}
	empty, err := s.Inventory(ctx, scope, InventoryQuery{Query: "NEEDLE"})
	if err != nil || empty.TotalCount != 0 || !empty.IsComplete || len(empty.Entries) != 0 {
		t.Fatal("literal case-sensitive search", empty, err)
	}
}
func TestConcurrentCreateAndUpdateWithRealTransactions(t *testing.T) {
	s, scope, p := setup(t)
	g := lease(t, s, scope, p, "path:artifacts/race.md", "create_lease", "retrieval")
	var wg sync.WaitGroup
	results := make(chan error, 2)
	receipts := make(chan *Receipt, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := s.Mutate(ctx, p, scope, Mutation{MutationID: fmt.Sprintf("race%d", i), Operation: "create", Kind: "artifact", Path: "artifacts/race.md", Content: "v1", Grant: g})
			results <- err
			if r != nil {
				receipts <- r
			}
		}(i)
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			requireCode(t, err, "already_exists")
		}
	}
	if successes != 1 {
		t.Fatal(successes)
	}
	r := <-receipts
	g = lease(t, s, scope, p, "handle:"+r.Handle, "update_lease", "retrieval")
	results = make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := s.Mutate(ctx, p, scope, Mutation{MutationID: fmt.Sprintf("u%d", i), Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: fmt.Sprintf("v%d", i+2), Grant: g})
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	successes = 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			requireCode(t, err, "revision_conflict")
		}
	}
	if successes != 1 {
		t.Fatal(successes)
	}
}
