package service_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

func setupMutationRepo() *fakeRepo {
	repo := newFakeRepo()
	repo.nodes["/mut"] = &repository.VFSNode{ID: "dir-mut", AbsolutePath: "/mut", Kind: domain.KindDirectory}
	return repo
}

func TestMutation_WriteCreate(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/mut/file.txt", "hello", "", false)
	if err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if result.Response != "" {
		t.Fatalf("response = %q, want empty", result.Response)
	}
	if result.Mutation == nil {
		t.Fatal("mutation missing")
	}
	if result.Mutation.Kind != "created" {
		t.Errorf("kind = %q, want created", result.Mutation.Kind)
	}
	if result.Mutation.Path != "/mut/file.txt" {
		t.Errorf("path = %q, want /mut/file.txt", result.Mutation.Path)
	}
	if result.Mutation.FileID == "" {
		t.Error("file_id empty")
	}
	node := repo.nodes["/mut/file.txt"]
	if node == nil {
		t.Fatal("node not created")
	}
	if result.Mutation.FileID == node.ID {
		t.Errorf("file_id exposes raw node ID %q", node.ID)
	}
}

func TestMutation_WriteUpdateSameIdentity(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	first, err := svc.WriteFile(context.Background(), "/mut/file.txt", "one", "", false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	second, err := svc.WriteFile(context.Background(), "/mut/file.txt", "two", "", true)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if second.Mutation == nil || second.Mutation.Kind != "updated" {
		t.Fatalf("update mutation = %+v, want updated", second.Mutation)
	}
	if second.Mutation.FileID != first.Mutation.FileID {
		t.Errorf("file_id changed on update: %q vs %q", second.Mutation.FileID, first.Mutation.FileID)
	}
}

func TestMutation_WriteNoClobberNoMutation(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	if _, err := svc.WriteFile(context.Background(), "/mut/file.txt", "one", "", false); err != nil {
		t.Fatalf("create: %v", err)
	}
	result, err := svc.WriteFile(context.Background(), "/mut/file.txt", "two", "", false)
	if err != nil {
		t.Fatalf("no-clobber: %v", err)
	}
	if result.Mutation != nil {
		t.Errorf("no-clobber mutation = %+v, want none", result.Mutation)
	}
	if !strings.Contains(result.Response, "File exists") {
		t.Errorf("response = %q, want File exists", result.Response)
	}
	if repo.nodes["/mut/file.txt"].ContentText != "one" {
		t.Errorf("content changed on no-clobber: %q", repo.nodes["/mut/file.txt"].ContentText)
	}
}

func TestMutation_WriteDirectoryAndMissingParentNoMutation(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/mut", "x", "", true)
	if err != nil {
		t.Fatalf("write dir: %v", err)
	}
	if result.Mutation != nil {
		t.Errorf("write dir mutation = %+v", result.Mutation)
	}
	if !strings.Contains(result.Response, "Is a directory") {
		t.Errorf("response = %q, want Is a directory", result.Response)
	}

	result, err = svc.WriteFile(context.Background(), "/missing/file.txt", "x", "", false)
	if err != nil {
		t.Fatalf("write missing parent: %v", err)
	}
	if result.Mutation != nil {
		t.Errorf("write missing parent mutation = %+v", result.Mutation)
	}
}

func TestMutation_WriteBinaryAndCombined(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())
	enc := base64.StdEncoding.EncodeToString([]byte("bin"))

	result, err := svc.WriteFile(context.Background(), "/mut/blob.bin", "", enc, false)
	if err != nil {
		t.Fatalf("binary create: %v", err)
	}
	if result.Mutation == nil || result.Mutation.Kind != "created" {
		t.Fatalf("binary mutation = %+v, want created", result.Mutation)
	}
	node := repo.nodes["/mut/blob.bin"]
	if node.BlobID == nil {
		t.Fatal("binary create missing blob ID")
	}

	result, err = svc.WriteFile(context.Background(), "/mut/blob.bin", "text-part", enc, true)
	if err != nil {
		t.Fatalf("combined overwrite: %v", err)
	}
	if result.Mutation == nil || result.Mutation.Kind != "updated" {
		t.Fatalf("combined mutation = %+v, want updated", result.Mutation)
	}
	node = repo.nodes["/mut/blob.bin"]
	if node.ContentText != "text-part" {
		t.Errorf("combined text = %q, want text-part", node.ContentText)
	}
	if node.BlobID == nil {
		t.Error("combined overwrite lost blob ID")
	}
}

