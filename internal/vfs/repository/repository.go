package repository

import (
	"context"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
)

type VFSNode struct {
	ID           string
	ParentID     *string
	Name         string
	AbsolutePath string
	PathTree     string
	Kind         domain.NodeKind
	ContentText  string
	BlobID       *string
	SizeBytes    int64
	MIMEType     string
	Checksum     string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type BlobRecord struct {
	ID         string
	StorageKey string
	SizeBytes  int64
	MIMEType   string
	Checksum   string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

type Repository interface {
	Create(ctx context.Context, node *VFSNode) error
	FindByPath(ctx context.Context, absolutePath string) (*VFSNode, error)
	Update(ctx context.Context, node *VFSNode) error
	Delete(ctx context.Context, absolutePath string) error
	MoveSubtree(ctx context.Context, srcPath, dstPath string) error
	ListChildren(ctx context.Context, parentPath string) ([]*VFSNode, error)
	ListDescendants(ctx context.Context, rootPath string) ([]*VFSNode, error)
	// ListDescendantsBounded returns up to maxNodes descendants and a flag indicating
	// whether more nodes exist beyond the limit.
	ListDescendantsBounded(ctx context.Context, rootPath string, maxNodes int) ([]*VFSNode, bool, error)
	HasAnyDescendant(ctx context.Context, rootPath string) (bool, error)
	Root(ctx context.Context) (*VFSNode, error)
	CreateBlob(ctx context.Context, blob *BlobRecord) error
	FindBlob(ctx context.Context, blobID string) (*BlobRecord, error)
	DeleteBlob(ctx context.Context, blobID string) error
	LockScope(ctx context.Context, absolutePath string) error
	Ping(ctx context.Context) error
	BeginTx(ctx context.Context) (Tx, error)
}

type Tx interface {
	Repository
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}
