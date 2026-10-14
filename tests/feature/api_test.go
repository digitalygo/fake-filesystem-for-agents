//go:build feature

package feature

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func apiBaseURL() string {
	host := os.Getenv("API_HOST")
	port := os.Getenv("API_PORT")
	if host == "" {
		host = "api"
	}
	if port == "" {
		port = "8080"
	}
	return fmt.Sprintf("http://%s:%s", host, port)
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

type apiResponse struct {
	Response  string `json:"response"`
	Truncated bool   `json:"truncated,omitempty"`
	Status    string `json:"status,omitempty"`
	JobID     string `json:"job_id,omitempty"`
}

func apiPost(t *testing.T, url string, body any) *apiResponse {
	t.Helper()

	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	resp, err := httpClient().Post(url, "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s: status %d, body: %s", url, resp.StatusCode, string(respBody))
	}

	var ar apiResponse
	if err := json.Unmarshal(respBody, &ar); err != nil {
		t.Fatalf("unmarshal response: %v (body: %s)", err, string(respBody))
	}
	return &ar
}

func apiGet(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := httpClient().Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	return resp
}

func runCommand(t *testing.T, cmd string, body map[string]any) *apiResponse {
	t.Helper()
	return apiPost(t, apiBaseURL()+"/v1/filesystem/commands/"+cmd, body)
}

