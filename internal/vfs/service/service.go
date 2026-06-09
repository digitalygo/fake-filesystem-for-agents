// Package service provides the virtual filesystem command orchestration.
// Plan 1 bootstrap: Service struct only — real command dispatch in later plans.
package service

import (
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

// Service orchestrates virtual filesystem commands.
type Service struct {
	repo repository.Repository
	blob blob.Store
}

// New creates a Service backed by the given repository and blob store.
func New(repo repository.Repository, blob blob.Store) *Service {
	return &Service{
		repo: repo,
		blob: blob,
	}
}
