package managed

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type storedLease struct {
	Grant
	State    string
	Hash     string
	Priority int
	Role     string
}

func readLease(ctx context.Context, tx pgx.Tx, scope Scope, id string) (*storedLease, error) {
	var l storedLease
	err := tx.QueryRow(ctx, `SELECT lease_request_id,resource,holder,operation_id,coalesce(fence,0),expires_at,state,request_hash,priority,role FROM vfs_managed_lease_requests WHERE scope_key=$1 AND lease_request_id=$2 FOR UPDATE`, scope.key(), id).Scan(&l.LeaseRequestID, &l.Resource, &l.Holder, &l.OperationID, &l.Fence, &l.ExpiresAt, &l.State, &l.Hash, &l.Priority, &l.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &l, err
}
func currentTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now)
	return now, err
}
func lockResource(ctx context.Context, tx pgx.Tx, scope Scope, resource string) error {
	_, err := tx.Exec(ctx, `INSERT INTO vfs_managed_resources(scope_key,resource) VALUES($1,$2) ON CONFLICT DO NOTHING`, scope.key(), resource)
	if err != nil {
		return err
	}
	var fence int64
	return tx.QueryRow(ctx, `SELECT fence FROM vfs_managed_resources WHERE scope_key=$1 AND resource=$2 FOR UPDATE`, scope.key(), resource).Scan(&fence)
}
func checkResource(ctx context.Context, tx pgx.Tx, scope Scope, resource string) error {
	var exists bool
	if strings.HasPrefix(resource, "path:") {
		p := strings.TrimPrefix(resource, "path:")
		if !validDocumentPath("raw", p) && !validDocumentPath("artifact", p) {
			return fail("invalid_request", "invalid create resource")
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_nodes WHERE absolute_path=$1)`, scope.root()+"/"+p).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fail("already_exists", "existing document must use its handle resource")
		}
		return nil
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_managed_documents WHERE scope_key=$1 AND handle=$2 AND node_id IS NOT NULL)`, scope.key(), strings.TrimPrefix(resource, "handle:")).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fail("not_found", "document not found")
	}
	return nil
}
func (s *Store) Acquire(ctx context.Context, p Principal, scope Scope, a Acquire) (*LeaseResult, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	if err := p.lease(scope, a); err != nil {
		return nil, err
	}
	tx, err := s.begin(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockResource(ctx, tx, scope, a.Resource); err != nil {
		return nil, err
	}
	now, err := currentTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='lost' WHERE scope_key=$1 AND resource=$2 AND state IN ('queued','granted') AND expires_at<=$3`, scope.key(), a.Resource, now); err != nil {
		return nil, err
	}
	existing, err := readLease(ctx, tx, scope, a.LeaseRequestID)
	if err != nil {
		return nil, err
	}
	// Expiration cleanup or the request-row lock can itself wait. Refresh the
	// authoritative clock before returning an existing grant or minting one.
	now, err = currentTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		if existing.Hash != hash(a) {
			return nil, fail("idempotency_conflict", "lease_request_id already used with another payload")
		}
		if (existing.State == "queued" || existing.State == "granted") && !existing.ExpiresAt.After(now) {
			if _, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='lost' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), a.LeaseRequestID); err != nil {
				return nil, err
			}
			if err = tx.Commit(ctx); err != nil {
				return nil, err
			}
			return nil, fail("lease_lost", "lease request expired while waiting for its lock")
		}
		if existing.State == "released" || existing.State == "lost" {
			return nil, fail("lease_lost", "lease request is terminal; use a new request identity")
		}
		if existing.State == "granted" {
			return &LeaseResult{Status: "granted", Grant: &existing.Grant}, tx.Commit(ctx)
		}
	} else {
		var currentFence int64
		if err = tx.QueryRow(ctx, `SELECT fence FROM vfs_managed_resources WHERE scope_key=$1 AND resource=$2`, scope.key(), a.Resource).Scan(&currentFence); err != nil {
			return nil, err
		}
		if currentFence != *a.ExpectedFence {
			priority := 1
			if a.Priority != "retrieval" {
				priority = 0
			}
			_, err = tx.Exec(ctx, `INSERT INTO vfs_managed_lease_requests(scope_key,lease_request_id,resource,holder,operation_id,priority,role,request_hash,state,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'lost',$9)`, scope.key(), a.LeaseRequestID, a.Resource, a.Holder, a.OperationID, priority, a.Priority, hash(a), now)
			if err != nil {
				return nil, err
			}
			if err = tx.Commit(ctx); err != nil {
				return nil, err
			}
			return nil, fail("lease_lost", "resource fence advanced before acquire; stale request cannot acquire")
		}
		if err = checkResource(ctx, tx, scope, a.Resource); err != nil {
			return nil, err
		}
		priority := 1
		if a.Priority != "retrieval" {
			priority = 0
		}
		_, err = tx.Exec(ctx, `INSERT INTO vfs_managed_lease_requests(scope_key,lease_request_id,resource,holder,operation_id,priority,role,request_hash,state,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'queued',$9)`, scope.key(), a.LeaseRequestID, a.Resource, a.Holder, a.OperationID, priority, a.Priority, hash(a), now.Add(5*time.Minute))
		if err != nil {
			return nil, err
		}
	}
	var busy bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_managed_lease_requests WHERE scope_key=$1 AND resource=$2 AND state='granted')`, scope.key(), a.Resource).Scan(&busy); err != nil {
		return nil, err
	}
	result := &LeaseResult{Status: "queued"}
	if !busy {
		var first string
		if err = tx.QueryRow(ctx, `SELECT lease_request_id FROM vfs_managed_lease_requests WHERE scope_key=$1 AND resource=$2 AND state='queued' ORDER BY priority,sequence LIMIT 1`, scope.key(), a.Resource).Scan(&first); err != nil {
			return nil, err
		}
		if first == a.LeaseRequestID {
			// A queued path-create may have lost to a committed creator, or an
			// existing handle may have been deleted while it waited.
			if resourceErr := checkResource(ctx, tx, scope, a.Resource); resourceErr != nil {
				if _, ok := resourceErr.(*Error); !ok {
					return nil, resourceErr
				}
				if _, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='lost' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), a.LeaseRequestID); err != nil {
					return nil, err
				}
				if err = tx.Commit(ctx); err != nil {
					return nil, err
				}
				return nil, resourceErr
			}
			var fence int64
			if err = tx.QueryRow(ctx, `UPDATE vfs_managed_resources SET fence=fence+1 WHERE scope_key=$1 AND resource=$2 RETURNING fence`, scope.key(), a.Resource).Scan(&fence); err != nil {
				return nil, err
			}
			expires := now.Add(time.Duration(a.TTLSeconds) * time.Second)
			_, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='granted',fence=$3,expires_at=$4 WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), a.LeaseRequestID, fence, expires)
			if err != nil {
				return nil, err
			}
			result = &LeaseResult{Status: "granted", Grant: &Grant{LeaseRequestID: a.LeaseRequestID, Resource: a.Resource, Holder: a.Holder, OperationID: a.OperationID, Fence: fence, ExpiresAt: expires}}
		}
	}
	return result, tx.Commit(ctx)
}
func matchGrant(l *storedLease, g Grant) bool {
	return l != nil && l.Resource == g.Resource && l.Holder == g.Holder && l.OperationID == g.OperationID && l.Fence == g.Fence && l.LeaseRequestID == g.LeaseRequestID
}
func checkGrant(ctx context.Context, tx pgx.Tx, scope Scope, g Grant) (*storedLease, error) {
	if !g.valid() {
		return nil, fail("lease_lost", "invalid grant")
	}
	if err := lockResource(ctx, tx, scope, g.Resource); err != nil {
		return nil, err
	}
	l, err := readLease(ctx, tx, scope, g.LeaseRequestID)
	if err != nil {
		return nil, err
	}
	now, err := currentTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	var resourceFence int64
	if err = tx.QueryRow(ctx, `SELECT fence FROM vfs_managed_resources WHERE scope_key=$1 AND resource=$2`, scope.key(), g.Resource).Scan(&resourceFence); err != nil {
		return nil, err
	}
	if !matchGrant(l, g) || l.State != "granted" || l.Fence != resourceFence || !l.ExpiresAt.After(now) {
		return nil, fail("lease_lost", "lease is not current or has expired")
	}
	return l, nil
}
func (s *Store) Renew(ctx context.Context, p Principal, scope Scope, c LeaseChange) (*LeaseResult, error) {
	if !p.allowed(scope) {
		return nil, fail("forbidden_scope", "workspace is not authorized")
	}
	if err := validateTTL(&c.TTLSeconds); err != nil {
		return nil, err
	}
	tx, err := s.begin(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	l, err := checkGrant(ctx, tx, scope, c.Grant)
	if err != nil {
		return nil, err
	}
	if err = p.lease(scope, Acquire{Priority: l.Role}); err != nil {
		return nil, err
	}
	var waiting bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_managed_lease_requests WHERE scope_key=$1 AND resource=$2 AND state='queued' AND priority<$3 AND expires_at>clock_timestamp())`, scope.key(), l.Resource, l.Priority).Scan(&waiting)
	if err != nil {
		return nil, err
	}
	if waiting {
		return nil, fail("lease_lost", "higher-priority mutation is waiting; release the grant")
	}
	err = tx.QueryRow(ctx, `UPDATE vfs_managed_lease_requests SET expires_at=clock_timestamp()+($3*interval '1 second') WHERE scope_key=$1 AND lease_request_id=$2 AND expires_at>clock_timestamp() RETURNING expires_at`, scope.key(), l.LeaseRequestID, c.TTLSeconds).Scan(&l.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fail("lease_lost", "lease expired")
	}
	if err != nil {
		return nil, err
	}
	return &LeaseResult{Status: "granted", Grant: &l.Grant}, tx.Commit(ctx)
}
func (s *Store) Release(ctx context.Context, p Principal, scope Scope, g Grant) error {
	if !p.allowed(scope) {
		return fail("forbidden_scope", "workspace is not authorized")
	}
	if !g.valid() {
		return fail("lease_lost", "invalid grant")
	}
	tx, err := s.begin(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = lockResource(ctx, tx, scope, g.Resource); err != nil {
		return err
	}
	l, err := readLease(ctx, tx, scope, g.LeaseRequestID)
	if err != nil {
		return err
	}
	if !matchGrant(l, g) {
		return fail("lease_lost", "lease does not match")
	}
	if err = p.lease(scope, Acquire{Priority: l.Role}); err != nil {
		return err
	}
	if l.State == "released" {
		return tx.Commit(ctx)
	}
	if _, err = checkGrant(ctx, tx, scope, g); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='released' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), g.LeaseRequestID)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ResourceState is read before recording a new lease request. An observed fence
// must never be refreshed on an old request identity after a conflict.
func (s *Store) Resource(ctx context.Context, scope Scope, resource string) (*ResourceState, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if !validResource(resource) {
		return nil, fail("invalid_request", "invalid resource")
	}
	result := &ResourceState{Resource: resource}
	err := s.pool.QueryRow(ctx, `SELECT coalesce(r.fence,0) FROM vfs_managed_scopes s LEFT JOIN vfs_managed_resources r ON r.scope_key=s.scope_key AND r.resource=$2 WHERE s.scope_key=$1`, scope.key(), resource).Scan(&result.Fence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fail("not_found", "scope not found")
	}
	return result, err
}
