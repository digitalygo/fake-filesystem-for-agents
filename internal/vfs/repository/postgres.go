package repository

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type postgresRepo struct {
	q querier
	p *db.Pool
}

func NewPostgres(pool *db.Pool) Repository {
	return &postgresRepo{q: pool, p: pool}
}

func (r *postgresRepo) Ping(ctx context.Context) error {
	if r.p == nil {
		return fmt.Errorf("repository: not connected")
	}
	return r.p.Ping(ctx)
}

func (r *postgresRepo) Root(ctx context.Context) (*VFSNode, error) {
	return findNodeByPath(ctx, r.q, "/")
}

func (r *postgresRepo) Create(ctx context.Context, node *VFSNode) error {
	normalized, err := validateCreateInput(node)
	if err != nil {
		return err
	}
	node.AbsolutePath = normalized
	ptree, err := path.ToLTREE(normalized)
	if err != nil {
		return fmt.Errorf("repository: %w", err)
	}
	node.PathTree = ptree
	return r.withTx(ctx, func(ctx context.Context, q querier) error {
		return createLocked(ctx, q, node, normalized)
	})
}
func validateCreateInput(node *VFSNode) (string, error) {
	if node.AbsolutePath == "" {
		return "", fmt.Errorf("repository: AbsolutePath must not be empty")
	}
	if !node.Kind.IsValid() {
		return "", fmt.Errorf("repository: invalid node kind %q", node.Kind)
	}
	normalized, err := path.Validate(node.AbsolutePath)
	if err != nil {
		return "", fmt.Errorf("repository: %w", err)
	}
	return normalized, nil
}
func createLocked(ctx context.Context, q querier, node *VFSNode, normalized string) error {
	paths := append([]string{normalized}, ancestors(normalized)...)
	sort.Strings(paths)
	for _, p := range paths {
		if err := lockPath(ctx, q, p); err != nil {
			return err
		}
	}
	parentPath := path.Parent(normalized)
	var parentID *string
	if normalized != "/" {
		pn, err := findNodeByPath(ctx, q, parentPath)
		if err != nil {
			return fmt.Errorf("repository: parent lookup %q: %w", parentPath, err)
		}
		if pn == nil {
			return fmt.Errorf("repository: parent %q not found", parentPath)
		}
		if pn.Kind != domain.KindDirectory {
			return fmt.Errorf("repository: parent %q is not a directory", parentPath)
		}
		parentID = &pn.ID
	}
	return insertNode(ctx, q, parentID, path.Base(normalized), node)
}
func createBoundedLocked(ctx context.Context, q querier, node *VFSNode, normalized string) error {
	if normalized != "/" && (node.ParentID == nil || *node.ParentID == "") {
		return fmt.Errorf("repository: CreateBounded requires parent ID for %q", normalized)
	}
	err := insertNode(ctx, q, node.ParentID, path.Base(normalized), node)
	if err != nil {
		if isManagedDenied(err) {
			return ErrManagedDenied
		}
		if isUniqueViolation(err) {
			return ErrFileExists
		}
		return fmt.Errorf("repository: %w", err)
	}
	return nil
}
func insertNode(ctx context.Context, q querier, parentID *string, name string, node *VFSNode) error {
	return q.QueryRow(ctx, `
		INSERT INTO vfs_nodes (parent_id, name, absolute_path, path_tree, node_kind, content_text, blob_id, size_bytes, mime_type, checksum_sha256)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, created_at, updated_at
	`, strToUUID(parentID), name, node.AbsolutePath, node.PathTree, string(node.Kind),
		node.ContentText, strToUUID(node.BlobID), node.SizeBytes, node.MIMEType, encChecksum(node.Checksum),
	).Scan(&node.ID, &node.CreatedAt, &node.UpdatedAt)
}
func ancestors(p string) []string {
	var out []string
	for p = path.Parent(p); p != "/"; p = path.Parent(p) {
		out = append(out, p)
	}
	return out
}
func (r *postgresRepo) FindByPath(ctx context.Context, absolutePath string) (*VFSNode, error) {
	return findNodeByPath(ctx, r.q, absolutePath)
}
func (r *postgresRepo) Update(ctx context.Context, node *VFSNode) error {
	if node.ID == "" {
		return fmt.Errorf("repository: Update requires node ID")
	}
	tag, err := r.q.Exec(ctx, `
		UPDATE vfs_nodes SET
			content_text = $1, blob_id = $2, size_bytes = $3,
			mime_type = $4, checksum_sha256 = $5, updated_at = now()
		WHERE id = $6
	`, node.ContentText, strToUUID(node.BlobID), node.SizeBytes,
		node.MIMEType, encChecksum(node.Checksum), node.ID,
	)
	if err != nil {
		return fmt.Errorf("repository: Update: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repository: Update: node %s not found", node.ID)
	}
	return nil
}

