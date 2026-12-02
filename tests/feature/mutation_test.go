//go:build feature

package feature

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
)

type mutationBody struct {
	Response string `json:"response"`
	Mutation *struct {
		Kind   string `json:"kind"`
		Path   string `json:"path"`
		FileID string `json:"file_id"`
	} `json:"mutation,omitempty"`
}

func postRaw(t *testing.T, cmd string, body map[string]any) (int, mutationBody, []byte) {
	t.Helper()
	code, env, raw, err := postRawE(cmd, body)
	if err != nil {
		t.Fatalf("POST %s: %v", cmd, err)
	}
	return code, env, raw
}

func postRawE(cmd string, body map[string]any) (int, mutationBody, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, mutationBody{}, nil, err
	}
	resp, err := httpClient().Post(apiBaseURL()+"/v1/filesystem/commands/"+cmd, "application/json", bytes.NewReader(payload))
	if err != nil {
		return 0, mutationBody{}, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, mutationBody{}, nil, err
	}
	var env mutationBody
	if err := json.Unmarshal(raw, &env); err != nil {
		return resp.StatusCode, mutationBody{}, raw, fmt.Errorf("decode: %w (body %s)", err, raw)
	}
	return resp.StatusCode, env, raw, nil
}

func uniqueDir(t *testing.T) string {
	t.Helper()
	dir := fmt.Sprintf("/mutation-test-%d", time.Now().UnixNano())
	code, env, _ := postRaw(t, "mkdir", map[string]any{"path": dir})
	if code != http.StatusOK || env.Response != "" {
		t.Fatalf("mkdir %s: code %d response %q", dir, code, env.Response)
	}
	return dir
}

func mustMutation(t *testing.T, env mutationBody, kind, path string) string {
	t.Helper()
	if env.Mutation == nil {
		t.Fatalf("missing mutation, response %q", env.Response)
	}
	if env.Mutation.Kind != kind {
		t.Fatalf("mutation kind = %q, want %q (response %q)", env.Mutation.Kind, kind, env.Response)
	}
	if env.Mutation.Path != path {
		t.Fatalf("mutation path = %q, want %q", env.Mutation.Path, path)
	}
	if env.Mutation.FileID == "" {
		t.Fatal("mutation file_id empty")
	}
	return env.Mutation.FileID
}

func mustNoMutation(t *testing.T, env mutationBody, context string) {
	t.Helper()
	if env.Mutation != nil {
		t.Fatalf("%s: unexpected mutation %+v", context, env.Mutation)
	}
}

func TestMutation_WriteCreateUpdateIdentity(t *testing.T) {
	dir := uniqueDir(t)
	file := dir + "/file.txt"

	code, env, _ := postRaw(t, "write_file", map[string]any{"path": dir + "//file.txt", "content_text": "one"})
	if code != http.StatusOK {
		t.Fatalf("create status %d", code)
	}
	id := mustMutation(t, env, "created", file)

	code, env, _ = postRaw(t, "write_file", map[string]any{"path": file, "content_text": "two", "overwrite": true})
	if code != http.StatusOK {
		t.Fatalf("overwrite status %d", code)
	}
	if got := mustMutation(t, env, "updated", file); got != id {
		t.Errorf("file_id changed on update: %q vs %q", got, id)
	}

	code, env, _ = postRaw(t, "write_file", map[string]any{"path": file, "content_text": "three"})
	if code != http.StatusOK {
		t.Fatalf("no-clobber status %d", code)
	}
	mustNoMutation(t, env, "no-clobber")
	if !strings.Contains(env.Response, "File exists") {
		t.Errorf("no-clobber response %q, want File exists", env.Response)
	}
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "two") {
		t.Errorf("content after no-clobber = %q, want two", r.Response)
	}
}

func TestMutation_RmFileDeleteRecreate(t *testing.T) {
	dir := uniqueDir(t)
	file := dir + "/gone.txt"

	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "one"})
	id := mustMutation(t, env, "created", file)

	code, env, _ := postRaw(t, "rm_file", map[string]any{"path": file})
	if code != http.StatusOK {
		t.Fatalf("rm_file status %d", code)
	}
	if got := mustMutation(t, env, "deleted", file); got != id {
		t.Errorf("rm_file file_id = %q, want %q", got, id)
	}
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "No such file") {
		t.Errorf("read after delete = %q, want missing", r.Response)
	}

	code, env, _ = postRaw(t, "rm_file", map[string]any{"path": file})
	if code != http.StatusOK {
		t.Fatalf("rm_file missing status %d", code)
	}
	mustNoMutation(t, env, "rm_file missing")
	if env.Response == "" {
		t.Error("rm_file missing empty response")
	}

	_, env, _ = postRaw(t, "write_file", map[string]any{"path": file, "content_text": "new"})
	newID := mustMutation(t, env, "created", file)
	if newID == id {
		t.Error("recreate reused deleted file_id")
	}
}

