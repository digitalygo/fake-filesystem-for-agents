package managed

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"

	vfspath "github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/jackc/pgx/v5"
)

func newHandle() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "doc_" + hex.EncodeToString(b[:]), nil
}
func (s *Store) Mutate(ctx context.Context, p Principal, scope Scope, m Mutation) (*Receipt, error) {
	if !p.allowed(scope) {
		return nil, fail("forbidden_scope", "workspace is not authorized")
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	tx, err := s.begin(ctx, scope)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var payload []byte
	var previousHash string
	err = tx.QueryRow(ctx, `SELECT request_hash,receipt FROM vfs_managed_receipts WHERE scope_key=$1 AND mutation_id=$2`, scope.key(), m.MutationID).Scan(&previousHash, &payload)
	if err == nil {
		var receipt Receipt
		if err = json.Unmarshal(payload, &receipt); err != nil {
			return nil, err
		}
		if err = p.mutation(scope, m, receipt.Kind); err != nil {
			return nil, err
		}
		if previousHash != m.requestHash() {
			return nil, fail("idempotency_conflict", "mutation_id already used with another payload")
		}
		return &receipt, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// Obtain the ordinary write relation locks up front as well. Otherwise a
	// concurrent maintenance SHARE lock could block a later INSERT/UPDATE lock
	// upgrade after the authoritative lease check. ROW EXCLUSIVE is compatible
	// with other writers and does not pause unrelated managed resources.
	if _, err = tx.Exec(ctx, `LOCK TABLE vfs_nodes, vfs_managed_documents, vfs_managed_scopes, vfs_managed_receipts, vfs_managed_lease_requests, vfs_managed_resources IN ROW EXCLUSIVE MODE`); err != nil {
		return nil, err
	}
	var d Document
	var nodeID string
	if m.Operation == "create" {
		d = Document{Path: m.Path, Kind: m.Kind, Revision: 1, Checksum: digest(m.Content), TotalBytes: int64(len(m.Content))}
	} else {
		err = scanDocument(tx.QueryRow(ctx, `SELECT `+documentColumns+`,n.id::text FROM vfs_managed_documents d JOIN vfs_nodes n ON n.id=d.node_id WHERE d.scope_key=$1 AND d.handle=$2 FOR UPDATE OF d,n`, scope.key(), m.Handle), &d, &nodeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fail("not_found", "document not found")
		}
		if err != nil {
			return nil, err
		}
		if d.Revision != m.ExpectedRevision {
			return nil, fail("revision_conflict", "changes were not applied; reread the document before proposing another mutation")
		}
	}
	if err = p.mutation(scope, m, d.Kind); err != nil {
		return nil, err
	}
	if m.Kind != "" && m.Kind != d.Kind {
		return nil, fail("invalid_request", "document kind mismatch")
	}
	if m.Grant.Resource != resourceFor(m) {
		return nil, fail("lease_lost", "grant resource does not match mutation identity")
	}
	if m.Operation == "move" {
		if !validDocumentPath(d.Kind, m.Path) {
			return nil, fail("forbidden_scope", "move crosses document namespace")
		}
		if d.Kind == "raw" && strings.HasPrefix(d.Path, "outbox/") && !strings.HasPrefix(m.Path, "outbox/") {
			return nil, fail("immutable", "withdrawn RAW cannot return to an active namespace")
		}
	}
	if m.Operation == "create" || m.Operation == "move" {
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_nodes WHERE absolute_path=$1)`, scope.root()+"/"+m.Path).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			return nil, fail("already_exists", "destination already exists")
		}
	}
	// A grant obtained before outbox queued is not permission to begin a later
	// low-priority mutation. Only a transaction already applying may finish.
	current, err := checkGrant(ctx, tx, scope, m.Grant)
	if err != nil {
		return nil, err
	}
	var priorityWaiting bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_managed_lease_requests WHERE scope_key=$1 AND resource=$2 AND state='queued' AND priority<$3 AND expires_at>clock_timestamp())`, scope.key(), current.Resource, current.Priority).Scan(&priorityWaiting)
	if err != nil {
		return nil, err
	}
	if priorityWaiting {
		if _, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='lost' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), current.LeaseRequestID); err != nil {
			return nil, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		return nil, fail("lease_lost", "higher-priority mutation queued before this mutation began")
	}
	if err = allowScope(ctx, tx, scope); err != nil {
		return nil, err
	}
	var parentID string
	if m.Operation == "create" || m.Operation == "move" {
		if parentID, err = ensureDirs(ctx, tx, scope.root()+"/"+path.Dir(m.Path)); err != nil {
			return nil, err
		}
	}
	// All write-table, scope, document, destination-parent, lease-row and resource locks precede this DB
	// clock check. There is no remote I/O in this transaction.
	if _, err = checkGrant(ctx, tx, scope, m.Grant); err != nil {
		return nil, err
	}
	if m.Operation == "create" {
		if d.Handle, err = newHandle(); err != nil {
			return nil, err
		}
		full := scope.root() + "/" + m.Path
		tree, e := vfspath.ToLTREE(full)
		if e != nil {
			return nil, e
		}
		err = tx.QueryRow(ctx, `INSERT INTO vfs_nodes(parent_id,name,absolute_path,path_tree,node_kind,content_text,size_bytes,mime_type,checksum_sha256) VALUES($1,$2,$3,$4,'file',$5,$6,'text/markdown; charset=utf-8',$7) RETURNING id::text`, parentID, path.Base(m.Path), full, tree, m.Content, d.TotalBytes, []byte(d.Checksum)).Scan(&nodeID)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO vfs_managed_documents(handle,scope_key,node_id,path,kind,revision,checksum,total_bytes) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, d.Handle, scope.key(), nodeID, d.Path, d.Kind, d.Revision, d.Checksum, d.TotalBytes)
	} else {
		d.Revision++
		switch m.Operation {
		case "update":
			d.Checksum = digest(m.Content)
			d.TotalBytes = int64(len(m.Content))
			_, err = tx.Exec(ctx, `UPDATE vfs_nodes SET content_text=$2,size_bytes=$3,checksum_sha256=$4,updated_at=clock_timestamp() WHERE id=$1`, nodeID, m.Content, d.TotalBytes, []byte(d.Checksum))
		case "move":
			d.Path = m.Path
			full := scope.root() + "/" + m.Path
			var tree string
			tree, err = vfspath.ToLTREE(full)
			if err == nil {
				_, err = tx.Exec(ctx, `UPDATE vfs_nodes SET parent_id=$2,name=$3,absolute_path=$4,path_tree=$5,updated_at=clock_timestamp() WHERE id=$1`, nodeID, parentID, path.Base(m.Path), full, tree)
			}
		case "delete":
			_, err = tx.Exec(ctx, `DELETE FROM vfs_nodes WHERE id=$1`, nodeID)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `UPDATE vfs_managed_documents SET path=$3,revision=$4,checksum=$5,total_bytes=$6 WHERE scope_key=$1 AND handle=$2`, scope.key(), d.Handle, d.Path, d.Revision, d.Checksum, d.TotalBytes)
		}
	}
	if err != nil {
		return nil, err
	}
	receipt := &Receipt{MutationID: m.MutationID, Status: "applied", Handle: d.Handle, Path: d.Path, Kind: d.Kind, Revision: d.Revision, Checksum: d.Checksum, Deleted: m.Operation == "delete"}
	payload, err = json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `UPDATE vfs_managed_scopes SET inventory_revision=inventory_revision+1 WHERE scope_key=$1`, scope.key()); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO vfs_managed_receipts(scope_key,mutation_id,request_hash,receipt) VALUES($1,$2,$3,$4)`, scope.key(), m.MutationID, m.requestHash(), payload); err != nil {
		return nil, err
	}
	// A grant covers one committed mutation. A queued higher-priority request is
	// now eligible before another retrieval mutation can acquire a new grant.
	if _, err = tx.Exec(ctx, `UPDATE vfs_managed_lease_requests SET state='released' WHERE scope_key=$1 AND lease_request_id=$2`, scope.key(), m.Grant.LeaseRequestID); err != nil {
		return nil, err
	}
	return receipt, tx.Commit(ctx)
}