const managedDeniedMessage = "managed namespace requires structured access"

func isManagedDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501" && pgErr.Message == managedDeniedMessage
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
func (r *postgresRepo) DeleteFile(ctx context.Context, absolutePath string) (*VFSNode, error) {
	normalized, err := path.Validate(absolutePath)
	if err != nil {
		return nil, fmt.Errorf("repository: DeleteFile: %w", err)
	}
	if normalized == "/" {
		return nil, fmt.Errorf("repository: DeleteFile: cannot delete root")
	}
	var deleted *VFSNode
	err = r.withTx(ctx, func(ctx context.Context, q querier) error {
		if err := lockPath(ctx, q, normalized); err != nil {
			return err
		}
		var targetID string
		var targetKind domain.NodeKind
		lockErr := q.QueryRow(ctx, `
			SELECT n.id, n.node_kind
			FROM vfs_nodes n
			WHERE n.absolute_path = $1
			  AND NOT EXISTS (
				SELECT 1 FROM vfs_managed_scopes managed
				WHERE n.absolute_path = managed.root_path
				   OR starts_with(n.absolute_path, managed.root_path || '/')
			  )
			FOR UPDATE OF n
		`, normalized).Scan(&targetID, &targetKind)
		if lockErr != nil {
			if isManagedDenied(lockErr) {
				return ErrManagedDenied
			}
			if isNoRows(lockErr) {
				return ErrFileNotFound
			}
			return fmt.Errorf("repository: DeleteFile lookup: %w", lockErr)
		}
		if targetKind == domain.KindDirectory {
			return ErrIsDirectory
		}
		if targetKind != domain.KindFile {
			return fmt.Errorf("repository: DeleteFile: unexpected node kind %q", targetKind)
		}
		var hasChildren bool
		childErr := q.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM vfs_nodes WHERE parent_id = $1)
		`, targetID).Scan(&hasChildren)
		if childErr != nil {
			return fmt.Errorf("repository: DeleteFile child check: %w", childErr)
		}
		if hasChildren {
			return fmt.Errorf("repository: DeleteFile: file %q has linked children", normalized)
		}
		node := &VFSNode{}
		scanErr := q.QueryRow(ctx, `
			DELETE FROM vfs_nodes
			WHERE id = $1 AND absolute_path = $2 AND node_kind = 'file'
			RETURNING id, absolute_path
		`, targetID, normalized).Scan(&node.ID, &node.AbsolutePath)
		if scanErr != nil {
			if isManagedDenied(scanErr) {
				return ErrManagedDenied
			}
			if isNoRows(scanErr) {
				return ErrFileNotFound
			}
			return fmt.Errorf("repository: DeleteFile: %w", scanErr)
		}
		deleted = node
		return nil
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}
func (r *postgresRepo) UpdateFileAtPath(ctx context.Context, node *VFSNode, expectedPath string) error {
	if node == nil || node.ID == "" {
		return fmt.Errorf("repository: UpdateFileAtPath requires node ID")
	}
	normalized, err := path.Validate(expectedPath)
	if err != nil {
		return fmt.Errorf("repository: UpdateFileAtPath: %w", err)
	}
	tag, err := r.q.Exec(ctx, `
		UPDATE vfs_nodes SET
			content_text = $1, blob_id = $2, size_bytes = $3,
			mime_type = $4, checksum_sha256 = $5, updated_at = now()
		WHERE id = $6 AND absolute_path = $7 AND node_kind = 'file'
	`, node.ContentText, strToUUID(node.BlobID), node.SizeBytes,
		node.MIMEType, encChecksum(node.Checksum), node.ID, normalized,
	)
	if err != nil {
		if isManagedDenied(err) {
			return ErrManagedDenied
		}
		return fmt.Errorf("repository: UpdateFileAtPath: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrPathChanged
	}
	return nil
}
func (r *postgresRepo) Delete(ctx context.Context, absolutePath string) error {
	normalized, err := path.Validate(absolutePath)
	if err != nil {
		return fmt.Errorf("repository: Delete: %w", err)
	}
	if normalized == "/" {
		return fmt.Errorf("repository: Delete: cannot delete root")
	}

	return r.withTx(ctx, func(ctx context.Context, q querier) error {
		if err := lockPath(ctx, q, normalized); err != nil {
			return err
		}
		return deleteSubtree(ctx, q, normalized)
	})
}
func (r *postgresRepo) MoveSubtree(ctx context.Context, srcPath, dstPath string) error {
	normalizedSrc, normalizedDst, err := validateMoveInput(srcPath, dstPath)
	if err != nil {
		return err
	}

	dstParent := path.Parent(normalizedDst)
	return r.withTx(ctx, func(ctx context.Context, q querier) error {
		for _, p := range sortPaths(normalizedSrc, normalizedDst, dstParent) {
			if e := lockPath(ctx, q, p); e != nil {
				return e
			}
		}
		return moveSubtreeCore(ctx, q, normalizedSrc, normalizedDst, dstParent)
	})
}
func (r *postgresRepo) LockScope(ctx context.Context, absolutePath string) error {
	normalized, err := path.Validate(absolutePath)
	if err != nil {
		return fmt.Errorf("repository: LockScope: %w", err)
	}
	return lockPath(ctx, r.q, normalized)
}
func (r *postgresRepo) ListChildren(ctx context.Context, parentPath string) ([]*VFSNode, error) {
	parent, err := findNodeByPath(ctx, r.q, parentPath)
	if err != nil {
		return nil, fmt.Errorf("repository: ListChildren: %w", err)
	}
	if parent == nil {
		return nil, fmt.Errorf("repository: ListChildren: parent %q not found", parentPath)
	}

	rows, err := r.q.Query(ctx, querySelectNodes+` WHERE n.parent_id = $1 ORDER BY n.name`, parent.ID)
	if err != nil {
		return nil, fmt.Errorf("repository: ListChildren: %w", err)
	}
	defer rows.Close()
	return scanNodes(rows)
}
func (r *postgresRepo) ListDescendants(ctx context.Context, rootPath string) ([]*VFSNode, error) {
	normalized, err := path.Validate(rootPath)
	if err != nil {
		return nil, fmt.Errorf("repository: ListDescendants: %w", err)
	}
	ptree, err := path.ToLTREE(normalized)
	if err != nil {
		return nil, fmt.Errorf("repository: ListDescendants: %w", err)
	}

	rows, err := r.q.Query(ctx, querySelectNodes+` WHERE n.path_tree <@ $1 AND n.path_tree != $1 ORDER BY n.path_tree`, ptree)
	if err != nil {
		return nil, fmt.Errorf("repository: ListDescendants: %w", err)
	}
	defer rows.Close()
	return scanNodes(rows)
}
func (r *postgresRepo) ListDescendantsBounded(ctx context.Context, rootPath string, maxNodes int) ([]*VFSNode, bool, error) {
	normalized, err := path.Validate(rootPath)
	if err != nil {
		return nil, false, fmt.Errorf("repository: ListDescendantsBounded: %w", err)
	}
	ptree, err := path.ToLTREE(normalized)
	if err != nil {
		return nil, false, fmt.Errorf("repository: ListDescendantsBounded: %w", err)
	}

	// Fetch maxNodes+1 to detect whether more exist.
	rows, err := r.q.Query(ctx, querySelectNodes+` WHERE n.path_tree <@ $1 AND n.path_tree != $1 ORDER BY n.path_tree LIMIT $2`, ptree, maxNodes+1)
	if err != nil {
		return nil, false, fmt.Errorf("repository: ListDescendantsBounded: %w", err)
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, false, fmt.Errorf("repository: ListDescendantsBounded: %w", err)
	}
	if len(nodes) > maxNodes {
		return nodes[:maxNodes], true, nil
	}
	return nodes, false, nil
}
func (r *postgresRepo) HasAnyDescendant(ctx context.Context, rootPath string) (bool, error) {
	normalized, err := path.Validate(rootPath)
	if err != nil {
		return false, fmt.Errorf("repository: HasAnyDescendant: %w", err)
	}
	ptree, err := path.ToLTREE(normalized)
	if err != nil {
		return false, fmt.Errorf("repository: HasAnyDescendant: %w", err)
	}

	var exists bool
	err = r.q.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM vfs_nodes WHERE path_tree <@ $1 AND path_tree != $1
		)
	`, ptree).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("repository: HasAnyDescendant: %w", err)
	}
	return exists, nil
}
func (r *postgresRepo) CreateBlob(ctx context.Context, blob *BlobRecord) error {
	if blob.StorageKey == "" {
		return fmt.Errorf("repository: CreateBlob: storage_key must not be empty")
	}
	return r.q.QueryRow(ctx, `
		INSERT INTO vfs_blobs (storage_key, size_bytes, mime_type, checksum_sha256)
		VALUES ($1, $2, $3, $4)
		RETURNING blob_id, created_at, updated_at
	`, blob.StorageKey, blob.SizeBytes, blob.MIMEType, encChecksum(blob.Checksum),
	).Scan(&blob.ID, &blob.CreatedAt, &blob.UpdatedAt)
}
func (r *postgresRepo) FindBlob(ctx context.Context, blobID string) (*BlobRecord, error) {
	var b BlobRecord
	var checksum *string
	err := r.q.QueryRow(ctx, `
		SELECT blob_id, storage_key, size_bytes, mime_type, checksum_sha256::text, created_at, updated_at
		FROM vfs_blobs WHERE blob_id = $1
	`, blobID).Scan(&b.ID, &b.StorageKey, &b.SizeBytes, &b.MIMEType, &checksum, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("repository: FindBlob: %w", err)
	}
	if checksum != nil {
		b.Checksum = *checksum
	}
	return &b, nil
}
func (r *postgresRepo) DeleteBlob(ctx context.Context, blobID string) error {
	_, err := r.q.Exec(ctx, `DELETE FROM vfs_blobs WHERE blob_id = $1`, blobID)
	if err != nil {
		return fmt.Errorf("repository: DeleteBlob: %w", err)
	}
	return nil
}
func (r *postgresRepo) BeginTx(ctx context.Context) (Tx, error) {
	if r.p == nil {
		return nil, fmt.Errorf("repository: not connected")
	}
	tx, err := r.p.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("repository: BeginTx: %w", err)
	}
	return &postgresTx{tx: tx, q: tx}, nil
}