func TestMutation_RmFileRefusesDirectoriesAndRoot(t *testing.T) {
	dir := uniqueDir(t)
	emptyDir := dir + "/empty"
	nonEmptyDir := dir + "/full"
	runCommand(t, "mkdir", map[string]any{"path": emptyDir})
	runCommand(t, "mkdir", map[string]any{"path": nonEmptyDir})
	runCommand(t, "write_file", map[string]any{"path": nonEmptyDir + "/x.txt", "content_text": "x"})

	for _, target := range []string{emptyDir, nonEmptyDir, "/"} {
		code, env, _ := postRaw(t, "rm_file", map[string]any{"path": target})
		if code != http.StatusOK {
			t.Fatalf("rm_file %s status %d", target, code)
		}
		mustNoMutation(t, env, "rm_file "+target)
		if env.Response == "" {
			t.Errorf("rm_file %s empty response", target)
		}
	}
	ls := runCommand(t, "ls", map[string]any{"path": emptyDir})
	if strings.Contains(ls.Response, "No such file") {
		t.Error("empty dir removed by rm_file")
	}
	ls = runCommand(t, "ls", map[string]any{"path": nonEmptyDir})
	if !strings.Contains(ls.Response, "x.txt") {
		t.Errorf("non-empty dir contents after rm_file = %q", ls.Response)
	}

	r := runCommand(t, "rm", map[string]any{"path": emptyDir})
	if r.Response != "" {
		t.Errorf("legacy rm empty dir response %q, want empty", r.Response)
	}
}

func TestMutation_BinaryAndCombined(t *testing.T) {
	dir := uniqueDir(t)
	file := dir + "/blob.bin"
	raw := []byte{0x00, 0x01, 0x02, 0xff, 0xfe}
	enc := base64.StdEncoding.EncodeToString(raw)

	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_binary": enc})
	id := mustMutation(t, env, "created", file)

	resp := apiGet(t, apiBaseURL()+"/v1/filesystem/binary?path="+file)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, raw) {
		t.Errorf("binary round trip status %d body %v, want %v", resp.StatusCode, body, raw)
	}

	_, env, _ = postRaw(t, "write_file", map[string]any{"path": file, "content_text": "text-part", "content_binary": enc, "overwrite": true})
	if got := mustMutation(t, env, "updated", file); got != id {
		t.Errorf("combined overwrite file_id %q vs %q", got, id)
	}
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "text-part") {
		t.Errorf("combined text part read = %q", r.Response)
	}
	resp = apiGet(t, apiBaseURL()+"/v1/filesystem/binary?path="+file)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(body, raw) {
		t.Errorf("combined binary part = %v, want %v", body, raw)
	}
}

func TestMutation_ConcurrentCreates(t *testing.T) {
	dir := uniqueDir(t)
	file := dir + "/race.txt"
	const n = 8
	type outcome struct {
		code int
		env  mutationBody
		err  error
	}
	outcomes := make(chan outcome, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			code, env, _, err := postRawE("write_file", map[string]any{"path": file, "content_text": fmt.Sprintf("v%d", i)})
			outcomes <- outcome{code, env, err}
		}(i)
	}
	wg.Wait()
	close(outcomes)
	created := 0
	for o := range outcomes {
		if o.err != nil {
			t.Fatalf("concurrent create error: %v", o.err)
		}
		if o.code != http.StatusOK {
			t.Fatalf("concurrent create status %d", o.code)
		}
		if o.env.Mutation != nil {
			if o.env.Mutation.Kind != "created" {
				t.Errorf("concurrent create kind %q", o.env.Mutation.Kind)
			}
			created++
		} else if !strings.Contains(o.env.Response, "File exists") {
			t.Errorf("losing create response %q, want File exists", o.env.Response)
		}
	}
	if created != 1 {
		t.Errorf("concurrent creates: %d created mutations, want exactly 1", created)
	}
}

func TestMutation_ConcurrentOverwrites(t *testing.T) {
	dir := uniqueDir(t)
	file := dir + "/race.txt"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "seed"})
	id := mustMutation(t, env, "created", file)
	const n = 8
	type outcome struct {
		env mutationBody
		err error
	}
	outcomes := make(chan outcome, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, env, _, err := postRawE("write_file", map[string]any{"path": file, "content_text": fmt.Sprintf("v%d", i), "overwrite": true})
			outcomes <- outcome{env, err}
		}(i)
	}
	wg.Wait()
	close(outcomes)
	for o := range outcomes {
		if o.err != nil {
			t.Fatalf("concurrent overwrite error: %v", o.err)
		}
		if got := mustMutation(t, o.env, "updated", file); got != id {
			t.Errorf("concurrent overwrite file_id %q vs %q", got, id)
		}
	}
}

