package managed

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func acquireRequest(g Grant, id, priority string) Acquire {
	return Acquire{ExpectedFence: &g.Fence, LeaseRequestID: id, Resource: g.Resource, Holder: "worker", OperationID: "op", Priority: priority, TTLSeconds: 30}
}
func TestPersistentPriorityExpiryAndDelayedAcquires(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "artifacts/lease.md", "artifact", "v1", "create")
	g := lease(t, s, scope, p, "handle:"+r.Handle, "first", "retrieval")
	renewed, err := s.Renew(ctx, p, scope, LeaseChange{Grant: g, TTLSeconds: 60})
	if err != nil || !renewed.Grant.ExpiresAt.After(g.ExpiresAt) {
		t.Fatal(renewed, err)
	}
	g = *renewed.Grant
	low := acquireRequest(g, "low", "retrieval")
	high := acquireRequest(g, "high", "outbox")
	for _, a := range []Acquire{low, high} {
		q, err := s.Acquire(ctx, p, scope, a)
		if err != nil || q.Status != "queued" || q.Grant != nil {
			t.Fatal(q, err)
		}
	}
	_, err = s.Renew(ctx, p, scope, LeaseChange{Grant: g, TTLSeconds: 60})
	requireCode(t, err, "lease_lost")
	if err = s.Release(ctx, p, scope, g); err != nil {
		t.Fatal(err)
	}
	q, err := s.Acquire(ctx, p, scope, low)
	if err != nil || q.Status != "queued" {
		t.Fatal("retrieval overtook outbox", q, err)
	}
	granted, err := s.Acquire(ctx, p, scope, high)
	if err != nil || granted.Grant == nil || granted.Grant.Fence <= g.Fence {
		t.Fatal(granted, err)
	}
	replay, err := s.Acquire(ctx, p, scope, high)
	if err != nil || *replay.Grant != *granted.Grant {
		t.Fatal("acquire replay changed grant", replay, err)
	}
	high.Holder = "other"
	_, err = s.Acquire(ctx, p, scope, high)
	requireCode(t, err, "idempotency_conflict")
	if err = s.Release(ctx, p, scope, *granted.Grant); err != nil {
		t.Fatal(err)
	}
	next, err := s.Acquire(ctx, p, scope, low)
	if err != nil || next.Grant == nil || next.Grant.Fence <= granted.Grant.Fence {
		t.Fatal(next, err)
	}
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "stale_fence", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "stale", Grant: g})
	requireCode(t, err, "lease_lost")
	// A delayed first HTTP acquire carrying a previously observed fence must not
	// become a fresh owner after a successor granted/released a higher fence.
	stale := acquireRequest(g, "never_seen_old", "retrieval")
	_, err = s.Acquire(ctx, p, scope, stale)
	requireCode(t, err, "lease_lost")
	stale.ExpectedFence = &next.Grant.Fence
	_, err = s.Acquire(ctx, p, scope, stale)
	requireCode(t, err, "idempotency_conflict")
	if _, err = s.pool.Exec(ctx, `UPDATE vfs_managed_lease_requests SET expires_at=clock_timestamp()-interval '1 second' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), next.Grant.LeaseRequestID); err != nil {
		t.Fatal(err)
	}
	_, err = s.Acquire(ctx, p, scope, low)
	requireCode(t, err, "lease_lost")
	_, err = s.Renew(ctx, p, scope, LeaseChange{Grant: *next.Grant})
	requireCode(t, err, "lease_lost")
	successor := lease(t, s, scope, p, "handle:"+r.Handle, "successor", "retrieval")
	if successor.Fence <= next.Grant.Fence {
		t.Fatal("fence did not advance")
	}
	noPower := p
	noPower.Capabilities = []string{"read"}
	if err = s.Release(ctx, noPower, scope, successor); err == nil {
		t.Fatal("unauthorized release")
	}
}
func TestClockCheckedAfterWaitingForLocks(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "artifacts/expiry.md", "artifact", "before", "create")
	g := lease(t, s, scope, p, "handle:"+r.Handle, "expiring", "retrieval")
	blocker, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err = blocker.Exec(ctx, `SELECT inventory_revision FROM vfs_managed_scopes WHERE scope_key=$1 FOR UPDATE`, scope.key()); err != nil {
		t.Fatal(err)
	}
	if _, err = blocker.Exec(ctx, `UPDATE vfs_managed_lease_requests SET expires_at=clock_timestamp()+interval '100 milliseconds' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), g.LeaseRequestID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "late", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "after", Grant: g})
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	if err = blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCode(t, <-done, "lease_lost")
	d, err := s.Read(ctx, scope, r.Handle, "", 0, 0)
	if err != nil || d.Content != "before" || d.Revision != 1 {
		t.Fatal(d, err)
	}
}
func TestMutationFailureRollsBackContentAndReceipt(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "artifacts/crash.md", "artifact", "before", "create")
	g := lease(t, s, scope, p, "handle:"+r.Handle, "crash_lease", "retrieval")
	_, err := s.pool.Exec(ctx, `CREATE FUNCTION fail_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected receipt disk failure'; END $$; CREATE TRIGGER fail_receipt BEFORE INSERT ON vfs_managed_receipts FOR EACH ROW EXECUTE FUNCTION fail_receipt()`)
	if err != nil {
		t.Fatal(err)
	}
	m := Mutation{MutationID: "crash", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "after", Grant: g}
	if _, err = s.Mutate(ctx, p, scope, m); err == nil {
		t.Fatal("injected fault ignored")
	}
	d, err := s.Read(ctx, scope, r.Handle, "", 0, 0)
	if err != nil || d.Content != "before" || d.Revision != 1 {
		t.Fatal("partial content commit", d, err)
	}
	_, err = s.Receipt(ctx, scope, m.MutationID)
	requireCode(t, err, "not_found")
	if _, err = s.pool.Exec(ctx, `DROP TRIGGER fail_receipt ON vfs_managed_receipts; DROP FUNCTION fail_receipt()`); err != nil {
		t.Fatal(err)
	}
	applied, err := s.Mutate(ctx, p, scope, m)
	if err != nil || applied.Revision != 2 {
		t.Fatal(applied, err)
	}
	// Simulate commit succeeded but acknowledgement was lost: replay all callers.
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := s.Mutate(ctx, p, scope, m)
			if err == nil && *out != *applied {
				err = fmt.Errorf("receipt changed")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	d, err = s.Read(ctx, scope, r.Handle, "", 0, 0)
	if err != nil || d.Revision != 2 || d.Content != "after" {
		t.Fatal(d, err)
	}
	// Receipt replay cannot consume a newly granted successor lease.
	successor := lease(t, s, scope, p, "handle:"+r.Handle, "successor", "retrieval")
	m.Grant = successor
	if _, err = s.Mutate(ctx, p, scope, m); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Renew(ctx, p, scope, LeaseChange{Grant: successor}); err != nil {
		t.Fatal("replay consumed successor grant", err)
	}
}