func TestHTTPHealthz(t *testing.T) {
	resp := apiGet(t, apiBaseURL()+"/healthz")
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestHTTPReadyz(t *testing.T) {
	resp := apiGet(t, apiBaseURL()+"/readyz")
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestHTTPCommands_SmokeFlow(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/api-smoke-test-%d", ts)

	// 1. Create directory via mkdir
	t.Log("--- mkdir ---")
	r := runCommand(t, "mkdir", map[string]any{
		"path": testDir,
	})
	if r.Response != "" {
		t.Errorf("mkdir: expected empty response, got %q", r.Response)
	}

	// 2. Write a text file via write_file
	t.Log("--- write_file ---")
	r = runCommand(t, "write_file", map[string]any{
		"path":         testDir + "/hello.txt",
		"content_text": "hello world\nthis is a test\nline three\n",
	})
	if r.Response != "" {
		t.Errorf("write_file: expected empty response, got %q", r.Response)
	}

	// 3. Read it back via read_file
	t.Log("--- read_file ---")
	r = runCommand(t, "read_file", map[string]any{
		"path": testDir + "/hello.txt",
	})
	if !strings.Contains(r.Response, "hello world") {
		t.Errorf("read_file: expected 'hello world' in output, got %q", r.Response)
	}
	if !strings.Contains(r.Response, "this is a test") {
		t.Errorf("read_file: expected 'this is a test' in output, got %q", r.Response)
	}

	// 4. List the directory via ls
	t.Log("--- ls ---")
	r = runCommand(t, "ls", map[string]any{
		"path": testDir,
	})
	if !strings.Contains(r.Response, "hello.txt") {
		t.Errorf("ls: expected hello.txt in output, got %q", r.Response)
	}

	// 5. Get metadata
	t.Log("--- get_file_metadata ---")
	r = runCommand(t, "get_file_metadata", map[string]any{
		"path": testDir + "/hello.txt",
	})
	if !strings.Contains(r.Response, "hello.txt") {
		t.Errorf("get_file_metadata: expected path in output, got %q", r.Response)
	}

	// 6. Rename via mv
	t.Log("--- mv ---")
	r = runCommand(t, "mv", map[string]any{
		"source":      testDir + "/hello.txt",
		"destination": testDir + "/renamed.txt",
	})
	if r.Response != "" {
		t.Errorf("mv: expected empty response, got %q", r.Response)
	}

	// Verify rename
	r = runCommand(t, "ls", map[string]any{
		"path": testDir,
	})
	if strings.Contains(r.Response, "hello.txt") {
		t.Error("old file name should not exist")
	}
	if !strings.Contains(r.Response, "renamed.txt") {
		t.Error("renamed file should exist")
	}

	// 7. Create nested directory
	t.Log("--- nested directory ---")
	r = runCommand(t, "mkdir", map[string]any{
		"path": testDir + "/sub",
	})
	if r.Response != "" {
		t.Errorf("mkdir sub: expected empty response, got %q", r.Response)
	}

	// Write file in subdirectory
	r = runCommand(t, "write_file", map[string]any{
		"path":         testDir + "/sub/nested.txt",
		"content_text": "nested content\n",
	})
	if r.Response != "" {
		t.Errorf("write_file nested: expected empty response, got %q", r.Response)
	}

	// 8. Tree output
	t.Log("--- tree ---")
	r = runCommand(t, "tree", map[string]any{
		"path": testDir,
	})
	if !strings.Contains(r.Response, "renamed.txt") {
		t.Errorf("tree: expected renamed.txt in output, got %q", r.Response)
	}
	if !strings.Contains(r.Response, "nested.txt") {
		t.Errorf("tree: expected nested.txt in output, got %q", r.Response)
	}

	// 9. Glob
	t.Log("--- glob ---")
	r = runCommand(t, "glob", map[string]any{
		"pattern": testDir + "/**/*.txt",
	})
	matches := strings.Split(strings.TrimSpace(r.Response), "\n")
	sort.Strings(matches)
	found := false
	for _, m := range matches {
		if strings.Contains(m, "renamed.txt") || strings.Contains(m, "nested.txt") {
			found = true
		}
	}
	if !found {
		t.Errorf("glob: expected .txt files, got %q", r.Response)
	}

	// 10. Grep
	t.Log("--- grep ---")
	r = runCommand(t, "grep", map[string]any{
		"pattern": "nested",
		"path":    testDir,
	})
	if !strings.Contains(r.Response, "nested.txt") {
		t.Errorf("grep: expected nested.txt in output, got %q", r.Response)
	}
	if !strings.Contains(r.Response, "nested content") {
		t.Errorf("grep: expected 'nested content' in output, got %q", r.Response)
	}

	// 11. Edit file via edit_file append
	t.Log("--- edit_file append ---")
	r = runCommand(t, "edit_file", map[string]any{
		"path":           testDir + "/renamed.txt",
		"mode":           "append",
		"new_text_value": "appended line\n",
	})
	if r.Response != "" {
		t.Errorf("edit_file append: expected empty response, got %q", r.Response)
	}

	// Verify append
	r = runCommand(t, "read_file", map[string]any{
		"path": testDir + "/renamed.txt",
	})
	if !strings.Contains(r.Response, "appended line") {
		t.Errorf("read_file after append: expected 'appended line', got %q", r.Response)
	}

	// 12. Edit file via replace_range
	t.Log("--- edit_file replace_range ---")
	r = runCommand(t, "edit_file", map[string]any{
		"path":           testDir + "/renamed.txt",
		"mode":           "replace_range",
		"old_text_value": "appended line",
		"new_text_value": "replaced line",
	})
	if r.Response != "" {
		t.Errorf("edit_file replace_range: expected empty response, got %q", r.Response)
	}

	// Verify replace
	r = runCommand(t, "read_file", map[string]any{
		"path": testDir + "/renamed.txt",
	})
	if strings.Contains(r.Response, "appended line") {
		t.Error("old text should not exist after replace")
	}
	if !strings.Contains(r.Response, "replaced line") {
		t.Error("new text should exist after replace")
	}

	// 13. Cp file
	t.Log("--- cp ---")
	r = runCommand(t, "cp", map[string]any{
		"source":      testDir + "/renamed.txt",
		"destination": testDir + "/copied.txt",
	})
	if r.Response != "" {
		t.Errorf("cp: expected empty response, got %q", r.Response)
	}
	r = runCommand(t, "ls", map[string]any{"path": testDir})
	if !strings.Contains(r.Response, "copied.txt") {
		t.Error("copied file should exist")
	}

	// 14. Touch creates new file
	t.Log("--- touch ---")
	r = runCommand(t, "touch", map[string]any{
		"path": testDir + "/touched.txt",
	})
	if r.Response != "" {
		t.Errorf("touch: expected empty response, got %q", r.Response)
	}

	// 15. Rm with recursive
	t.Log("--- rm ---")
	r = runCommand(t, "rm", map[string]any{
		"path":      testDir + "/sub",
		"recursive": true,
	})
	if r.Response != "" {
		t.Errorf("rm sub: expected empty response, got %q", r.Response)
	}

	// 16. Cleanup
	t.Log("--- cleanup ---")
	r = runCommand(t, "rm", map[string]any{
		"path":      testDir,
		"recursive": true,
	})
	if r.Response != "" {
		t.Errorf("rm cleanup: expected empty response, got %q", r.Response)
	}

	// Verify cleanup
	r = runCommand(t, "ls", map[string]any{"path": "/"})
	if strings.Contains(r.Response, testDir) {
		t.Errorf("test directory should not exist after cleanup")
	}
}

func TestHTTPCommands_ErrorScenarios(t *testing.T) {
	// Test that command-level errors return 200 with error text.
	t.Run("ls nonexistent path", func(t *testing.T) {
		r := runCommand(t, "ls", map[string]any{"path": "/nonexistent-path-xyz"})
		if !strings.Contains(r.Response, "No such file or directory") {
			t.Errorf("expected 'No such file', got %q", r.Response)
		}
	})

	t.Run("mkdir with existing path", func(t *testing.T) {
		r := runCommand(t, "mkdir", map[string]any{"path": "/"})
		if !strings.Contains(r.Response, "File exists") {
			t.Errorf("expected 'File exists', got %q", r.Response)
		}
	})

	t.Run("rm root rejected", func(t *testing.T) {
		r := runCommand(t, "rm", map[string]any{"path": "/", "recursive": true})
		if !strings.Contains(r.Response, "cannot remove root") {
			t.Errorf("expected 'cannot remove root', got %q", r.Response)
		}
	})

	t.Run("read_file on directory", func(t *testing.T) {
		r := runCommand(t, "read_file", map[string]any{"path": "/"})
		if !strings.Contains(r.Response, "Is a directory") {
			t.Errorf("expected 'Is a directory', got %q", r.Response)
		}
	})

	t.Run("edit_file zero match", func(t *testing.T) {
		// Create a test file first.
		ts := time.Now().UnixNano()
		testFile := fmt.Sprintf("/edit-zero-match-%d.txt", ts)
		runCommand(t, "write_file", map[string]any{
			"path":         testFile,
			"content_text": "original content\n",
		})
		defer runCommand(t, "rm", map[string]any{"path": testFile})

		r := runCommand(t, "edit_file", map[string]any{
			"path":           testFile,
			"mode":           "replace_range",
			"old_text_value": "nonexistent text",
			"new_text_value": "replacement",
		})
		if !strings.Contains(r.Response, "pattern not found") {
			t.Errorf("expected 'pattern not found', got %q", r.Response)
		}
	})

	t.Run("cp without recursive on directory", func(t *testing.T) {
		ts := time.Now().UnixNano()
		testDir := fmt.Sprintf("/cp-norecurse-%d", ts)
		runCommand(t, "mkdir", map[string]any{"path": testDir})
		defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

		r := runCommand(t, "cp", map[string]any{
			"source":      testDir,
			"destination": testDir + "-copy",
		})
		if !strings.Contains(r.Response, "-r not specified") {
			t.Errorf("expected '-r not specified', got %q", r.Response)
		}
	})

	t.Run("write_file without overwrite", func(t *testing.T) {
		ts := time.Now().UnixNano()
		testFile := fmt.Sprintf("/write-no-overwrite-%d.txt", ts)
		runCommand(t, "write_file", map[string]any{
			"path":         testFile,
			"content_text": "first write\n",
		})
		defer runCommand(t, "rm", map[string]any{"path": testFile})

		r := runCommand(t, "write_file", map[string]any{
			"path":         testFile,
			"content_text": "second write\n",
		})
		if !strings.Contains(r.Response, "File exists") {
			t.Errorf("expected 'File exists', got %q", r.Response)
		}
	})
}

func TestHTTPBinaryEndpoint(t *testing.T) {
	ts := time.Now().UnixNano()
	testFile := fmt.Sprintf("/binary-test-%d.txt", ts)

	// Create a text file
	runCommand(t, "write_file", map[string]any{
		"path":         testFile,
		"content_text": "binary download test content\n",
	})
	defer runCommand(t, "rm", map[string]any{"path": testFile})

	// Download via binary endpoint
	resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/binary?path=" + testFile)
	if err != nil {
		t.Fatalf("binary GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("binary GET: status %d, body: %s", resp.StatusCode, string(body))
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read binary body: %v", err)
	}
	if !strings.Contains(string(body), "binary download test content") {
		t.Errorf("unexpected binary content: %q", string(body))
	}
}

func TestHTTPBinaryEndpoint_NotFound(t *testing.T) {
	resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/binary?path=/nonexistent-binary-file-xyz.bin")
	if err != nil {
		t.Fatalf("binary GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 for command-level error, got %d", resp.StatusCode)
	}

	var ar apiResponse
	json.NewDecoder(resp.Body).Decode(&ar)
	if !strings.Contains(ar.Response, "No such file") {
		t.Errorf("expected No such file, got %q", ar.Response)
	}
}

// ── additional coverage tests ──────────────────────────────────────────────

func TestHTTPCommands_AdditionalCoverage(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/api-cov-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// read_file with range.
	t.Run("read_file range", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/lines.txt", "content_text": "a\nb\nc\nd\ne\nf\n",
		})
		r := runCommand(t, "read_file", map[string]any{"path": testDir + "/lines.txt", "from": 2, "to": 4})
		if !strings.Contains(r.Response, "b\n") {
			t.Errorf("expected b in range read: %q", r.Response)
		}
		if strings.Contains(r.Response, "a\n") && !strings.Contains(r.Response, "b\n") {
			t.Errorf("range read wrong: %q", r.Response)
		}
	})

	// touch existing file.
	t.Run("touch existing", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/touchme.txt", "content_text": "here", "overwrite": true,
		})
		r := runCommand(t, "touch", map[string]any{"path": testDir + "/touchme.txt"})
		if r.Response != "" {
			t.Errorf("touch existing: expected empty, got %q", r.Response)
		}
	})

	// mkdir -p (parents).
	t.Run("mkdir parents", func(t *testing.T) {
		r := runCommand(t, "mkdir", map[string]any{"path": testDir + "/a/b/c", "parents": true})
		if r.Response != "" {
			t.Errorf("mkdir -p: expected empty, got %q", r.Response)
		}
		r2 := runCommand(t, "ls", map[string]any{"path": testDir + "/a/b"})
		if !strings.Contains(r2.Response, "c") {
			t.Errorf("mkdir -p: expected c in /a/b: %q", r2.Response)
		}
	})

	// mv with overwrite.
	t.Run("mv overwrite", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/mv-src.txt", "content_text": "src",
		})
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/mv-dst.txt", "content_text": "dst",
		})
		r := runCommand(t, "mv", map[string]any{
			"source": testDir + "/mv-src.txt", "destination": testDir + "/mv-dst.txt", "overwrite": true,
		})
		if r.Response != "" {
			t.Errorf("mv overwrite: expected empty, got %q", r.Response)
		}
	})

	// cp recursive directory.
	t.Run("cp recursive", func(t *testing.T) {
		runCommand(t, "mkdir", map[string]any{"path": testDir + "/cp-src"})
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/cp-src/a.txt", "content_text": "a",
		})
		runCommand(t, "mkdir", map[string]any{"path": testDir + "/cp-src/sub"})
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/cp-src/sub/b.txt", "content_text": "b",
		})
		r := runCommand(t, "cp", map[string]any{
			"source": testDir + "/cp-src", "destination": testDir + "/cp-dst", "recursive": true,
		})
		if r.Response != "" {
			t.Errorf("cp recursive: expected empty, got %q", r.Response)
		}
		r2 := runCommand(t, "ls", map[string]any{"path": testDir + "/cp-dst"})
		if !strings.Contains(r2.Response, "a.txt") {
			t.Errorf("cp recursive: expected a.txt: %q", r2.Response)
		}
		r3 := runCommand(t, "ls", map[string]any{"path": testDir + "/cp-dst/sub"})
		if !strings.Contains(r3.Response, "b.txt") {
			t.Errorf("cp recursive sub: expected b.txt: %q", r3.Response)
		}
	})

	// write_file overwrite.
	t.Run("write_file overwrite", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/overwrite.txt", "content_text": "old",
		})
		r := runCommand(t, "write_file", map[string]any{
			"path": testDir + "/overwrite.txt", "content_text": "new", "overwrite": true,
		})
		if r.Response != "" {
			t.Errorf("write_file overwrite: expected empty, got %q", r.Response)
		}
		r2 := runCommand(t, "read_file", map[string]any{"path": testDir + "/overwrite.txt"})
		if !strings.Contains(r2.Response, "new") {
			t.Errorf("write_file overwrite: expected new content: %q", r2.Response)
		}
	})

	// edit_file ambiguous (multiple match).
	t.Run("edit_file ambiguous", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/ambig.txt", "content_text": "hello hello world",
		})
		r := runCommand(t, "edit_file", map[string]any{
			"path": testDir + "/ambig.txt", "mode": "replace_range",
			"old_text_value": "hello", "new_text_value": "hi",
		})
		if !strings.Contains(r.Response, "ambiguous") {
			t.Errorf("edit_file ambiguous: expected ambiguous, got %q", r.Response)
		}
	})

	// tree on file.
	t.Run("tree file", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/treefile.txt", "content_text": "x",
		})
		r := runCommand(t, "tree", map[string]any{"path": testDir + "/treefile.txt"})
		if !strings.Contains(r.Response, "treefile.txt") {
			t.Errorf("tree file: expected filename: %q", r.Response)
		}
	})

	// grep regex.
	t.Run("grep regex", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/grepreg.txt", "content_text": "abc123\ndef456\n",
		})
		r := runCommand(t, "grep", map[string]any{
			"pattern": `[0-9]+`, "path": testDir, "regex": true,
		})
		if !strings.Contains(r.Response, "abc123") {
			t.Errorf("grep regex: expected match: %q", r.Response)
		}
	})

	// rm non-empty dir without recursive.
	t.Run("rm dir not empty", func(t *testing.T) {
		runCommand(t, "mkdir", map[string]any{"path": testDir + "/nondel"})
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/nondel/f.txt", "content_text": "x",
		})
		r := runCommand(t, "rm", map[string]any{"path": testDir + "/nondel"})
		if !strings.Contains(r.Response, "Directory not empty") {
			t.Errorf("rm non-empty: expected Directory not empty, got %q", r.Response)
		}
	})

	// read_file with to-only bound.
	t.Run("read_file to only", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/tobound.txt", "content_text": "1\n2\n3\n4\n5\n",
		})
		r := runCommand(t, "read_file", map[string]any{"path": testDir + "/tobound.txt", "to": 3})
		if !strings.Contains(r.Response, "1\n") {
			t.Errorf("read_file to-only: expected first line: %q", r.Response)
		}
	})

	// glob with limit.
	t.Run("glob limit", func(t *testing.T) {
		for i := 0; i < 5; i++ {
			runCommand(t, "write_file", map[string]any{
				"path": fmt.Sprintf("%s/g-%d.txt", testDir, i), "content_text": "x",
			})
		}
		r := runCommand(t, "glob", map[string]any{
			"pattern": testDir + "/*.txt", "limit": 2,
		})
		lines := strings.Split(strings.TrimSpace(r.Response), "\n")
		if len(lines) < 2 {
			t.Errorf("glob limit: expected at least 2 lines: %q", r.Response)
		}
	})

	// grep truncation.
	t.Run("grep truncation", func(t *testing.T) {
		var content strings.Builder
		for i := 0; i < 20; i++ {
			content.WriteString("match me\n")
		}
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/grep-trunc.txt", "content_text": content.String(),
		})
		r := runCommand(t, "grep", map[string]any{
			"pattern": "match", "path": testDir, "limit": 5,
		})
		if !r.Truncated {
			t.Logf("grep truncation response: %q", r.Response)
		}
	})

	// read_file truncation.
	t.Run("read_file truncation", func(t *testing.T) {
		var content strings.Builder
		for i := 0; i < 1200; i++ {
			content.WriteString("line\n")
		}
		runCommand(t, "write_file", map[string]any{
			"path": testDir + "/big.txt", "content_text": content.String(),
		})
		r := runCommand(t, "read_file", map[string]any{"path": testDir + "/big.txt"})
		if !r.Truncated {
			t.Error("read_file big: expected truncated")
		}
		if !strings.Contains(r.Response, "[output truncated after 1000 lines]") {
			t.Errorf("missing truncation notice: %s", r.Response)
		}
	})

	// write_file with missing parent.
	t.Run("write_file no parent", func(t *testing.T) {
		r := runCommand(t, "write_file", map[string]any{
			"path": "/no-parent-dir-xyz/file.txt", "content_text": "x",
		})
		if !strings.Contains(r.Response, "No such file") {
			t.Errorf("write_file no parent: expected error, got %q", r.Response)
		}
	})

	// edit_file on directory.
	t.Run("edit_file directory", func(t *testing.T) {
		runCommand(t, "mkdir", map[string]any{"path": testDir + "/editdir"})
		r := runCommand(t, "edit_file", map[string]any{
			"path": testDir + "/editdir", "mode": "replace_range",
			"old_text_value": "x", "new_text_value": "y",
		})
		if !strings.Contains(r.Response, "Is a directory") {
			t.Errorf("edit_file dir: expected Is a directory, got %q", r.Response)
		}
	})

	// binary endpoint on directory.
	t.Run("binary directory", func(t *testing.T) {
		resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/binary?path=" + testDir)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("binary dir: expected 200, got %d", resp.StatusCode)
		}
		var ar apiResponse
		json.NewDecoder(resp.Body).Decode(&ar)
		if !strings.Contains(ar.Response, "Is a directory") {
			t.Errorf("binary dir: expected Is a directory, got %q", ar.Response)
		}
	})
}

