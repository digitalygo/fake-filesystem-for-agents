//go:build feature

package feature

import (
	"context"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

func TestPathNormalizationCreateAndLookup(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	node := &repository.VFSNode{
		AbsolutePath: "//normalized-file///",
		Kind:         domain.KindFile,
		ContentText:  "normalized path content",
	}
	if err := repo.Create(ctx, node); err != nil {
		t.Fatalf("Create with repeated slashes and trailing slash: %v", err)
	}

	t.Run("lookup with canonical path", func(t *testing.T) {
		found, err := repo.FindByPath(ctx, "/normalized-file")
		if err != nil {
			t.Fatalf("FindByPath canonical: %v", err)
		}
		if found == nil {
			t.Fatal("FindByPath returned nil for canonical path")
		}
		if found.AbsolutePath != "/normalized-file" {
			t.Errorf("AbsolutePath = %q, want /normalized-file", found.AbsolutePath)
		}
		if found.ContentText != "normalized path content" {
			t.Errorf("ContentText = %q, want 'normalized path content'", found.ContentText)
		}
	})

	t.Run("lookup with original messy path also finds canonical node", func(t *testing.T) {
		found, err := repo.FindByPath(ctx, "//normalized-file///")
		if err != nil {
			t.Fatalf("FindByPath messy: %v", err)
		}
		if found == nil {
			t.Fatal("FindByPath should normalize input and find the node")
		}
		if found.AbsolutePath != "/normalized-file" {
			t.Errorf("AbsolutePath = %q, want /normalized-file", found.AbsolutePath)
		}
	})

	t.Run("second create with canonical same path fails conflict", func(t *testing.T) {
		dup := &repository.VFSNode{
			AbsolutePath: "/normalized-file",
			Kind:         domain.KindFile,
		}
		err := repo.Create(ctx, dup)
		if err == nil {
			t.Error("Create duplicate via canonical path must fail with conflict")
		}
	})
}

func TestPathNormalizationDirectoryTrailingSlash(t *testing.T) {
	repo := newRepo(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := &repository.VFSNode{
		AbsolutePath: "/trailing-slash-dir/",
		Kind:         domain.KindDirectory,
	}
	if err := repo.Create(ctx, dir); err != nil {
		t.Fatalf("Create dir with trailing slash: %v", err)
	}
	if dir.AbsolutePath != "/trailing-slash-dir" {
		t.Errorf("AbsolutePath = %q, want /trailing-slash-dir", dir.AbsolutePath)
	}

	child := &repository.VFSNode{
		AbsolutePath: "/trailing-slash-dir/child.txt",
		Kind:         domain.KindFile,
		ContentText:  "child",
	}
	if err := repo.Create(ctx, child); err != nil {
		t.Fatalf("Create child: %v", err)
	}

	children, err := repo.ListChildren(ctx, "/trailing-slash-dir")
	if err != nil {
		t.Fatalf("ListChildren: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("ListChildren len = %d, want 1", len(children))
	}
	if children[0].AbsolutePath != "/trailing-slash-dir/child.txt" {
		t.Errorf("child path = %q", children[0].AbsolutePath)
	}
}
