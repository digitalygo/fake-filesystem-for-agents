package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

const (
	MutationCreated = "created"
	MutationUpdated = "updated"
	MutationDeleted = "deleted"
)

type Mutation struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	FileID string `json:"file_id"`
}

func FileIDForNode(nodeID string) string {
	sum := sha256.Sum256(append([]byte("fake-filesystem-for-agents/file-id/v1\x00"), nodeID...))
	return hex.EncodeToString(sum[:])
}

func (s *Service) RmFile(ctx context.Context, p string) (CommandResult, error) {
	if err := s.checkLegacy(ctx, true, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("rm_file: %v", err), nil
	}
	if path.IsRoot(normalized) {
		return errResult("rm_file: cannot remove root directory"), nil
	}
	deleted, err := s.repo.DeleteFile(ctx, normalized)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrFileNotFound):
			return errResult("rm_file: cannot remove '%s': No such file or directory", normalized), nil
		case errors.Is(err, repository.ErrIsDirectory):
			return errResult("rm_file: cannot remove '%s': Is a directory", normalized), nil
		case errors.Is(err, repository.ErrManagedDenied):
			return errResult("managed namespace access denied"), nil
		default:
			return CommandResult{}, fmt.Errorf("rm_file: %w", err)
		}
	}
	if deleted == nil || deleted.ID == "" || deleted.AbsolutePath != normalized {
		return CommandResult{}, fmt.Errorf("rm_file: deleted file identity or path mismatch")
	}
	return CommandResult{Response: "", Mutation: &Mutation{Kind: MutationDeleted, Path: deleted.AbsolutePath, FileID: FileIDForNode(deleted.ID)}}, nil
}