func TestMutation_FileToDirectoryAndAncestorMove(t *testing.T) {
	dir := uniqueDir(t)
	file := dir + "/thing"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "one"})
	mustMutation(t, env, "created", file)

	_, env, _ = postRaw(t, "rm_file", map[string]any{"path": file})
	mustMutation(t, env, "deleted", file)
	runCommand(t, "mkdir", map[string]any{"path": file})

	code, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "two", "overwrite": true})
	if code != http.StatusOK {
		t.Fatalf("write over directory status %d", code)
	}
	mustNoMutation(t, env, "write over directory")
	if !strings.Contains(env.Response, "Is a directory") {
		t.Errorf("write over directory response %q", env.Response)
	}
	code, env, _ = postRaw(t, "rm_file", map[string]any{"path": file})
	mustNoMutation(t, env, "rm_file directory replacement")
	if !strings.Contains(env.Response, "Is a directory") {
		t.Errorf("rm_file directory replacement response %q", env.Response)
	}
	runCommand(t, "rm", map[string]any{"path": file})

	moved := fmt.Sprintf("/mutation-moved-%d", time.Now().UnixNano())
	_, env, _ = postRaw(t, "write_file", map[string]any{"path": dir + "/child.txt", "content_text": "child"})
	childID := mustMutation(t, env, "created", dir+"/child.txt")
	r := runCommand(t, "mv", map[string]any{"source": dir, "destination": moved})
	if r.Response != "" {
		t.Fatalf("mv ancestor response %q", r.Response)
	}
	_, env, _ = postRaw(t, "write_file", map[string]any{"path": moved + "/child.txt", "content_text": "child2", "overwrite": true})
	if got := mustMutation(t, env, "updated", moved+"/child.txt"); got != childID {
		t.Errorf("moved file file_id %q vs %q", got, childID)
	}
	_, env, _ = postRaw(t, "write_file", map[string]any{"path": dir + "/child.txt", "content_text": "stale"})
	mustNoMutation(t, env, "write at moved-away path")
	if !strings.Contains(env.Response, "No such file") {
		t.Errorf("write at moved-away path response %q", env.Response)
	}
}

func openTestPool(t *testing.T) *db.Pool {
	t.Helper()
	dsn := envOrDefault("POSTGRES_DSN", "postgres://vfs:vfs-dev-password@localhost:5432/vfs?sslmode=disable")
	cfg := db.DefaultConfig(dsn)
	cfg.MaxOpenConns = 2
	cfg.MaxIdleConns = 1
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := db.Connect(ctx, cfg)
	if err != nil {
		t.Fatalf("db connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestMutation_RollbackTrigger(t *testing.T) {
	pool := openTestPool(t)
	dir := uniqueDir(t)
	file := dir + "/guarded.txt"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "seed"})
	mustMutation(t, env, "created", file)

	ctx := context.Background()
	_, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION mutation_test_guard() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic mutation test failure'; END $$`)
	if err != nil {
		t.Fatalf("create guard fn: %v", err)
	}
	_, err = pool.Exec(ctx, `DROP TRIGGER IF EXISTS mutation_test_guard_trg ON vfs_nodes`)
	if err != nil {
		t.Fatalf("drop guard trg: %v", err)
	}
	_, err = pool.Exec(ctx, `CREATE TRIGGER mutation_test_guard_trg BEFORE UPDATE ON vfs_nodes FOR EACH ROW EXECUTE FUNCTION mutation_test_guard()`)
	if err != nil {
		t.Fatalf("create guard trg: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS mutation_test_guard_trg ON vfs_nodes`)
		_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS mutation_test_guard()`)
	}()

	code, env, raw := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "changed", "overwrite": true})
	if code != http.StatusInternalServerError {
		t.Errorf("trigger overwrite status %d, want 500 (body %s)", code, raw)
	}
	mustNoMutation(t, env, "trigger overwrite")
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "seed") {
		t.Errorf("content after rollback = %q, want seed", r.Response)
	}

	_, _ = pool.Exec(ctx, `DROP TRIGGER mutation_test_guard_trg ON vfs_nodes`)
	_, _ = pool.Exec(ctx, `DROP FUNCTION mutation_test_guard()`)
	_, err = pool.Exec(ctx, `CREATE OR REPLACE FUNCTION mutation_test_guard() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic mutation test failure'; END $$`)
	if err != nil {
		t.Fatalf("recreate guard fn: %v", err)
	}
	_, err = pool.Exec(ctx, `CREATE TRIGGER mutation_test_guard_trg BEFORE INSERT ON vfs_nodes FOR EACH ROW EXECUTE FUNCTION mutation_test_guard()`)
	if err != nil {
		t.Fatalf("recreate guard trg: %v", err)
	}
	newFile := dir + "/new.txt"
	code, env, raw = postRaw(t, "write_file", map[string]any{"path": newFile, "content_text": "new"})
	if code != http.StatusInternalServerError {
		t.Errorf("trigger create status %d, want 500 (body %s)", code, raw)
	}
	mustNoMutation(t, env, "trigger create")
	r = runCommand(t, "read_file", map[string]any{"path": newFile})
	if !strings.Contains(r.Response, "No such file") {
		t.Errorf("read rolled-back create = %q, want missing", r.Response)
	}
}

func TestMutation_ManagedDenied(t *testing.T) {
	pool := openTestPool(t)
	dir := uniqueDir(t)
	file := dir + "/managed.txt"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "seed"})
	mustMutation(t, env, "created", file)

	ws := fmt.Sprintf("mutws%d", time.Now().UnixNano())
	scopeKey := "testns/" + ws
	rootPath := dir
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO vfs_managed_scopes(scope_key, namespace, workspace_id, root_path) VALUES($1,$2,$3,$4)`, scopeKey, "testns", ws, rootPath)
	if err != nil {
		t.Fatalf("insert managed scope: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM vfs_managed_scopes WHERE scope_key=$1`, scopeKey)
	}()

	code, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "changed", "overwrite": true})
	if code != http.StatusOK {
		t.Fatalf("managed write status %d", code)
	}
	mustNoMutation(t, env, "managed write")
	if !strings.Contains(env.Response, "managed") {
		t.Errorf("managed write response %q, want managed denial", env.Response)
	}
	code, env, _ = postRaw(t, "rm_file", map[string]any{"path": file})
	if code != http.StatusOK {
		t.Fatalf("managed rm_file status %d", code)
	}
	mustNoMutation(t, env, "managed rm_file")
	if !strings.Contains(env.Response, "managed") {
		t.Errorf("managed rm_file response %q, want managed denial", env.Response)
	}
	var content string
	err = pool.QueryRow(ctx, `SELECT content_text FROM vfs_nodes WHERE absolute_path = $1`, file).Scan(&content)
	if err != nil {
		t.Fatalf("direct read managed file: %v", err)
	}
	if content != "seed" {
		t.Errorf("managed file content = %q, want seed unchanged", content)
	}
}

