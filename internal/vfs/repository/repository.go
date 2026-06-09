// Package repository defines the persistence contracts for virtual filesystem nodes.
// Plan 1 bootstrap: interface and basic struct — real PostgreSQL implementation in later plans.
package repository

import (
	"context"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
)

// VFSNode is a row in the virtual filesystem nodes table.
type VFSNode struct {
	ID           int64
	AbsolutePath string
	PathTree     string
	Kind         domain.NodeKind
	ContentText  string
	BlobID       *int64
	SizeBytes    int64
	MIMEType     string
	Checksum     string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Repository defines the persistence contract for VFS node storage.
type Repository interface {
	// Create inserts a new node.
	Create(ctx context.Context, node *VFSNode) error

	// FindByPath looks up a node by its absolute path.
	FindByPath(ctx context.Context, absolutePath string) (*VFSNode, error)

	// ListChildren returns direct children of a directory node.
	ListChildren(ctx context.Context, parentPath string) ([]*VFSNode, error)

	// Delete removes a node and all its descendants.
	Delete(ctx context.Context, absolutePath string) error

	// Ping verifies the database is reachable.
	Ping(ctx context.Context) error
}