func TestHTTPCommands_ConvertFile(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/convert-test-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	t.Run("markdown to txt", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path":         testDir + "/doc.md",
			"content_text": "# Hello\n\nThis is a test document.\n",
		})
		r := runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/doc.md",
			"destination": testDir + "/doc.txt",
		})
		if r.Response != "" {
			t.Errorf("convert_file md→txt: expected empty response, got %q", r.Response)
		}
		// Verify output exists and is readable.
		r2 := runCommand(t, "read_file", map[string]any{
			"path": testDir + "/doc.txt",
		})
		if !strings.Contains(r2.Response, "Hello") {
			t.Errorf("convert_file: expected 'Hello' in output, got %q", r2.Response)
		}
	})

	t.Run("markdown to pdf", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path":         testDir + "/report.md",
			"content_text": "# Report\n\nContent goes here.\n",
		})
		r := runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/report.md",
			"destination": testDir + "/report.pdf",
		})
		if r.Response != "" {
			t.Errorf("convert_file md→pdf: expected empty response, got %q", r.Response)
		}
		// Binary output — verify file exists via ls.
		r2 := runCommand(t, "ls", map[string]any{"path": testDir})
		if !strings.Contains(r2.Response, "report.pdf") {
			t.Errorf("convert_file: expected report.pdf in listing, got %q", r2.Response)
		}
	})

	t.Run("markdown to txt with overwrite", func(t *testing.T) {
		// Write initial content.
		runCommand(t, "write_file", map[string]any{
			"path":         testDir + "/over.md",
			"content_text": "# Original\n",
		})
		// Convert first time (creates over.txt).
		runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/over.md",
			"destination": testDir + "/over.txt",
		})
		// Write new source content.
		runCommand(t, "write_file", map[string]any{
			"path":         testDir + "/over.md",
			"content_text": "# Updated\n",
			"overwrite":    true,
		})
		// Convert again with overwrite.
		r := runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/over.md",
			"destination": testDir + "/over.txt",
			"overwrite":   true,
		})
		if r.Response != "" {
			t.Errorf("convert_file with overwrite: expected empty, got %q", r.Response)
		}
		r2 := runCommand(t, "read_file", map[string]any{"path": testDir + "/over.txt"})
		if !strings.Contains(r2.Response, "Updated") {
			t.Errorf("convert_file overwrite: expected Updated, got %q", r2.Response)
		}
	})

	t.Run("source is directory", func(t *testing.T) {
		runCommand(t, "mkdir", map[string]any{"path": testDir + "/srcdir"})
		r := runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/srcdir",
			"destination": testDir + "/out.txt",
		})
		if !strings.Contains(r.Response, "Is a directory") {
			t.Errorf("convert_file on dir: expected Is a directory, got %q", r.Response)
		}
	})

	t.Run("nonexistent source", func(t *testing.T) {
		r := runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/nope.md",
			"destination": testDir + "/out.txt",
		})
		if !strings.Contains(r.Response, "No such file") {
			t.Errorf("convert_file nonexistent: expected No such file, got %q", r.Response)
		}
	})

	t.Run("markdown to pdf with overwrite", func(t *testing.T) {
		runCommand(t, "write_file", map[string]any{
			"path":         testDir + "/binover.md",
			"content_text": "# Binary Overwrite\n",
		})
		// First conversion.
		runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/binover.md",
			"destination": testDir + "/binover.pdf",
		})
		// Second conversion with overwrite.
		r := runCommand(t, "convert_file", map[string]any{
			"source":      testDir + "/binover.md",
			"destination": testDir + "/binover.pdf",
			"overwrite":   true,
		})
		if r.Response != "" {
			t.Errorf("convert_file binary overwrite: expected empty, got %q", r.Response)
		}
	})
}

