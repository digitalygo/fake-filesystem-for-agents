package managed

import (
	"fmt"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
	"github.com/digitalygo/fake-filesystem-for-agents/migrations"
)

func TestLegacyCannotReadMutateOrExfiltrateManagedContent(t *testing.T) {
	s, scope, p := setup(t)
	r := create(t, s, scope, p, "inbox/secret.md", "raw", "secret needle", "create")
	repo := repository.NewPostgres(s.pool)
	blobs := newLegacyArchiveBlob(t)
	svc := service.New(repo, blobs)
	stagingToken := stageLegacyArchive(t, svc)
	unrelatedToken := stageLegacyArchive(t, svc)
	full := scope.root() + "/inbox/secret.md"
	node, err := repo.FindByPath(ctx, full)
	if err != nil || node != nil {
		t.Fatal("legacy lookup leaked", node, err)
	}
	nodes, err := repo.ListDescendants(ctx, "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if strings.HasPrefix(n.AbsolutePath, scope.root()) {
			t.Fatal("legacy list leaked", n.AbsolutePath)
		}
	}
	limited, truncated, err := repo.ListDescendantsBounded(ctx, "/", 10000)
	if err != nil || truncated || len(limited) != len(nodes) {
		t.Fatal(limited, truncated, err)
	}
	for name, fn := range map[string]func() (service.CommandResult, error){
		"write":    func() (service.CommandResult, error) { return svc.WriteFile(ctx, full, "bad", "", true) },
		"edit":     func() (service.CommandResult, error) { return svc.EditFile(ctx, full, "append", "", "bad") },
		"touch":    func() (service.CommandResult, error) { return svc.Touch(ctx, full) },
		"rm":       func() (service.CommandResult, error) { return svc.Rm(ctx, "/workspaces/"+scope.WorkspaceID, true) },
		"copy_out": func() (service.CommandResult, error) { return svc.Cp(ctx, full, "/stolen.md", false, true) },
		"copy_in":  func() (service.CommandResult, error) { return svc.Cp(ctx, "/source.md", full, false, true) },
		"move_out": func() (service.CommandResult, error) { return svc.Mv(ctx, full, "/stolen.md", true) },
		"mkdir":    func() (service.CommandResult, error) { return svc.Mkdir(ctx, scope.root()+"/new", true) },
		"convert": func() (service.CommandResult, error) {
			return svc.ConvertFile(ctx, service.ConvertFileParams{Source: full, Destination: "/stolen.pdf"})
		},
		"convert_in": func() (service.CommandResult, error) {
			return svc.ConvertFile(ctx, service.ConvertFileParams{Source: "/source.txt", Destination: scope.root() + "/inbox/converted.md"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := fn()
			if err != nil || !strings.Contains(out.Response, "managed namespace access denied") {
				t.Fatal(out, err)
			}
		})
	}
	if _, err = svc.CreateZip(ctx, "/workspaces/"+scope.WorkspaceID, "/stolen.zip"); err == nil {
		t.Fatal("archive ancestor leak")
	}
	if _, err = svc.ExtractZip(ctx, "/source.zip", scope.root()); err == nil {
		t.Fatal("extract allowed")
	}
	if _, err = svc.ExtractZipFromBlob(ctx, stagingToken, scope.root()); err == nil {
		t.Fatal("upload extract allowed")
	}
	if blobs.abortCalls != 1 || blobs.staged[stagingToken] != nil || blobs.staged[unrelatedToken] == nil {
		t.Fatal("denied upload did not clean up exactly its own staging object", blobs.abortCalls)
	}
	for _, fn := range []func() (service.CommandResult, error){func() (service.CommandResult, error) { return svc.ReadFile(ctx, full, 0, 0) }, func() (service.CommandResult, error) { return svc.Grep(ctx, "needle", "/", false, false, "", 200) }, func() (service.CommandResult, error) { return svc.Glob(ctx, "/**/*.md", 1000) }, func() (service.CommandResult, error) { return svc.GetFileMetadata(ctx, full) }} {
		out, err := fn()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Response, "secret needle") || strings.Contains(out.Response, r.Handle) {
			t.Fatal("legacy secret leak", out)
		}
	}
	if _, err = svc.GetFileBinary(ctx, full); err == nil {
		t.Fatal("binary allowed")
	}
	// Direct legacy SQL mutations, including ancestor deletes, are fenced by DB.
	for _, statement := range []string{fmt.Sprintf(`UPDATE vfs_nodes SET content_text='bad' WHERE absolute_path='%s'`, full), fmt.Sprintf(`DELETE FROM vfs_nodes WHERE absolute_path='%s'`, scope.root()), fmt.Sprintf(`DELETE FROM vfs_nodes WHERE absolute_path='/workspaces/%s'`, scope.WorkspaceID), fmt.Sprintf(`UPDATE vfs_nodes SET absolute_path='/stolen' WHERE absolute_path='%s'`, full)} {
		if _, err = s.pool.Exec(ctx, statement); err == nil {
			t.Fatal("DB guard bypass", statement)
		}
	}
	if err = repo.Create(ctx, &repository.VFSNode{AbsolutePath: scope.root() + "/inbox/new.md", Kind: domain.KindFile}); err == nil {
		t.Fatal("legacy repository create bypass")
	}
	// Non-managed paths keep their existing POSIX behavior.
	out, err := svc.WriteFile(ctx, "/ordinary.md", "ordinary", "", false)
	if err != nil || strings.Contains(out.Response, "denied") {
		t.Fatal(out, err)
	}
	found, err := repo.FindByPath(ctx, "/ordinary.md")
	if err != nil || found == nil || found.ContentText != "ordinary" {
		t.Fatal(found, err)
	}
}
func TestRegistrationRejectsLegacyContentAndDowngradeFailsClosed(t *testing.T) {
	s, _, _ := setup(t)
	legacy := Scope{Namespace: "envai", WorkspaceID: "wsp_legacy"}
	repo := repository.NewPostgres(s.pool)
	svc := service.New(repo, nil)
	if _, err := svc.Mkdir(ctx, legacy.root(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteFile(ctx, legacy.root()+"/old.md", "legacy", "", false); err != nil {
		t.Fatal(err)
	}
	_, err := s.Register(ctx, legacy, "")
	requireCode(t, err, "already_exists")
	var content string
	if err = s.pool.QueryRow(ctx, `SELECT content_text FROM vfs_nodes WHERE absolute_path=$1`, legacy.root()+"/old.md").Scan(&content); err != nil || content != "legacy" {
		t.Fatal(content, err)
	}
	// The migration explicitly refuses to drop managed protections on rollback.
	data, readErr := migrations.FS.ReadFile("00004_managed_documents.sql")
	if readErr != nil {
		t.Fatal(readErr)
	}
	_, err = s.pool.Exec(ctx, strings.Split(string(data), "-- +goose Down")[1])
	if err == nil {
		t.Fatal("downgrade reopened namespaces")
	}
}