func TestMutation_WriteCommitErrorNoMutation(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	failRepo := &commitErrRepo{fakeRepo: repo}
	svc := service.New(failRepo, newFakeBlob())

	_, err := svc.WriteFile(context.Background(), "/mut/file.txt", "hello", "", false)
	if err == nil {
		t.Fatal("expected commit error")
	}
}

func TestMutation_RmFileDeleted(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	created, err := svc.WriteFile(context.Background(), "/mut/file.txt", "hello", "", false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	result, err := svc.RmFile(context.Background(), "/mut//file.txt/")
	if err != nil {
		t.Fatalf("RmFile: %v", err)
	}
	if result.Mutation == nil || result.Mutation.Kind != "deleted" {
		t.Fatalf("rm_file mutation = %+v, want deleted", result.Mutation)
	}
	if result.Mutation.Path != "/mut/file.txt" {
		t.Errorf("path = %q", result.Mutation.Path)
	}
	if result.Mutation.FileID != created.Mutation.FileID {
		t.Errorf("deleted file_id %q vs created %q", result.Mutation.FileID, created.Mutation.FileID)
	}
	if _, ok := repo.nodes["/mut/file.txt"]; ok {
		t.Error("file still present after rm_file")
	}
}

type mismatchedDeleteRepo struct{ *fakeRepo }

func (*mismatchedDeleteRepo) DeleteFile(context.Context, string) (*repository.VFSNode, error) {
	return &repository.VFSNode{ID: "deleted-id", AbsolutePath: "/outside/file.txt"}, nil
}

func TestMutation_RmFileMismatchedReturnedPathFailsClosed(t *testing.T) {
	t.Parallel()
	svc := service.New(&mismatchedDeleteRepo{setupMutationRepo()}, newFakeBlob())
	result, err := svc.RmFile(context.Background(), "/mut/file.txt")
	if err == nil || result.Mutation != nil {
		t.Fatalf("mismatched delete returned mutation %+v, error %v; want error with no mutation", result.Mutation, err)
	}
}

func TestMutation_RmFileRecreateNewIdentity(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	created, err := svc.WriteFile(context.Background(), "/mut/file.txt", "one", "", false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.RmFile(context.Background(), "/mut/file.txt"); err != nil {
		t.Fatalf("rm_file: %v", err)
	}
	recreated, err := svc.WriteFile(context.Background(), "/mut/file.txt", "two", "", false)
	if err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if recreated.Mutation == nil || recreated.Mutation.Kind != "created" {
		t.Fatalf("recreate mutation = %+v, want created", recreated.Mutation)
	}
	if recreated.Mutation.FileID == created.Mutation.FileID {
		t.Error("recreate reused deleted file_id")
	}
}

func TestMutation_RmFileMissingDirectoryRoot(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	repo.nodes["/mut/empty"] = &repository.VFSNode{ID: "dir-empty", AbsolutePath: "/mut/empty", Kind: domain.KindDirectory}
	repo.nodes["/mut/full"] = &repository.VFSNode{ID: "dir-full", AbsolutePath: "/mut/full", Kind: domain.KindDirectory}
	repo.nodes["/mut/full/x.txt"] = &repository.VFSNode{ID: "file-x", AbsolutePath: "/mut/full/x.txt", Kind: domain.KindFile}
	svc := service.New(repo, newFakeBlob())

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/mut/missing.txt", "No such file"},
		{"/mut/empty", "Is a directory"},
		{"/mut/full", "Is a directory"},
		{"/", "root"},
	} {
		result, err := svc.RmFile(context.Background(), tc.path)
		if err != nil {
			t.Fatalf("RmFile %s: %v", tc.path, err)
		}
		if result.Mutation != nil {
			t.Errorf("RmFile %s mutation = %+v, want none", tc.path, result.Mutation)
		}
		if !strings.Contains(result.Response, tc.want) {
			t.Errorf("RmFile %s response = %q, want %q", tc.path, result.Response, tc.want)
		}
	}
	if _, ok := repo.nodes["/mut/empty"]; !ok {
		t.Error("empty dir removed by rm_file")
	}
	if _, ok := repo.nodes["/mut/full/x.txt"]; !ok {
		t.Error("non-empty dir contents removed by rm_file")
	}
}

func TestMutation_RmFileManagedDenied(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(&deniedMutationRepo{fakeRepo: repo}, newFakeBlob())

	result, err := svc.WriteFile(context.Background(), "/mut/file.txt", "hello", "", false)
	if err != nil {
		t.Fatalf("managed write: %v", err)
	}
	if result.Mutation != nil {
		t.Errorf("managed write mutation = %+v", result.Mutation)
	}
	if !strings.Contains(result.Response, "managed") {
		t.Errorf("managed write response = %q", result.Response)
	}

	result, err = svc.RmFile(context.Background(), "/mut/file.txt")
	if err != nil {
		t.Fatalf("managed rm_file: %v", err)
	}
	if result.Mutation != nil {
		t.Errorf("managed rm_file mutation = %+v", result.Mutation)
	}
	if !strings.Contains(result.Response, "managed") {
		t.Errorf("managed rm_file response = %q", result.Response)
	}
}

type deniedMutationRepo struct {
	*fakeRepo
}

func (r *deniedMutationRepo) CheckLegacyAccess(_ context.Context, _ bool, _ ...string) error {
	return errors.New("managed namespace requires structured access")
}

func TestMutation_AncestorMoveNoStaleID(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	created, err := svc.WriteFile(context.Background(), "/mut/file.txt", "one", "", false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := repo.MoveSubtree(context.Background(), "/mut", "/moved"); err != nil {
		t.Fatalf("move ancestor: %v", err)
	}
	result, err := svc.WriteFile(context.Background(), "/mut/file.txt", "stale", "", true)
	if err != nil {
		t.Fatalf("write at moved-away path: %v", err)
	}
	if result.Mutation != nil {
		t.Errorf("stale write mutation = %+v, want none", result.Mutation)
	}
	moved := repo.nodes["/moved/file.txt"]
	if moved == nil {
		t.Fatal("moved file missing")
	}
	if moved.ContentText != "one" {
		t.Errorf("moved file content = %q, want one (stale write leaked)", moved.ContentText)
	}

	updated, err := svc.WriteFile(context.Background(), "/moved/file.txt", "two", "", true)
	if err != nil {
		t.Fatalf("write at moved path: %v", err)
	}
	if updated.Mutation == nil || updated.Mutation.FileID != created.Mutation.FileID {
		t.Errorf("moved file identity lost: %+v vs %q", updated.Mutation, created.Mutation.FileID)
	}
}

func TestMutation_FileIDDeterministic(t *testing.T) {
	t.Parallel()
	if a, b := service.FileIDForNode("00000000-0000-4000-8000-000000000001"), service.FileIDForNode("00000000-0000-4000-8000-000000000001"); a != b {
		t.Errorf("file_id not deterministic: %q vs %q", a, b)
	}
	if got := service.FileIDForNode("00000000-0000-4000-8000-000000000001"); got == "00000000-0000-4000-8000-000000000001" {
		t.Error("file_id equals raw node ID")
	}
}

type trackingBlob struct {
	*fakeBlob
	commitCalls  int
	abortCalls   int
	deleteCalls  int
	beforeCommit func()
	onAbort      func(context.Context, string) error
}

func (b *trackingBlob) CommitTemp(ctx context.Context, tok string) (string, error) {
	b.commitCalls++
	if b.beforeCommit != nil {
		b.beforeCommit()
	}
	return b.fakeBlob.CommitTemp(ctx, tok)
}

func (b *trackingBlob) AbortTemp(ctx context.Context, tok string) error {
	b.abortCalls++
	if b.onAbort != nil {
		return b.onAbort(ctx, tok)
	}
	return b.fakeBlob.AbortTemp(ctx, tok)
}

func (b *trackingBlob) Delete(ctx context.Context, key string) error {
	b.deleteCalls++
	return b.fakeBlob.Delete(ctx, key)
}

func TestMutation_WriteBinaryPrecheckAbortsTempNeverDeletesFinal(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	blobs := &trackingBlob{fakeBlob: newFakeBlob()}
	svc := service.New(repo, blobs)
	enc := base64.StdEncoding.EncodeToString([]byte("payload"))

	if _, err := svc.WriteFile(context.Background(), "/mut/a.bin", "", enc, false); err != nil {
		t.Fatalf("seed create: %v", err)
	}
	if blobs.commitCalls != 1 || blobs.deleteCalls != 0 {
		t.Fatalf("seed counts: commit=%d delete=%d", blobs.commitCalls, blobs.deleteCalls)
	}

	// No-clobber, directory, and missing parent must abort temp and never commit or delete final key.
	for _, tc := range []struct {
		path      string
		overwrite bool
	}{
		{"/mut/a.bin", false},
		{"/mut", true},
		{"/missing/b.bin", false},
	} {
		res, err := svc.WriteFile(context.Background(), tc.path, "", enc, tc.overwrite)
		if err != nil {
			t.Fatalf("WriteFile(%s): %v", tc.path, err)
		}
		if res.Mutation != nil {
			t.Errorf("WriteFile(%s) returned mutation %+v", tc.path, res.Mutation)
		}
	}

	if blobs.commitCalls != 1 {
		t.Errorf("commitCalls = %d, want 1 (precheck rejections must not commit)", blobs.commitCalls)
	}
	if blobs.abortCalls != 3 {
		t.Errorf("abortCalls = %d, want 3", blobs.abortCalls)
	}
	if blobs.deleteCalls != 0 {
		t.Errorf("deleteCalls = %d, want 0 (must never delete shared final key)", blobs.deleteCalls)
	}
}

type rollbackTrackingRepo struct {
	*fakeRepo
	tx *rollbackTrackingTx
}

func (r *rollbackTrackingRepo) BeginTx(context.Context) (repository.Tx, error) {
	return r.tx, nil
}

type rollbackTrackingTx struct {
	*fakeTx
	rolledBack bool
	shareErr   error
}

func (tx *rollbackTrackingTx) FindByPathForShare(ctx context.Context, p string) (*repository.VFSNode, error) {
	if tx.shareErr != nil {
		return nil, tx.shareErr
	}
	return tx.fakeTx.FindByPathForShare(ctx, p)
}

func (tx *rollbackTrackingTx) Rollback(ctx context.Context) error {
	tx.rolledBack = true
	return tx.fakeTx.Rollback(ctx)
}

func TestMutation_WriteCreateFailsWithoutCommit(t *testing.T) {
	t.Parallel()
	const dest = "/mut/file.txt"
	storageErr := errors.New("storage unavailable")
	for _, tc := range []struct {
		name, response               string
		lockErr, shareErr, createErr error
		wantErr                      error
	}{
		{name: "scope lock failure", lockErr: storageErr, wantErr: storageErr},
		{name: "parent row lock failure", shareErr: storageErr, wantErr: storageErr},
		{name: "managed parent", shareErr: repository.ErrManagedDenied, response: "managed namespace access denied"},
		{name: "managed insert", createErr: repository.ErrManagedDenied, response: "managed namespace access denied"},
		{name: "insert conflict", createErr: repository.ErrFileExists, response: "write_file: cannot create '/mut/file.txt': File exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupMutationRepo()
			repo.lockErr, repo.createErr = tc.lockErr, tc.createErr
			tx := &rollbackTrackingTx{fakeTx: &fakeTx{repo: repo}, shareErr: tc.shareErr}
			svc := service.New(&rollbackTrackingRepo{fakeRepo: repo, tx: tx}, newFakeBlob())

			res, err := svc.WriteFile(context.Background(), dest, "hello", "", false)
			if !errors.Is(err, tc.wantErr) || res.Response != tc.response || res.Mutation != nil {
				t.Fatalf("WriteFile returned %+v, %v; want response %q, error %v and no mutation", res, err, tc.response, tc.wantErr)
			}
			if !tx.rolledBack || tx.committed || repo.nodes[dest] != nil {
				t.Fatal("failed create must roll back without committing or creating a node")
			}
		})
	}
}

func TestMutation_WriteBinaryTempCleanupFailureAbortsAfterRollback(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repo := setupMutationRepo()
	tx := &rollbackTrackingTx{fakeTx: &fakeTx{repo: repo}}
	cleanupErr := errors.New("commit temp: cleanup failed")
	blobs := &trackingBlob{fakeBlob: newFakeBlob(), beforeCommit: cancel}
	blobs.commitTempErr = cleanupErr
	blobs.onAbort = func(ctx context.Context, token string) error {
		if !tx.rolledBack || tx.committed {
			t.Error("temp abort must run after rollback, without committing")
		}
		if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
			t.Errorf("temp abort requires a live, bounded context, got err=%v with deadline=%t", ctx.Err(), ok)
		}
		if want := "tmp/aaaa/0001"; token != want {
			t.Errorf("aborted %q, want this write's temp token %q", token, want)
		}
		return errors.New("best-effort abort also failed")
	}
	svc := service.New(&rollbackTrackingRepo{fakeRepo: repo, tx: tx}, blobs)
	enc := base64.StdEncoding.EncodeToString([]byte("payload"))

	res, err := svc.WriteFile(ctx, "/mut/fail.bin", "", enc, false)
	if !errors.Is(err, cleanupErr) || res.Mutation != nil {
		t.Fatalf("WriteFile returned mutation %+v, error %v; want original cleanup error without mutation", res.Mutation, err)
	}
	if repo.nodes["/mut/fail.bin"] != nil || len(repo.blobs) != 0 {
		t.Error("WriteFile unexpectedly persisted a node or blob record")
	}
	if blobs.commitCalls != 1 || blobs.abortCalls != 1 || blobs.deleteCalls != 0 {
		t.Errorf("commit=%d abort=%d delete=%d; want 1, 1, 0", blobs.commitCalls, blobs.abortCalls, blobs.deleteCalls)
	}
}

