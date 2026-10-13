package managed

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Exercise the actual DB wait, not just elapsed time or a client-side sleep
// before the request. A failed lease must leave no document/receipt projection.
func TestCreateAndMoveCheckClockAfterDestinationParentLock(t *testing.T) {
	for _, operation := range []string{"create", "move"} {
		t.Run(operation, func(t *testing.T) {
			s, scope, p := setup(t)
			m := Mutation{MutationID: "parent_wait", Operation: operation, Kind: "artifact", Path: "artifacts/target.md", Content: "late"}
			if operation == "move" {
				source := create(t, s, scope, p, "artifacts/original.md", "artifact", "before", "original")
				m.Handle = source.Handle
				m.ExpectedRevision = 1
				m.Content = ""
			}
			m.Grant = lease(t, s, scope, p, resourceFor(m), "parent_wait_lease", "retrieval")
			expireSoon(t, s, scope, m.Grant)
			blocker, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(ctx)
			if _, err = blocker.Exec(ctx, `SELECT id FROM vfs_nodes WHERE absolute_path=$1 FOR UPDATE`, scope.root()+"/artifacts"); err != nil {
				t.Fatal(err)
			}
			runBlockedMutation(t, s, scope, p, m, blocker)
			_, err = s.Read(ctx, scope, "", m.Path, 0, 0)
			requireCode(t, err, "not_found")
			_, err = s.Receipt(ctx, scope, m.MutationID)
			requireCode(t, err, "not_found")
			if operation == "move" {
				d, err := s.Read(ctx, scope, m.Handle, "", 0, 0)
				if err != nil || d.Path != "artifacts/original.md" || d.Content != "before" || d.Revision != 1 {
					t.Fatal("move changed after lease expiry", d, err)
				}
			}
		})
	}
}

func TestMutationChecksClockAfterRelationAndLeaseRowLocks(t *testing.T) {
	for _, target := range []string{"content_table", "receipt_table", "lease_row"} {
		t.Run(target, func(t *testing.T) {
			s, scope, p := setup(t)
			r := create(t, s, scope, p, "artifacts/locked.md", "artifact", "before", "create")
			g := lease(t, s, scope, p, "handle:"+r.Handle, "lock_lease", "retrieval")
			expireSoon(t, s, scope, g)
			blocker, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(ctx)
			switch target {
			case "content_table":
				_, err = blocker.Exec(ctx, `LOCK TABLE vfs_nodes IN SHARE MODE`)
			case "receipt_table":
				_, err = blocker.Exec(ctx, `LOCK TABLE vfs_managed_receipts IN SHARE MODE`)
			case "lease_row":
				_, err = blocker.Exec(ctx, `SELECT lease_request_id FROM vfs_managed_lease_requests WHERE scope_key=$1 AND lease_request_id=$2 FOR UPDATE`, scope.key(), g.LeaseRequestID)
			}
			if err != nil {
				t.Fatal(err)
			}
			m := Mutation{MutationID: "late_after_lock", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "after", Grant: g}
			runBlockedMutation(t, s, scope, p, m, blocker)
			d, err := s.Read(ctx, scope, r.Handle, "", 0, 0)
			if err != nil || d.Revision != 1 || d.Content != "before" {
				t.Fatal(d, err)
			}
			_, err = s.Receipt(ctx, scope, m.MutationID)
			requireCode(t, err, "not_found")
		})
	}
}

func expireSoon(t *testing.T, s *Store, scope Scope, g Grant) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `UPDATE vfs_managed_lease_requests SET expires_at=clock_timestamp()+interval '300 milliseconds' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), g.LeaseRequestID); err != nil {
		t.Fatal(err)
	}
}

func runBlockedMutation(t *testing.T, s *Store, scope Scope, p Principal, m Mutation, blocker pgx.Tx) {
	t.Helper()
	waitBlockedOperation(t, s, scope, m.Grant.LeaseRequestID, blocker, func() error { _, err := s.Mutate(ctx, p, scope, m); return err })
}

func waitBlockedOperation(t *testing.T, s *Store, scope Scope, requestID string, blocker pgx.Tx, operation func() error) {
	t.Helper()
	var blockerPID int
	if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- operation() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, blockerPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("mutation did not wait for %d: %v", blockerPID, err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("mutation never reached blocking lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Use the same DB clock as the lease, then release the confirmed blocker.
	for {
		var expired bool
		if err := s.pool.QueryRow(ctx, `SELECT expires_at<=clock_timestamp() FROM vfs_managed_lease_requests WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), requestID).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		if expired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lease did not expire")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		requireCode(t, err, "lease_lost")
	case <-time.After(5 * time.Second):
		t.Fatal(fmt.Sprintf("mutation stayed blocked after releasing %d", blockerPID))
	}
}

func TestAcquireReplayChecksClockAfterRequestRowLock(t *testing.T) {
	s, scope, p := setup(t)
	g := lease(t, s, scope, p, "path:artifacts/request_lock.md", "locked_request", "retrieval")
	expireSoon(t, s, scope, g)
	blocker, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err = blocker.Exec(ctx, `SELECT lease_request_id FROM vfs_managed_lease_requests WHERE scope_key=$1 AND lease_request_id=$2 FOR UPDATE`, scope.key(), g.LeaseRequestID); err != nil {
		t.Fatal(err)
	}
	originalFence := g.Fence - 1
	original := Acquire{ExpectedFence: &originalFence, LeaseRequestID: g.LeaseRequestID, Resource: g.Resource, Holder: g.Holder, OperationID: g.OperationID, Priority: "retrieval", TTLSeconds: 30}
	waitBlockedOperation(t, s, scope, g.LeaseRequestID, blocker, func() error { _, err := s.Acquire(ctx, p, scope, original); return err })
	_, err = s.Acquire(ctx, p, scope, original)
	requireCode(t, err, "lease_lost")
}
