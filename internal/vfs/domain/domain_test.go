package domain_test

import (
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
)

func TestNodeKind_IsValid_File(t *testing.T) {
	t.Parallel()
	if !domain.KindFile.IsValid() {
		t.Error("KindFile should be valid")
	}
}

func TestNodeKind_IsValid_Directory(t *testing.T) {
	t.Parallel()
	if !domain.KindDirectory.IsValid() {
		t.Error("KindDirectory should be valid")
	}
}

func TestNodeKind_IsValid_Invalid(t *testing.T) {
	t.Parallel()
	if domain.NodeKind("symlink").IsValid() {
		t.Error("unknown kind should not be valid")
	}
}