func TestMutation_WriteFile_BoundedLockCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path  string
		setup func(*fakeRepo)
	}{
		{path: "/mut/file.txt", setup: func(r *fakeRepo) {}},
		{path: "/a/b/c/d/file.txt", setup: func(r *fakeRepo) {
			r.nodes["/a"] = &repository.VFSNode{ID: "dir-a", AbsolutePath: "/a", Kind: domain.KindDirectory}
			r.nodes["/a/b"] = &repository.VFSNode{ID: "dir-ab", AbsolutePath: "/a/b", Kind: domain.KindDirectory}
			r.nodes["/a/b/c"] = &repository.VFSNode{ID: "dir-abc", AbsolutePath: "/a/b/c", Kind: domain.KindDirectory}
			r.nodes["/a/b/c/d"] = &repository.VFSNode{ID: "dir-abcd", AbsolutePath: "/a/b/c/d", Kind: domain.KindDirectory}
		}},
	} {
		repo := setupMutationRepo()
		tc.setup(repo)
		svc := service.New(repo, newFakeBlob())
		result, err := svc.WriteFile(context.Background(), tc.path, "hello", "", false)
		if err != nil {
			t.Fatalf("WriteFile(%s): %v", tc.path, err)
		}
		if result.Mutation == nil || result.Mutation.Kind != "created" {
			t.Fatalf("WriteFile(%s) mutation = %+v, want created", tc.path, result.Mutation)
		}
		if len(repo.lockCalls) != 1 || repo.lockCalls[0] != tc.path {
			t.Errorf("WriteFile(%s) lockCalls = %v, want exactly [%s]", tc.path, repo.lockCalls, tc.path)
		}
	}
}