var querySelectNodes = `
	SELECT n.id, n.parent_id::text, n.name, n.absolute_path, n.path_tree::text,
	       n.node_kind, n.content_text, n.blob_id::text,
	       n.size_bytes, n.mime_type, n.checksum_sha256::text,
	       n.created_at, n.updated_at
	FROM (SELECT visible.* FROM vfs_nodes visible
          WHERE NOT EXISTS (SELECT 1 FROM vfs_managed_scopes managed
            WHERE visible.absolute_path = managed.root_path
               OR starts_with(visible.absolute_path, managed.root_path || '/'))) n
`

func findNodeByPath(ctx context.Context, q querier, absolutePath string) (*VFSNode, error) {
	normalized, err := path.Validate(absolutePath)
	if err != nil {
		return nil, fmt.Errorf("repository: FindByPath: %w", err)
	}

	node := &VFSNode{}
	var parentID, blobID, checksum *string
	err = q.QueryRow(ctx, querySelectNodes+` WHERE n.absolute_path = $1`, normalized).Scan(
		&node.ID, &parentID, &node.Name, &node.AbsolutePath, &node.PathTree,
		&node.Kind, &node.ContentText, &blobID,
		&node.SizeBytes, &node.MIMEType, &checksum,
		&node.CreatedAt, &node.UpdatedAt,
	)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("repository: FindByPath %q: %w", normalized, err)
	}
	node.ParentID = parentID
	node.BlobID = blobID
	if checksum != nil {
		node.Checksum = *checksum
	}
	return node, nil
}

