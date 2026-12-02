package repository

import (
	"context"
	"fmt"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/jackc/pgx/v5"
)

type postgresTx struct {
	tx pgx.Tx
	q  querier
}

func (t *postgresTx) Ping(ctx context.Context) error {
	_, err := t.tx.Exec(ctx, "SELECT 1")
	return err
}

func (t *postgresTx) Root(ctx context.Context) (*VFSNode, error) {
	return findNodeByPath(ctx, t.q, "/")
}
func (t *postgresTx) Create(ctx context.Context, node *VFSNode) error {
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

	return createLocked(ctx, t.q, node, normalized)
}
func (t *postgresTx) FindByPath(ctx context.Context, p string) (*VFSNode, error) {
	return findNodeByPath(ctx, t.q, p)
}
func (t *postgresTx) FindByPathForUpdate(ctx context.Context, p string) (*VFSNode, error) {
	return findNodeByPathForUpdate(ctx, t.q, p)
}
func (t *postgresTx) FindByPathForShare(ctx context.Context, p string) (*VFSNode, error) {
	return findNodeByPathForShare(ctx, t.q, p)
}
func (t *postgresTx) CreateBounded(ctx context.Context, node *VFSNode) error {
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
	return createBoundedLocked(ctx, t.q, node, normalized)
}
func (t *postgresTx) Update(ctx context.Context, node *VFSNode) error {
	r := &postgresRepo{q: t.q}
	return r.Update(ctx, node)
}
func (t *postgresTx) UpdateFileAtPath(ctx context.Context, node *VFSNode, expectedPath string) error {
	r := &postgresRepo{q: t.q}
	return r.UpdateFileAtPath(ctx, node, expectedPath)
}
func (t *postgresTx) DeleteFile(ctx context.Context, p string) (*VFSNode, error) {
	r := &postgresRepo{q: t.q}
	return r.DeleteFile(ctx, p)
}
func (t *postgresTx) Delete(ctx context.Context, p string) error {
	normalized, err := path.Validate(p)
	if err != nil {
		return fmt.Errorf("repository: Delete: %w", err)
	}
	if normalized == "/" {
		return fmt.Errorf("repository: Delete: cannot delete root")
	}
	if err := lockPath(ctx, t.q, normalized); err != nil {
		return err
	}
	return deleteSubtree(ctx, t.q, normalized)
}
func (t *postgresTx) ListChildren(ctx context.Context, p string) ([]*VFSNode, error) {
	r := &postgresRepo{q: t.q}
	return r.ListChildren(ctx, p)
}
func (t *postgresTx) ListDescendants(ctx context.Context, p string) ([]*VFSNode, error) {
	r := &postgresRepo{q: t.q}
	return r.ListDescendants(ctx, p)
}
func (t *postgresTx) ListDescendantsBounded(ctx context.Context, p string, maxNodes int) ([]*VFSNode, bool, error) {
	r := &postgresRepo{q: t.q}
	return r.ListDescendantsBounded(ctx, p, maxNodes)
}
func (t *postgresTx) HasAnyDescendant(ctx context.Context, p string) (bool, error) {
	r := &postgresRepo{q: t.q}
	return r.HasAnyDescendant(ctx, p)
}
func (t *postgresTx) CreateBlob(ctx context.Context, blob *BlobRecord) error {
	r := &postgresRepo{q: t.q}
	return r.CreateBlob(ctx, blob)
}
func (t *postgresTx) FindBlob(ctx context.Context, id string) (*BlobRecord, error) {
	r := &postgresRepo{q: t.q}
	return r.FindBlob(ctx, id)
}
func (t *postgresTx) DeleteBlob(ctx context.Context, id string) error {
	r := &postgresRepo{q: t.q}
	return r.DeleteBlob(ctx, id)
}
func (t *postgresTx) MoveSubtree(ctx context.Context, src, dst string) error {
	normalizedSrc, normalizedDst, err := validateMoveInput(src, dst)
	if err != nil {
		return err
	}

	dstParent := path.Parent(normalizedDst)
	for _, p := range sortPaths(normalizedSrc, normalizedDst, dstParent) {
		if e := lockPath(ctx, t.q, p); e != nil {
			return e
		}
	}
	return moveSubtreeCore(ctx, t.q, normalizedSrc, normalizedDst, dstParent)
}
func (t *postgresTx) LockScope(ctx context.Context, p string) error {
	normalized, err := path.Validate(p)
	if err != nil {
		return fmt.Errorf("repository: LockScope: %w", err)
	}
	return lockPath(ctx, t.q, normalized)
}
func (t *postgresTx) BeginTx(ctx context.Context) (Tx, error) {
	return nil, fmt.Errorf("repository: nested transactions not supported")
}
func (t *postgresTx) Commit(ctx context.Context) error {
	return t.tx.Commit(ctx)
}
func (t *postgresTx) Rollback(ctx context.Context) error {
	return t.tx.Rollback(ctx)
}