func advisoryLockKey(normalizedPath string) (int32, int32) {
	h := fnv.New64a()
	h.Write([]byte(normalizedPath))
	v := h.Sum64()
	return int32(v >> 32), int32(v & 0xFFFFFFFF)
}

func sortedLockScopes(paths ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		if p == "" || p == "/" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func ancestorPathsFor(p string) []string {
	out := []string{p}
	for cur := path.Parent(p); cur != "/"; cur = path.Parent(cur) {
		out = append(out, cur)
	}
	return out
}

func waitForBlockedByPID(t *testing.T, pool *db.Pool, blockerPID int32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		err := pool.QueryRow(context.Background(), `
			SELECT count(*)
			FROM pg_stat_activity
			WHERE state = 'active'
			  AND pid <> pg_backend_pid()
			  AND $1 = ANY(pg_blocking_pids(pid))
		`, blockerPID).Scan(&waiting)
		if err != nil {
			t.Fatalf("poll pg_blocking_pids(%d): %v", blockerPID, err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for backend blocked by pid %d", blockerPID)
}

func waitForAdvisoryLockWaiter(t *testing.T, pool *db.Pool, classID, objID int32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		err := pool.QueryRow(context.Background(), `
			SELECT count(*)
			FROM pg_locks
			WHERE locktype = 'advisory'
			  AND NOT granted
			  AND classid = $1
			  AND objid = $2
		`, uint32(classID), uint32(objID)).Scan(&waiting)
		if err != nil {
			t.Fatalf("poll pg_locks: %v", err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pg_locks advisory waiter (%d, %d)", classID, objID)
}

func TestMutation_SharedBinaryBlobIntegrity(t *testing.T) {
	pool := openTestPool(t)
	dir := uniqueDir(t)
	fileA := dir + "/shared-a.bin"
	payload := []byte("shared-binary-payload-for-s3-integrity-check")
	enc := base64.StdEncoding.EncodeToString(payload)

	_, env, _ := postRaw(t, "write_file", map[string]any{"path": fileA, "content_binary": enc})
	mustMutation(t, env, "created", fileA)

	assertFileAReadable := func(stage string) {
		t.Helper()
		resp := apiGet(t, apiBaseURL()+"/v1/filesystem/binary?path="+fileA)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Equal(body, payload) {
			t.Fatalf("%s: read fileA status=%d body=%q, want %q", stage, resp.StatusCode, body, payload)
		}
	}
	assertFileAReadable("initial")

	// 1. Blocked no-clobber write with identical bytes must not delete shared S3 object.
	code, env, _ := postRaw(t, "write_file", map[string]any{"path": fileA, "content_binary": enc, "overwrite": false})
	if code != http.StatusOK || !strings.Contains(env.Response, "File exists") {
		t.Fatalf("no-clobber: code=%d resp=%q", code, env.Response)
	}
	mustNoMutation(t, env, "no-clobber identical binary")
	assertFileAReadable("after no-clobber")

	// 2. Missing parent write with identical bytes must not delete shared S3 object.
	code, env, _ = postRaw(t, "write_file", map[string]any{"path": dir + "/no-parent/x.bin", "content_binary": enc})
	if code != http.StatusOK || !strings.Contains(env.Response, "No such file") {
		t.Fatalf("missing parent: code=%d resp=%q", code, env.Response)
	}
	mustNoMutation(t, env, "missing parent identical binary")
	assertFileAReadable("after missing parent")

	// 3. Directory target write with identical bytes must not delete shared S3 object.
	code, env, _ = postRaw(t, "write_file", map[string]any{"path": dir, "content_binary": enc, "overwrite": true})
	if code != http.StatusOK || !strings.Contains(env.Response, "Is a directory") {
		t.Fatalf("directory target: code=%d resp=%q", code, env.Response)
	}
	mustNoMutation(t, env, "directory identical binary")
	assertFileAReadable("after directory target")

	// 4. Managed denied write with identical bytes must not delete shared S3 object.
	managedDir := uniqueDir(t)
	ws := fmt.Sprintf("binws%d", time.Now().UnixNano())
	scopeKey := "testns/" + ws
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO vfs_managed_scopes(scope_key, namespace, workspace_id, root_path) VALUES($1,$2,$3,$4)`, scopeKey, "testns", ws, managedDir); err != nil {
		t.Fatalf("insert managed scope: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM vfs_managed_scopes WHERE scope_key=$1`, scopeKey)
	}()
	code, env, _ = postRaw(t, "write_file", map[string]any{"path": managedDir + "/blocked.bin", "content_binary": enc})
	if code != http.StatusOK || !strings.Contains(env.Response, "managed") {
		t.Fatalf("managed target: code=%d resp=%q", code, env.Response)
	}
	mustNoMutation(t, env, "managed identical binary")
	assertFileAReadable("after managed target")

	// 5. Concurrent no-clobber winner/loser with identical bytes must preserve winner's S3 object.
	raceFile := dir + "/race.bin"
	racePayload := []byte("concurrent-winner-loser-binary-payload")
	raceEnc := base64.StdEncoding.EncodeToString(racePayload)
	const n = 8
	type outcome struct {
		code int
		env  mutationBody
		err  error
	}
	outcomes := make(chan outcome, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, e, _, err := postRawE("write_file", map[string]any{"path": raceFile, "content_binary": raceEnc, "overwrite": false})
			outcomes <- outcome{c, e, err}
		}()
	}
	wg.Wait()
	close(outcomes)
	created := 0
	for o := range outcomes {
		if o.err != nil {
			t.Fatalf("concurrent binary create error: %v", o.err)
		}
		if o.code != http.StatusOK {
			t.Fatalf("concurrent binary create status %d", o.code)
		}
		if o.env.Mutation != nil {
			created++
		} else if !strings.Contains(o.env.Response, "File exists") {
			t.Errorf("concurrent binary loser resp=%q, want File exists", o.env.Response)
		}
	}
	if created != 1 {
		t.Fatalf("concurrent binary creates=%d, want 1", created)
	}
	resp := apiGet(t, apiBaseURL()+"/v1/filesystem/binary?path="+raceFile)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, racePayload) {
		t.Fatalf("concurrent binary read status=%d body=%q, want %q", resp.StatusCode, body, racePayload)
	}
}

func TestMutation_ConcurrentFileToDirAndAncestorMove(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()

	// Part 1: Deterministic concurrent file -> directory + child replacement while rm_file waits on advisory lock.
	dir1 := uniqueDir(t)
	target := dir1 + "/target"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": target, "content_text": "seed"})
	mustMutation(t, env, "created", target)

	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	defer tx1.Rollback(ctx)

	scopes1 := sortedLockScopes(ancestorPathsFor(target)...)
	for _, sc := range scopes1 {
		cid, oid := advisoryLockKey(sc)
		if _, err := tx1.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, cid, oid); err != nil {
			t.Fatalf("lock %s: %v", sc, err)
		}
	}

	type rmOutcome struct {
		code int
		env  mutationBody
		err  error
	}
	ch1 := make(chan rmOutcome, 1)
	go func() {
		c, e, _, rerr := postRawE("rm_file", map[string]any{"path": target})
		ch1 <- rmOutcome{c, e, rerr}
	}()

	targetCID, targetOID := advisoryLockKey(target)
	waitForAdvisoryLockWaiter(t, pool, targetCID, targetOID)

	// Inside the locking tx, replace the file at `target` with a directory and a child file.
	var dir1ID string
	if err := tx1.QueryRow(ctx, `SELECT id FROM vfs_nodes WHERE absolute_path = $1`, dir1).Scan(&dir1ID); err != nil {
		t.Fatalf("lookup dir1: %v", err)
	}
	if _, err := tx1.Exec(ctx, `DELETE FROM vfs_nodes WHERE absolute_path = $1`, target); err != nil {
		t.Fatalf("delete file in tx1: %v", err)
	}
	targetTree, err := path.ToLTREE(target)
	if err != nil {
		t.Fatalf("ltree target: %v", err)
	}
	var newDirID string
	if err := tx1.QueryRow(ctx, `
		INSERT INTO vfs_nodes (parent_id, name, absolute_path, path_tree, node_kind)
		VALUES ($1, 'target', $2, $3, 'directory')
		RETURNING id
	`, dir1ID, target, targetTree).Scan(&newDirID); err != nil {
		t.Fatalf("insert dir in tx1: %v", err)
	}
	childPath := target + "/child.txt"
	childTree, err := path.ToLTREE(childPath)
	if err != nil {
		t.Fatalf("ltree child: %v", err)
	}
	if _, err := tx1.Exec(ctx, `
		INSERT INTO vfs_nodes (parent_id, name, absolute_path, path_tree, node_kind, content_text)
		VALUES ($1, 'child.txt', $2, $3, 'file', 'descendant-intact')
	`, newDirID, childPath, childTree); err != nil {
		t.Fatalf("insert child in tx1: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit tx1: %v", err)
	}

	res1 := <-ch1
	if res1.err != nil {
		t.Fatalf("rm_file concurrent replace err: %v", res1.err)
	}
	if res1.code != http.StatusOK {
		t.Fatalf("rm_file concurrent replace status %d", res1.code)
	}
	mustNoMutation(t, res1.env, "rm_file concurrent directory replacement")
	if !strings.Contains(res1.env.Response, "Is a directory") {
		t.Errorf("rm_file concurrent replace resp=%q, want Is a directory", res1.env.Response)
	}
	r := runCommand(t, "read_file", map[string]any{"path": childPath})
	if !strings.Contains(r.Response, "descendant-intact") {
		t.Errorf("descendant after concurrent rm_file = %q, want descendant-intact", r.Response)
	}

	// Part 2: Deterministic concurrent ancestor move while rm_file waits on advisory lock.
	dir2 := uniqueDir(t)
	sub2 := dir2 + "/sub"
	leaf2 := sub2 + "/leaf.txt"
	movedSub2 := dir2 + "/moved-sub"
	runCommand(t, "mkdir", map[string]any{"path": sub2})
	_, env, _ = postRaw(t, "write_file", map[string]any{"path": leaf2, "content_text": "leaf-intact"})
	mustMutation(t, env, "created", leaf2)

	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer tx2.Rollback(ctx)

	scopes2 := sortedLockScopes(ancestorPathsFor(leaf2)...)
	for _, sc := range scopes2 {
		cid, oid := advisoryLockKey(sc)
		if _, err := tx2.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, cid, oid); err != nil {
			t.Fatalf("lock2 %s: %v", sc, err)
		}
	}
	ch2 := make(chan rmOutcome, 1)
	go func() {
		c, e, _, rerr := postRawE("rm_file", map[string]any{"path": leaf2})
		ch2 <- rmOutcome{c, e, rerr}
	}()
	leafCID, leafOID := advisoryLockKey(leaf2)
	waitForAdvisoryLockWaiter(t, pool, leafCID, leafOID)

	subTree2, _ := path.ToLTREE(sub2)
	movedTree2, _ := path.ToLTREE(movedSub2)
	if _, err := tx2.Exec(ctx, `
		UPDATE vfs_nodes
		SET path_tree = CASE WHEN path_tree = $2 THEN $3 ELSE $3 || subpath(path_tree, nlevel($2)) END,
		    absolute_path = CASE WHEN path_tree = $2 THEN $1 ELSE $1 || substring(absolute_path FROM char_length($4) + 1) END,
		    name = CASE WHEN path_tree = $2 THEN 'moved-sub' ELSE name END
		WHERE path_tree <@ $2
	`, movedSub2, subTree2, movedTree2, sub2); err != nil {
		t.Fatalf("move ancestor in tx2: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("commit tx2: %v", err)
	}

	res2 := <-ch2
	if res2.err != nil {
		t.Fatalf("rm_file concurrent move err: %v", res2.err)
	}
	if res2.code != http.StatusOK {
		t.Fatalf("rm_file concurrent move status %d", res2.code)
	}
	mustNoMutation(t, res2.env, "rm_file concurrent ancestor move")
	if !strings.Contains(res2.env.Response, "No such file") {
		t.Errorf("rm_file concurrent move resp=%q, want No such file", res2.env.Response)
	}
	r = runCommand(t, "read_file", map[string]any{"path": movedSub2 + "/leaf.txt"})
	if !strings.Contains(r.Response, "leaf-intact") {
		t.Errorf("moved leaf after concurrent rm_file = %q, want leaf-intact", r.Response)
	}

	// Part 3: Defensive cascade protection with owned synthetic child row linked via parent_id to a file row.
	dir3 := uniqueDir(t)
	synFile := dir3 + "/syn-parent.txt"
	_, env, _ = postRaw(t, "write_file", map[string]any{"path": synFile, "content_text": "parent-file"})
	mustMutation(t, env, "created", synFile)

	var synParentID string
	if err := pool.QueryRow(ctx, `SELECT id FROM vfs_nodes WHERE absolute_path = $1`, synFile).Scan(&synParentID); err != nil {
		t.Fatalf("lookup synFile: %v", err)
	}
	synChild := synFile + "/syn-child.txt"
	synChildTree, _ := path.ToLTREE(synChild)
	if _, err := pool.Exec(ctx, `
		INSERT INTO vfs_nodes (parent_id, name, absolute_path, path_tree, node_kind, content_text)
		VALUES ($1, 'syn-child.txt', $2, $3, 'file', 'synthetic-child')
	`, synParentID, synChild, synChildTree); err != nil {
		t.Fatalf("insert synthetic child: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM vfs_nodes WHERE absolute_path IN ($1, $2)`, synChild, synFile)
	}()

	code, env, _ := postRaw(t, "rm_file", map[string]any{"path": synFile})
	if code != http.StatusInternalServerError {
		t.Fatalf("rm_file on file with synthetic child status=%d, want 500 (resp=%q)", code, env.Response)
	}
	mustNoMutation(t, env, "rm_file synthetic child fail-closed")

	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM vfs_nodes WHERE absolute_path IN ($1, $2)`, synFile, synChild).Scan(&count); err != nil {
		t.Fatalf("verify synthetic rows: %v", err)
	}
	if count != 2 {
		t.Fatalf("synthetic parent/child count=%d, want 2 (must not cascade delete)", count)
	}
}

func TestMutation_DeferredCommitTriggerRollback(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	dir := uniqueDir(t)
	file := dir + "/deferred.txt"
	newFile := dir + "/deferred-new.txt"
	binSeed := dir + "/deferred-bin-seed.bin"
	newBin := dir + "/deferred-bin-new.bin"

	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "seed"})
	mustMutation(t, env, "created", file)

	binPayload := []byte("deferred-commit-binary-payload")
	binEnc := base64.StdEncoding.EncodeToString(binPayload)
	_, env, _ = postRaw(t, "write_file", map[string]any{"path": binSeed, "content_binary": binEnc})
	mustMutation(t, env, "created", binSeed)

	if _, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION mutation_deferred_commit_fail() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'synthetic deferred commit failure';
		END $$
	`); err != nil {
		t.Fatalf("create deferred fn: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS mutation_deferred_upd_del ON vfs_nodes`)
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS mutation_deferred_ins ON vfs_nodes`)
		_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS mutation_deferred_commit_fail()`)
	}()

	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE CONSTRAINT TRIGGER mutation_deferred_upd_del
		AFTER UPDATE OR DELETE ON vfs_nodes
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW
		WHEN (OLD.absolute_path = '%s')
		EXECUTE FUNCTION mutation_deferred_commit_fail()
	`, file)); err != nil {
		t.Fatalf("create deferred upd/del trigger: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE CONSTRAINT TRIGGER mutation_deferred_ins
		AFTER INSERT ON vfs_nodes
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW
		WHEN (NEW.absolute_path IN ('%s', '%s'))
		EXECUTE FUNCTION mutation_deferred_commit_fail()
	`, newFile, newBin)); err != nil {
		t.Fatalf("create deferred ins trigger: %v", err)
	}

	// 1. Overwrite fails at COMMIT.
	code, env, raw := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "changed", "overwrite": true})
	if code != http.StatusInternalServerError {
		t.Errorf("deferred overwrite status=%d, want 500 (body %s)", code, raw)
	}
	mustNoMutation(t, env, "deferred overwrite")
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "seed") {
		t.Errorf("content after deferred overwrite = %q, want seed", r.Response)
	}

	// 2. Create fails at COMMIT.
	code, env, raw = postRaw(t, "write_file", map[string]any{"path": newFile, "content_text": "new"})
	if code != http.StatusInternalServerError {
		t.Errorf("deferred create status=%d, want 500 (body %s)", code, raw)
	}
	mustNoMutation(t, env, "deferred create")
	r = runCommand(t, "read_file", map[string]any{"path": newFile})
	if !strings.Contains(r.Response, "No such file") {
		t.Errorf("read after deferred create = %q, want missing", r.Response)
	}

	// 3. Delete (rm_file) fails at COMMIT.
	code, env, raw = postRaw(t, "rm_file", map[string]any{"path": file})
	if code != http.StatusInternalServerError {
		t.Errorf("deferred rm_file status=%d, want 500 (body %s)", code, raw)
	}
	mustNoMutation(t, env, "deferred rm_file")
	r = runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "seed") {
		t.Errorf("content after deferred rm_file = %q, want seed", r.Response)
	}

	// 4. Binary create with same bytes as binSeed fails at COMMIT: binSeed must remain readable.
	code, env, raw = postRaw(t, "write_file", map[string]any{"path": newBin, "content_binary": binEnc})
	if code != http.StatusInternalServerError {
		t.Errorf("deferred binary create status=%d, want 500 (body %s)", code, raw)
	}
	mustNoMutation(t, env, "deferred binary create")
	resp := apiGet(t, apiBaseURL()+"/v1/filesystem/binary?path="+binSeed)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, binPayload) {
		t.Errorf("binSeed after deferred binary rollback status=%d body=%q, want %q", resp.StatusCode, body, binPayload)
	}
}