func TestIdleRetrievalGrantYieldsBeforeNextAtomicMutation(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "artifacts/priority.md", "artifact", "before", "create")
	low := lease(t, s, scope, p, "handle:"+r.Handle, "low", "retrieval")
	highReq := acquireRequest(low, "outbox", "outbox")
	queued, err := s.Acquire(ctx, p, scope, highReq)
	if err != nil || queued.Status != "queued" {
		t.Fatal(queued, err)
	}
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "late_low", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "late low", Grant: low})
	requireCode(t, err, "lease_lost")
	high, err := s.Acquire(ctx, p, scope, highReq)
	if err != nil || high.Grant == nil {
		t.Fatal("outbox blocked by idle grant", high, err)
	}
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "high", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "outbox cleaned", Grant: *high.Grant})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Read(ctx, scope, r.Handle, "", 0, 0)
	if err != nil || d.Content != "outbox cleaned" || d.Revision != 2 {
		t.Fatal(d, err)
	}
}

func TestMutationAlreadyApplyingFinishesBeforeNewOutboxWaiter(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "artifacts/inflight.md", "artifact", "before", "create")
	low := lease(t, s, scope, p, "handle:"+r.Handle, "inflight_low", "retrieval")
	blocker, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = blocker.Exec(ctx, `SELECT pg_advisory_lock(88332211)`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = blocker.Exec(ctx, `SELECT pg_advisory_unlock(88332211)`); blocker.Release() }()
	// Hold the actual content update after it acquired scope/document locks.
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION pause_content_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.content_text='low committed' THEN PERFORM pg_advisory_xact_lock(88332211); END IF; RETURN NEW; END $$; CREATE TRIGGER pause_content_update BEFORE UPDATE ON vfs_nodes FOR EACH ROW EXECUTE FUNCTION pause_content_update()`)
	if err != nil {
		t.Fatal(err)
	}
	lowDone := make(chan error, 1)
	go func() {
		_, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "inflight_low", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "low committed", Grant: low})
		lowDone <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND objid=88332211 AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("mutation did not enter content update")
		}
		time.Sleep(5 * time.Millisecond)
	}
	highDone := make(chan *LeaseResult, 1)
	highErr := make(chan error, 1)
	go func() {
		out, err := s.Acquire(ctx, p, scope, acquireRequest(low, "new_outbox", "outbox"))
		highDone <- out
		highErr <- err
	}()
	if _, err = blocker.Exec(ctx, `SELECT pg_advisory_unlock(88332211)`); err != nil {
		t.Fatal(err)
	}
	if err = <-lowDone; err != nil {
		t.Fatal("in-flight mutation was preempted", err)
	}
	high := <-highDone
	if err = <-highErr; err != nil || high.Grant == nil {
		t.Fatal(high, err)
	}
	d, err := s.Read(ctx, scope, r.Handle, "", 0, 0)
	if err != nil || d.Content != "low committed" || d.Revision != 2 {
		t.Fatal(d, err)
	}
	if _, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "next_outbox", Operation: "update", Handle: r.Handle, ExpectedRevision: 2, Content: "outbox after", Grant: *high.Grant}); err != nil {
		t.Fatal(err)
	}
}

func TestOutboxDoesNotPauseOtherArtifactResourcesOrFenceOldContext(t *testing.T) {
	s, scope, p := setup(t)
	existing := create(t, s, scope, p, "artifacts/existing.md", "artifact", "to clean", "existing")
	_ = lease(t, s, scope, p, "handle:"+existing.Handle, "outbox_busy", "outbox")
	// The accepted V1 risk permits an unrelated retrieval to create a derivative
	// from information already read. There is no workspace pause or semantic epoch.
	newer := create(t, s, scope, p, "artifacts/new.md", "artifact", "Inference based on previously read source outbox/retired.md", "new")
	g := lease(t, s, scope, p, "handle:"+newer.Handle, "retrieval_other", "retrieval")
	if _, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "other_update", Operation: "update", Handle: newer.Handle, ExpectedRevision: 1, Content: "updated while outbox works elsewhere", Grant: g}); err != nil {
		t.Fatal(err)
	}
}

func TestQueuedCreateRechecksAbsenceAndCurrentResourceFence(t *testing.T) {
	s, scope, p := setup(t)
	g := lease(t, s, scope, p, "path:artifacts/contended.md", "first_create", "retrieval")
	queuedReq := acquireRequest(g, "second_create", "retrieval")
	q, err := s.Acquire(ctx, p, scope, queuedReq)
	if err != nil || q.Status != "queued" {
		t.Fatal(q, err)
	}
	r, err := s.Mutate(ctx, p, scope, Mutation{MutationID: "winner", Operation: "create", Kind: "artifact", Path: "artifacts/contended.md", Content: "winner", Grant: g})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Acquire(ctx, p, scope, queuedReq)
	requireCode(t, err, "already_exists")
	_, err = s.Acquire(ctx, p, scope, queuedReq)
	requireCode(t, err, "lease_lost")
	current := lease(t, s, scope, p, "handle:"+r.Handle, "test_fence", "retrieval")
	// Defence in depth: compare the resource fence itself, not merely the grant
	// row's cached fence/state, in the mutation transaction.
	if _, err = s.pool.Exec(ctx, `UPDATE vfs_managed_resources SET fence=fence+1 WHERE scope_key=$1 AND resource=$2`, scope.key(), current.Resource); err != nil {
		t.Fatal(err)
	}
	_, err = s.Mutate(ctx, p, scope, Mutation{MutationID: "superseded", Operation: "update", Handle: r.Handle, ExpectedRevision: 1, Content: "bad", Grant: current})
	requireCode(t, err, "lease_lost")
}