func TestMutation_WriteBinaryCommitFailureNeverDeletesFinalOrPool(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	failRepo := &commitErrRepo{fakeRepo: repo}
	blobs := &trackingBlob{fakeBlob: newFakeBlob()}
	svc := service.New(failRepo, blobs)
	enc := base64.StdEncoding.EncodeToString([]byte("payload"))

	_, err := svc.WriteFile(context.Background(), "/mut/fail.bin", "", enc, false)
	if err == nil {
		t.Fatal("expected commit error")
	}
	if blobs.deleteCalls != 0 {
		t.Errorf("deleteCalls = %d, want 0 (must not delete shared final key on commit failure)", blobs.deleteCalls)
	}
}

func TestMutation_WriteLockingCreateVsOverwrite(t *testing.T) {
	t.Parallel()
	repo := setupMutationRepo()
	svc := service.New(repo, newFakeBlob())

	// Create must acquire FOR SHARE on immediate parent, pass authoritative parent ID,
	// and never take FOR UPDATE on the parent.
	res, err := svc.WriteFile(context.Background(), "/mut/file.txt", "one", "", false)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if res.Mutation == nil || res.Mutation.Kind != "created" {
		t.Fatalf("create mutation = %+v", res.Mutation)
	}
	if len(repo.forShareCalls) != 1 || repo.forShareCalls[0] != "/mut" {
		t.Errorf("create forShareCalls = %v, want [/mut]", repo.forShareCalls)
	}
	if len(repo.forUpdateCalls) != 1 || repo.forUpdateCalls[0] != "/mut/file.txt" {
		t.Errorf("create forUpdateCalls = %v, want [/mut/file.txt]", repo.forUpdateCalls)
	}
	if repo.createdParentID == nil || *repo.createdParentID != "dir-mut" {
		t.Errorf("createdParentID = %v, want dir-mut", repo.createdParentID)
	}

	// Overwrite must not acquire any parent row lock (neither FOR SHARE nor FOR UPDATE).
	repo.lockCalls = nil
	repo.forShareCalls = nil
	repo.forUpdateCalls = nil
	res, err = svc.WriteFile(context.Background(), "/mut/file.txt", "two", "", true)
	if err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if res.Mutation == nil || res.Mutation.Kind != "updated" {
		t.Fatalf("overwrite mutation = %+v", res.Mutation)
	}
	if len(repo.lockCalls) != 1 || repo.lockCalls[0] != "/mut/file.txt" {
		t.Errorf("overwrite lockCalls = %v, want [/mut/file.txt]", repo.lockCalls)
	}
	if len(repo.forShareCalls) != 0 {
		t.Errorf("overwrite forShareCalls = %v, want empty", repo.forShareCalls)
	}
	if len(repo.forUpdateCalls) != 1 || repo.forUpdateCalls[0] != "/mut/file.txt" {
		t.Errorf("overwrite forUpdateCalls = %v, want [/mut/file.txt]", repo.forUpdateCalls)
	}
}