func TestMutation_ConcurrentBoundedCreateAndAncestorMove(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	src := uniqueDir(t)
	dst := fmt.Sprintf("/mutation-dst-%d", time.Now().UnixNano())
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": src + "/existing.txt", "content_text": "existing-intact"})
	mustMutation(t, env, "created", src+"/existing.txt")
	childPath := src + "/newchild.txt"

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin bounded create tx: %v", err)
	}
	defer tx.Rollback(ctx)
	cid, oid := advisoryLockKey(childPath)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, cid, oid); err != nil {
		t.Fatalf("lock child target: %v", err)
	}
	var blockerPID int32
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatalf("get blocker pid: %v", err)
	}
	var srcID string
	if err := tx.QueryRow(ctx, `SELECT id FROM vfs_nodes WHERE absolute_path = $1 FOR SHARE`, src).Scan(&srcID); err != nil {
		t.Fatalf("lock parent row: %v", err)
	}
	childTree, err := path.ToLTREE(childPath)
	if err != nil {
		t.Fatalf("ltree child: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO vfs_nodes (parent_id, name, absolute_path, path_tree, node_kind, content_text)
		VALUES ($1, 'newchild.txt', $2, $3, 'file', 'bounded-child')
	`, srcID, childPath, childTree); err != nil {
		t.Fatalf("insert bounded child: %v", err)
	}

	type mvOutcome struct {
		code int
		env  mutationBody
		err  error
	}
	ch := make(chan mvOutcome, 1)
	go func() {
		c, e, _, rerr := postRawE("mv", map[string]any{"source": src, "destination": dst})
		ch <- mvOutcome{c, e, rerr}
	}()
	waitForBlockedByPID(t, pool, blockerPID)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit bounded create: %v", err)
	}
	res := <-ch
	if res.err != nil {
		t.Fatalf("mv err: %v", res.err)
	}
	if res.code != http.StatusOK {
		t.Fatalf("mv status %d", res.code)
	}
	if res.env.Response != "" {
		t.Fatalf("mv response %q, want empty", res.env.Response)
	}
	r := runCommand(t, "read_file", map[string]any{"path": dst + "/newchild.txt"})
	if !strings.Contains(r.Response, "bounded-child") {
		t.Errorf("moved bounded child = %q, want bounded-child", r.Response)
	}
	r = runCommand(t, "read_file", map[string]any{"path": dst + "/existing.txt"})
	if !strings.Contains(r.Response, "existing-intact") {
		t.Errorf("moved existing = %q, want existing-intact", r.Response)
	}
	var orphan int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM vfs_nodes WHERE absolute_path = $1`, childPath).Scan(&orphan); err != nil {
		t.Fatalf("orphan check: %v", err)
	}
	if orphan != 0 {
		t.Errorf("orphan rows at old child path = %d, want 0", orphan)
	}
	var moved int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM vfs_nodes WHERE absolute_path = $1`, dst+"/newchild.txt").Scan(&moved); err != nil {
		t.Fatalf("moved check: %v", err)
	}
	if moved != 1 {
		t.Errorf("moved child rows = %d, want 1", moved)
	}
}

func TestMutation_BoundedIgnoresAncestorAdvisory(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	dir := uniqueDir(t)
	file := dir + "/file.txt"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "seed"})
	id := mustMutation(t, env, "created", file)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin ancestor holder: %v", err)
	}
	defer tx.Rollback(ctx)
	cid, oid := advisoryLockKey(dir)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, cid, oid); err != nil {
		t.Fatalf("lock ancestor: %v", err)
	}

	type outcome struct {
		code int
		env  mutationBody
		err  error
	}
	ch := make(chan outcome, 1)
	go func() {
		c, e, _, rerr := postRawE("write_file", map[string]any{"path": file, "content_text": "updated", "overwrite": true})
		ch <- outcome{c, e, rerr}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("bounded write while ancestor advisory held: %v", res.err)
		}
		if got := mustMutation(t, res.env, "updated", file); got != id {
			t.Errorf("file_id %q vs %q", got, id)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("bounded write blocked on ancestor advisory lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit ancestor holder: %v", err)
	}
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "updated") {
		t.Errorf("content = %q, want updated", r.Response)
	}
}

func TestMutation_SiblingCreateCoexistsUnderSharedParent(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	dir := uniqueDir(t)
	sibling := dir + "/sibling.txt"

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin shared parent tx: %v", err)
	}
	defer tx.Rollback(ctx)
	var dirID string
	if err := tx.QueryRow(ctx, `SELECT id FROM vfs_nodes WHERE absolute_path = $1 FOR SHARE`, dir).Scan(&dirID); err != nil {
		t.Fatalf("lock parent FOR SHARE: %v", err)
	}

	type outcome struct {
		code int
		env  mutationBody
		err  error
	}
	ch := make(chan outcome, 1)
	go func() {
		c, e, _, rerr := postRawE("write_file", map[string]any{"path": sibling, "content_text": "sibling"})
		ch <- outcome{c, e, rerr}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("sibling create while parent FOR SHARE held: %v", res.err)
		}
		if res.code != http.StatusOK {
			t.Fatalf("sibling create status %d", res.code)
		}
		mustMutation(t, res.env, "created", sibling)
	case <-time.After(8 * time.Second):
		t.Fatal("sibling create blocked on shared parent guard")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit shared parent tx: %v", err)
	}
	r := runCommand(t, "read_file", map[string]any{"path": sibling})
	if !strings.Contains(r.Response, "sibling") {
		t.Errorf("content = %q, want sibling", r.Response)
	}
}

func TestMutation_ExistingWriteDoesNotAcquireParentFence(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	dir := uniqueDir(t)
	file := dir + "/existing.txt"
	_, env, _ := postRaw(t, "write_file", map[string]any{"path": file, "content_text": "seed"})
	id := mustMutation(t, env, "created", file)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin parent lock tx: %v", err)
	}
	defer tx.Rollback(ctx)
	var dirID string
	if err := tx.QueryRow(ctx, `SELECT id FROM vfs_nodes WHERE absolute_path = $1 FOR UPDATE`, dir).Scan(&dirID); err != nil {
		t.Fatalf("lock parent FOR UPDATE: %v", err)
	}

	type outcome struct {
		code int
		env  mutationBody
		err  error
	}
	ch := make(chan outcome, 1)
	go func() {
		c, e, _, rerr := postRawE("write_file", map[string]any{"path": file, "content_text": "updated", "overwrite": true})
		ch <- outcome{c, e, rerr}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("existing write while parent FOR UPDATE held: %v", res.err)
		}
		if res.code != http.StatusOK {
			t.Fatalf("existing write status %d", res.code)
		}
		if got := mustMutation(t, res.env, "updated", file); got != id {
			t.Errorf("file_id %q vs %q", got, id)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("existing write blocked on parent row lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit parent lock tx: %v", err)
	}
	r := runCommand(t, "read_file", map[string]any{"path": file})
	if !strings.Contains(r.Response, "updated") {
		t.Errorf("content = %q, want updated", r.Response)
	}
}