func findNodeByPathForUpdate(ctx context.Context, q querier, absolutePath string) (*VFSNode, error) {
	return findNodeByPathWithLock(ctx, q, "FindByPathForUpdate", absolutePath, "FOR UPDATE OF n")
}

func findNodeByPathForShare(ctx context.Context, q querier, absolutePath string) (*VFSNode, error) {
	return findNodeByPathWithLock(ctx, q, "FindByPathForShare", absolutePath, "FOR SHARE OF n")
}

func findNodeByPathWithLock(ctx context.Context, q querier, caller, absolutePath, lockClause string) (*VFSNode, error) {
	normalized, err := path.Validate(absolutePath)
	if err != nil {
		return nil, fmt.Errorf("repository: %s: %w", caller, err)
	}
	node := &VFSNode{}
	var parentID, blobID, checksum *string
	err = q.QueryRow(ctx, `
		SELECT n.id, n.parent_id::text, n.name, n.absolute_path, n.path_tree::text,
		       n.node_kind, n.content_text, n.blob_id::text,
		       n.size_bytes, n.mime_type, n.checksum_sha256::text,
		       n.created_at, n.updated_at
		FROM vfs_nodes n
		WHERE n.absolute_path = $1
		  AND NOT EXISTS (
			SELECT 1 FROM vfs_managed_scopes managed
			WHERE n.absolute_path = managed.root_path
			   OR starts_with(n.absolute_path, managed.root_path || '/')
		  )
		`+lockClause, normalized).Scan(
		&node.ID, &parentID, &node.Name, &node.AbsolutePath, &node.PathTree,
		&node.Kind, &node.ContentText, &blobID,
		&node.SizeBytes, &node.MIMEType, &checksum,
		&node.CreatedAt, &node.UpdatedAt,
	)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		if isManagedDenied(err) {
			return nil, ErrManagedDenied
		}
		return nil, fmt.Errorf("repository: %s %q: %w", caller, normalized, err)
	}
	node.ParentID = parentID
	node.BlobID = blobID
	if checksum != nil {
		node.Checksum = *checksum
	}
	return node, nil
}

