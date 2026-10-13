package managed

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	vfspath "github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/jackc/pgx/v5"
)

type Store struct{ pool *db.Pool }

func NewStore(pool *db.Pool) *Store { return &Store{pool: pool} }
func (s *Store) begin(ctx context.Context, scope Scope) (pgx.Tx, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var revision int64
	if err = tx.QueryRow(ctx, `SELECT inventory_revision FROM vfs_managed_scopes WHERE scope_key=$1 FOR UPDATE`, scope.key()).Scan(&revision); err != nil {
		_ = tx.Rollback(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fail("not_found", "managed scope not found")
		}
		return nil, err
	}
	return tx, nil
}
func (s *Store) Register(ctx context.Context, scope Scope, root string) (*Scope, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if root != "" && root != scope.root() {
		return nil, fail("forbidden_scope", "root_path must match workspace wiki root")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Prevent registration racing a legacy create or ancestor subtree operation.
	if _, err = tx.Exec(ctx, `LOCK TABLE vfs_nodes IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return nil, err
	}
	var saved Scope
	err = tx.QueryRow(ctx, `SELECT namespace,workspace_id,root_path,inventory_revision FROM vfs_managed_scopes WHERE scope_key=$1`, scope.key()).Scan(&saved.Namespace, &saved.WorkspaceID, &saved.RootPath, &saved.InventoryRevision)
	if err == nil {
		return &saved, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var overlap, occupied bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vfs_managed_scopes WHERE root_path=$1 OR starts_with(root_path,$1||'/') OR starts_with($1,root_path||'/')),
 EXISTS(SELECT 1 FROM vfs_nodes WHERE (absolute_path=$1 OR starts_with(absolute_path,$1||'/')) AND node_kind<>'directory')`, scope.root()).Scan(&overlap, &occupied)
	if err != nil {
		return nil, err
	}
	if overlap || occupied {
		return nil, fail("already_exists", "scope overlaps a managed root or contains legacy files; explicit migration required")
	}
	_, err = tx.Exec(ctx, `INSERT INTO vfs_managed_scopes(scope_key,namespace,workspace_id,root_path) VALUES($1,$2,$3,$4)`, scope.key(), scope.Namespace, scope.WorkspaceID, scope.root())
	if err != nil {
		return nil, err
	}
	if err = allowScope(ctx, tx, scope); err != nil {
		return nil, err
	}
	if _, err = ensureDirs(ctx, tx, scope.root()); err != nil {
		return nil, err
	}
	for _, p := range []string{"inbox", "raw", "outbox", "artifacts"} {
		if _, err = ensureDirs(ctx, tx, scope.root()+"/"+p); err != nil {
			return nil, err
		}
	}
	scope.RootPath = scope.root()
	scope.InventoryRevision = 1
	return &scope, tx.Commit(ctx)
}
func allowScope(ctx context.Context, tx pgx.Tx, scope Scope) error {
	_, err := tx.Exec(ctx, `SELECT set_config('ffs.managed_scope',$1,true)`, scope.key())
	return err
}

// ensureDirs holds the same KEY SHARE locks that the eventual parent_id foreign
// key needs. An existing parent FOR UPDATE blocker must be waited out here,
// before the caller's authoritative lease-clock check, never during INSERT/MOVE.
func ensureDirs(ctx context.Context, tx pgx.Tx, p string) (string, error) {
	var parent string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM vfs_nodes WHERE absolute_path='/' FOR KEY SHARE`).Scan(&parent); err != nil {
		return "", err
	}
	prefix := ""
	for _, part := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		prefix += "/" + part
		var id, kind string
		err := tx.QueryRow(ctx, `SELECT id::text,node_kind FROM vfs_nodes WHERE absolute_path=$1 FOR KEY SHARE`, prefix).Scan(&id, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			tree, e := vfspath.ToLTREE(prefix)
			if e != nil {
				return "", e
			}
			err = tx.QueryRow(ctx, `INSERT INTO vfs_nodes(parent_id,name,absolute_path,path_tree,node_kind) VALUES($1,$2,$3,$4,'directory') RETURNING id::text`, parent, part, prefix, tree).Scan(&id)
			kind = "directory"
		}
		if err != nil {
			return "", err
		}
		if kind != "directory" {
			return "", fail("already_exists", "document parent is not a directory")
		}
		parent = id
	}
	return parent, nil
}

const documentColumns = `d.handle,d.path,d.kind,d.revision,d.checksum,d.total_bytes`

func scanDocument(row pgx.Row, d *Document, extra ...any) error {
	values := []any{&d.Handle, &d.Path, &d.Kind, &d.Revision, &d.Checksum, &d.TotalBytes}
	return row.Scan(append(values, extra...)...)
}
func (s *Store) Read(ctx context.Context, scope Scope, handle, path string, offset int64, limit int) (*ReadResult, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if handle == "" && !relative(path) || handle != "" && !identifier(handle) {
		return nil, fail("invalid_request", "invalid document identity")
	}
	var d Document
	var content string
	err := scanDocument(s.pool.QueryRow(ctx, `SELECT `+documentColumns+`,n.content_text FROM vfs_managed_documents d JOIN vfs_nodes n ON n.id=d.node_id WHERE d.scope_key=$1 AND (($2<>'' AND d.handle=$2) OR ($2='' AND d.path=$3))`, scope.key(), handle, path), &d, &content)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fail("not_found", "document not found")
	}
	if err != nil {
		return nil, err
	}
	return chunk(d, content, offset, limit)
}

type inventoryCursor struct {
	Scope    string `json:"s"`
	Filter   string `json:"f"`
	Revision int64  `json:"r"`
	Last     string `json:"l"`
}

func (s *Store) Inventory(ctx context.Context, scope Scope, q InventoryQuery) (*Inventory, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if q.Kind != "" && q.Kind != "raw" && q.Kind != "artifact" {
		return nil, fail("invalid_request", "invalid kind")
	}
	if q.Limit == 0 {
		q.Limit = 100
	}
	if q.Limit < 1 || q.Limit > 1000 || len(q.Query) > 4096 {
		return nil, fail("invalid_request", "invalid inventory query")
	}
	c := inventoryCursor{Scope: scope.key(), Filter: hash([]string{q.Kind, q.Query})}
	if q.Cursor != "" {
		var parsed inventoryCursor
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(b, &parsed) != nil || parsed.Scope != c.Scope || parsed.Filter != c.Filter || !identifier(parsed.Last) {
			return nil, fail("invalid_request", "invalid inventory cursor")
		}
		c = parsed
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	result := &Inventory{Entries: []Document{}, IsComplete: true}
	err = tx.QueryRow(ctx, `SELECT inventory_revision FROM vfs_managed_scopes WHERE scope_key=$1`, scope.key()).Scan(&result.InventoryRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fail("not_found", "scope not found")
	}
	if err != nil {
		return nil, err
	}
	if q.Cursor != "" && c.Revision != result.InventoryRevision {
		return nil, fail("revision_conflict", "inventory changed; restart enumeration")
	}
	c.Revision = result.InventoryRevision
	err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE $3='' OR strpos(d.path,$3)>0 OR strpos(n.content_text,$3)>0) FROM vfs_managed_documents d JOIN vfs_nodes n ON n.id=d.node_id WHERE d.scope_key=$1 AND ($2='' OR d.kind=$2)`, scope.key(), q.Kind, q.Query).Scan(&result.ExaminedCount, &result.TotalCount)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT `+documentColumns+` FROM vfs_managed_documents d JOIN vfs_nodes n ON n.id=d.node_id WHERE d.scope_key=$1 AND ($2='' OR d.kind=$2) AND ($3='' OR strpos(d.path,$3)>0 OR strpos(n.content_text,$3)>0) AND d.handle>$4 ORDER BY d.handle LIMIT $5`, scope.key(), q.Kind, q.Query, c.Last, q.Limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d Document
		if err = rows.Scan(&d.Handle, &d.Path, &d.Kind, &d.Revision, &d.Checksum, &d.TotalBytes); err != nil {
			return nil, err
		}
		result.Entries = append(result.Entries, d)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(result.Entries) > q.Limit {
		result.Entries = result.Entries[:q.Limit]
		result.IsComplete = false
		c.Last = result.Entries[len(result.Entries)-1].Handle
		b, _ := json.Marshal(c)
		next := base64.RawURLEncoding.EncodeToString(b)
		result.NextCursor = &next
	}
	return result, tx.Commit(ctx)
}
func (s *Store) Receipt(ctx context.Context, scope Scope, id string) (*Receipt, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if !identifier(id) {
		return nil, fail("invalid_request", "invalid mutation_id")
	}
	var result Receipt
	var b []byte
	err := s.pool.QueryRow(ctx, `SELECT receipt FROM vfs_managed_receipts WHERE scope_key=$1 AND mutation_id=$2`, scope.key(), id).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fail("not_found", "mutation not found")
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