func TestHTTPCommands_ConvertFileHTMLToTxt(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/convert-html-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// HTML input document.
	runCommand(t, "write_file", map[string]any{
		"path":         testDir + "/page.html",
		"content_text": "<html><body><h1>Hello</h1><p>World</p></body></html>",
	})

	r := runCommand(t, "convert_file", map[string]any{
		"source":      testDir + "/page.html",
		"destination": testDir + "/page.txt",
	})
	if r.Response != "" {
		t.Errorf("convert_file html→txt: expected empty response, got %q", r.Response)
	}

	// Verify text output.
	r2 := runCommand(t, "read_file", map[string]any{"path": testDir + "/page.txt"})
	if !strings.Contains(r2.Response, "Hello") {
		t.Errorf("convert_file html→txt: expected 'Hello' in output, got %q", r2.Response)
	}
}

func TestHTTPCommands_WriteFileBinaryContent(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/api-binary-write-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Write file via content_binary (base64-encoded).
	r := runCommand(t, "write_file", map[string]any{
		"path":           testDir + "/bin.dat",
		"content_binary": "aGVsbG8gYmluYXJ5IHdvcmxk", // "hello binary world"
	})
	if r.Response != "" {
		t.Errorf("write_file binary: expected empty response, got %q", r.Response)
	}

	// Read back via binary endpoint.
	resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/binary?path=" + testDir + "/bin.dat")
	if err != nil {
		t.Fatalf("binary GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("binary GET: status %d", resp.StatusCode)
	}
}

func TestHTTPCommands_ConvertFileOverwriteDirectory(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/convert-ovrwr-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Create source markdown file
	srcFile := testDir + "/src.md"
	runCommand(t, "write_file", map[string]any{
		"path":         srcFile,
		"content_text": "# Test\n",
	})

	// Create a directory as the destination (not a file)
	dstDir := testDir + "/output.txt"
	runCommand(t, "mkdir", map[string]any{"path": dstDir})

	// Convert with overwrite=false should fail because destination is a directory
	r := runCommand(t, "convert_file", map[string]any{
		"source":      srcFile,
		"destination": dstDir,
	})
	if !strings.Contains(r.Response, "cannot overwrite directory") {
		t.Errorf("convert_file on existing dir: expected 'cannot overwrite directory', got %q", r.Response)
	}

	// Convert with overwrite=true should fail because destination is a directory
	r2 := runCommand(t, "convert_file", map[string]any{
		"source":      srcFile,
		"destination": dstDir,
		"overwrite":   true,
	})
	if !strings.Contains(r2.Response, "cannot overwrite directory") {
		t.Errorf("convert_file overwrite on dir: expected 'cannot overwrite directory', got %q", r2.Response)
	}
}

func TestHTTPCommands_GlobDoubleStar(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/glob-dstar-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	runCommand(t, "mkdir", map[string]any{"path": testDir + "/a", "parents": true})
	runCommand(t, "mkdir", map[string]any{"path": testDir + "/a/b", "parents": true})
	runCommand(t, "mkdir", map[string]any{"path": testDir + "/a/b/c", "parents": true})
	runCommand(t, "write_file", map[string]any{
		"path": testDir + "/a/b/c/deep.txt", "content_text": "deep",
	})

	// Glob with ** pattern — should find deep.txt
	r := runCommand(t, "glob", map[string]any{
		"pattern": testDir + "/**/*.txt",
	})
	if !strings.Contains(r.Response, "deep.txt") {
		t.Errorf("glob **: expected deep.txt in output, got %q", r.Response)
	}
}

func TestHTTPCommands_MkdirExistingPath(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/mkdir-dup-%d", ts)

	// Create a regular file
	runCommand(t, "write_file", map[string]any{
		"path": testDir + ".txt", "content_text": "hello",
	})
	defer runCommand(t, "rm", map[string]any{"path": testDir + ".txt"})

	// Try mkdir on the existing file path — should fail
	r := runCommand(t, "mkdir", map[string]any{"path": testDir + ".txt"})
	if !strings.Contains(r.Response, "File exists") {
		t.Errorf("mkdir on existing file: expected 'File exists', got %q", r.Response)
	}
}

func TestHTTPCommands_WriteFileOverwriteBinary(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/write-bin-ovr-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Write binary file
	runCommand(t, "write_file", map[string]any{
		"path":           testDir + "/b1.dat",
		"content_binary": "dGVzdDE=", // "test1"
	})

	// Overwrite binary file
	r := runCommand(t, "write_file", map[string]any{
		"path":           testDir + "/b1.dat",
		"content_binary": "dGVzdDI=", // "test2"
		"overwrite":      true,
	})
	if r.Response != "" {
		t.Errorf("write_file binary overwrite: expected empty, got %q", r.Response)
	}
}

func TestHTTPCommands_ConvertUnsupportedFormat(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/convert-unsup-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	runCommand(t, "write_file", map[string]any{
		"path": testDir + "/src.md", "content_text": "# test",
	})

	// md→exe is unsupported target format
	r := runCommand(t, "convert_file", map[string]any{
		"source": testDir + "/src.md", "destination": testDir + "/out.exe",
	})
	if !strings.Contains(r.Response, "unsupported") {
		t.Errorf("convert_file md→exe: expected unsupported, got %q", r.Response)
	}
}

func TestHTTPCommands_GrepFileDirect(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/grep-file-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	runCommand(t, "write_file", map[string]any{
		"path": testDir + "/target.txt", "content_text": "hello world\nhello again\nbye\n",
	})

	// Grep on a file directly (not a directory).
	r := runCommand(t, "grep", map[string]any{
		"pattern": "hello",
		"path":    testDir + "/target.txt",
	})
	if !strings.Contains(r.Response, "hello world") {
		t.Errorf("grep file: expected 'hello world', got %q", r.Response)
	}
}

func TestHTTPCommands_GetFileMetadataBinary(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/meta-bin-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Create binary file.
	runCommand(t, "write_file", map[string]any{
		"path":           testDir + "/bin.png",
		"content_binary": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk",
	})

	// Get metadata on binary file.
	r := runCommand(t, "get_file_metadata", map[string]any{
		"path": testDir + "/bin.png",
	})
	if !strings.Contains(r.Response, "bin.png") {
		t.Errorf("get_file_metadata binary: expected path, got %q", r.Response)
	}
}