func scanNodes(rows pgx.Rows) ([]*VFSNode, error) {
	var nodes []*VFSNode
	for rows.Next() {
		n := &VFSNode{}
		var parentID, blobID, checksum *string
		if err := rows.Scan(
			&n.ID, &parentID, &n.Name, &n.AbsolutePath, &n.PathTree,
			&n.Kind, &n.ContentText, &blobID,
			&n.SizeBytes, &n.MIMEType, &checksum,
			&n.CreatedAt, &n.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("repository: scan node: %w", err)
		}
		n.ParentID = parentID
		n.BlobID = blobID
		if checksum != nil {
			n.Checksum = *checksum
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("repository: rows iteration: %w", err)
	}
	return nodes, nil
}

func strToUUID(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}
func encChecksum(s string) any {
	if s == "" {
		return nil
	}
	return []byte(s)
}
func isNoRows(err error) bool {
	return err != nil && err.Error() == "no rows in result set"
}
func (r *postgresRepo) withTx(ctx context.Context, fn func(context.Context, querier) error) error {
	if r.p == nil {
		return fn(ctx, r.q)
	}
	tx, err := r.p.Begin(ctx)
	if err != nil {
		return fmt.Errorf("repository: begin tx: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func lockPath(ctx context.Context, q querier, normalizedPath string) error {
	h := fnv.New64a()
	h.Write([]byte(normalizedPath))
	v := h.Sum64()
	_, err := q.Exec(ctx, "SELECT pg_advisory_xact_lock($1, $2)", int32(v>>32), int32(v&0xFFFFFFFF))
	if err != nil {
		return fmt.Errorf("repository: lock %q: %w", normalizedPath, err)
	}
	return nil
}

func sortPaths(paths ...string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || p == "/" || seen[p] {
			continue
		}
		seen[p] = true
		result = append(result, p)
	}
	sort.Strings(result)
	return result
}

func validateMoveInput(srcPath, dstPath string) (string, string, error) {
	normalizedSrc, err := path.Validate(srcPath)
	if err != nil {
		return "", "", fmt.Errorf("repository: MoveSubtree: invalid src: %w", err)
	}
	normalizedDst, err := path.Validate(dstPath)
	if err != nil {
		return "", "", fmt.Errorf("repository: MoveSubtree: invalid dst: %w", err)
	}

	if normalizedSrc == "/" {
		return "", "", fmt.Errorf("repository: MoveSubtree: cannot move root")
	}
	if normalizedSrc == normalizedDst {
		return "", "", fmt.Errorf("repository: MoveSubtree: source and destination are the same")
	}
	if strings.HasPrefix(normalizedDst, normalizedSrc+"/") {
		return "", "", fmt.Errorf("repository: MoveSubtree: destination %q is inside source subtree", normalizedDst)
	}
	return normalizedSrc, normalizedDst, nil
}

func deleteSubtree(ctx context.Context, q querier, normalizedPath string) error {
	ptree, err := path.ToLTREE(normalizedPath)
	if err != nil {
		return fmt.Errorf("repository: Delete: %w", err)
	}

	tag, err := q.Exec(ctx, `DELETE FROM vfs_nodes WHERE path_tree <@ $1`, ptree)
	if err != nil {
		return fmt.Errorf("repository: Delete subtree %q: %w", normalizedPath, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repository: Delete: %q not found", normalizedPath)
	}
	return nil
}

func lockSubtreeRows(ctx context.Context, q querier, srcLTREE string) ([]string, error) {
	var ids []string
	err := q.QueryRow(ctx, `
		SELECT array_agg(id::text)
		FROM (
			SELECT id
			FROM vfs_nodes
			WHERE path_tree <@ $1
			  AND (node_kind = 'directory' OR path_tree = $1)
			ORDER BY absolute_path
			FOR UPDATE
		) AS fenced
	`, srcLTREE).Scan(&ids)
	if err != nil {
		return nil, fmt.Errorf("repository: MoveSubtree: lock source subtree: %w", err)
	}
	return ids, nil
}

func moveSubtreeCore(ctx context.Context, q querier, normalizedSrc, normalizedDst, dstParent string) error {
	existing, err := findNodeByPath(ctx, q, normalizedDst)
	if err != nil {
		return fmt.Errorf("repository: MoveSubtree: check destination: %w", err)
	}
	if existing != nil {
		return fmt.Errorf("repository: MoveSubtree: destination %q already exists", normalizedDst)
	}

	srcNode, err := findNodeByPath(ctx, q, normalizedSrc)
	if err != nil {
		return fmt.Errorf("repository: MoveSubtree: check source: %w", err)
	}
	if srcNode == nil {
		return fmt.Errorf("repository: MoveSubtree: source %q not found", normalizedSrc)
	}

	if dstParent != "/" {
		// An ancestor move can change this path without taking its advisory lock.
		dp, err := findNodeByPathForShare(ctx, q, dstParent)
		if err != nil {
			return fmt.Errorf("repository: MoveSubtree: parent lookup %q: %w", dstParent, err)
		}
		if dp == nil {
			return fmt.Errorf("repository: MoveSubtree: destination parent %q not found", dstParent)
		}
		if dp.Kind != domain.KindDirectory {
			return fmt.Errorf("repository: MoveSubtree: destination parent %q is not a directory", dstParent)
		}
	}

	srcLTREE, err := path.ToLTREE(normalizedSrc)
	if err != nil {
		return fmt.Errorf("repository: MoveSubtree: %w", err)
	}
	dstLTREE, err := path.ToLTREE(normalizedDst)
	if err != nil {
		return fmt.Errorf("repository: MoveSubtree: %w", err)
	}

	newName := path.Base(normalizedDst)

	fencedIDs, err := lockSubtreeRows(ctx, q, srcLTREE)
	if err != nil {
		return err
	}

	// The UPDATE can see directories absent from the locking snapshot. Check the
	// actual moved rows so the caller rolls back if any lacked a prior fence.
	var movedRoot, movedUnfenced bool
	err = q.QueryRow(ctx, `
		WITH moved AS (
			UPDATE vfs_nodes
			SET
				path_tree = CASE
					WHEN path_tree = $2 THEN $3
					ELSE $3 || subpath(path_tree, nlevel($2))
				END,
				absolute_path = CASE
					WHEN path_tree = $2 THEN $1
					ELSE $1 || substring(absolute_path FROM char_length($4) + 1)
				END,
				name = CASE
					WHEN path_tree = $2 THEN $5
					ELSE name
				END
			WHERE path_tree <@ $2
			RETURNING id, path_tree = $3 AS is_root,
			          node_kind = 'directory' OR path_tree = $3 AS requires_fence
		)
		SELECT EXISTS (SELECT 1 FROM moved WHERE is_root),
		       EXISTS (
		           SELECT 1 FROM moved
		           WHERE requires_fence AND NOT EXISTS (
		               SELECT 1 FROM unnest($6::text[]) AS fenced(id)
		               WHERE fenced.id = moved.id::text
		           )
		       )
	`, normalizedDst, srcLTREE, dstLTREE, normalizedSrc, newName, fencedIDs).Scan(&movedRoot, &movedUnfenced)
	if err != nil {
		return fmt.Errorf("repository: MoveSubtree: %w", err)
	}
	if movedUnfenced {
		return fmt.Errorf("repository: MoveSubtree: unfenced source subtree row")
	}
	if !movedRoot {
		return fmt.Errorf("repository: MoveSubtree: source root not moved")
	}

	_, err = q.Exec(ctx, `
		UPDATE vfs_nodes n
		SET parent_id = (SELECT id FROM vfs_nodes WHERE absolute_path = $2)
		WHERE n.path_tree = $1
	`, dstLTREE, dstParent)
	if err != nil {
		return fmt.Errorf("repository: MoveSubtree: update parent: %w", err)
	}

	return nil
}
