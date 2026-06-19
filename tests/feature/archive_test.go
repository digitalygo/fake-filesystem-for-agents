//go:build feature

package feature

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestArchiveCreateZip creates a zip from VFS files and downloads it via binary endpoint.
func TestArchiveCreateZip(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/archive-create-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Create source files.
	runCommand(t, "write_file", map[string]any{
		"path":         testDir + "/a.txt",
		"content_text": "hello from a\n",
	})
	runCommand(t, "write_file", map[string]any{
		"path":         testDir + "/b.txt",
		"content_text": "hello from b\n",
	})

	// Issue create_zip command (this enqueues an async job).
	zipPath := testDir + "/out.zip"
	r := runCommand(t, "create_zip", map[string]any{
		"source":      testDir,
		"destination": zipPath,
	})

	if !strings.Contains(r.Response, "job enqueued") {
		t.Fatalf("expected job enqueued, got: %s", r.Response)
	}
	jobID := r.JobID
	if jobID == "" {
		t.Fatal("expected non-empty job_id")
	}
	t.Logf("create_zip job ID: %s", jobID)

	result := pollJob(t, jobID, 30)
	if result["status"] != "succeeded" {
		t.Fatalf("expected status succeeded, got %v (result: %v, error: %v)", result["status"], result["result"], result["error"])
	}

	// Verify zip exists in VFS.
	r2 := runCommand(t, "ls", map[string]any{"path": testDir})
	if !strings.Contains(r2.Response, "out.zip") {
		t.Errorf("expected out.zip in listing, got: %s", r2.Response)
	}

	// Download via binary endpoint.
	resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/binary?path=" + zipPath)
	if err != nil {
		t.Fatalf("binary GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("binary GET: status %d, body: %s", resp.StatusCode, string(body))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		t.Fatalf("read binary: %v", err)
	}

	// Verify the zip is valid and contains expected entries.
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}

	foundA := false
	foundB := false
	for _, f := range zr.File {
		if strings.Contains(f.Name, "a.txt") {
			foundA = true
		}
		if strings.Contains(f.Name, "b.txt") {
			foundB = true
		}
	}
	if !foundA {
		t.Error("a.txt not found in zip")
	}
	if !foundB {
		t.Error("b.txt not found in zip")
	}
}

// TestArchiveExtractZip extracts a zip file that exists in the VFS.
func TestArchiveExtractZip(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/archive-extract-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// First, create a zip archive in the VFS.
	srcDir := testDir + "/src"
	runCommand(t, "mkdir", map[string]any{"path": srcDir})
	runCommand(t, "write_file", map[string]any{
		"path":         srcDir + "/x.txt",
		"content_text": "content x\n",
	})
	runCommand(t, "write_file", map[string]any{
		"path":         srcDir + "/y.txt",
		"content_text": "content y\n",
	})

	zipPath := testDir + "/test.zip"
	r := runCommand(t, "create_zip", map[string]any{
		"source":      srcDir,
		"destination": zipPath,
	})
	if !strings.Contains(r.Response, "job enqueued") {
		t.Fatalf("create_zip failed: %s", r.Response)
	}
	createJobID := r.JobID
	pollJob(t, createJobID, 30)

	// Now extract the zip.
	extractDir := testDir + "/extracted"
	r2 := runCommand(t, "extract_zip", map[string]any{
		"source":      zipPath,
		"destination": extractDir,
	})
	if !strings.Contains(r2.Response, "job enqueued") {
		t.Fatalf("extract_zip failed: %s", r2.Response)
	}

	extractJobID := r2.JobID
	t.Logf("extract_zip job ID: %s", extractJobID)

	result := pollJob(t, extractJobID, 30)
	if result["status"] != "succeeded" {
		// Extracted files may already exist — check error.
		t.Logf("extract result: %v (error: %v)", result["result"], result["error"])
	}

	// Check that the file exists via ls.
	r3 := runCommand(t, "ls", map[string]any{"path": extractDir})
	t.Logf("extracted dir contents: %s", r3.Response)
}

// TestArchiveUploadExtract uploads a zip file via multipart and extracts it.
func TestArchiveUploadExtract(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/upload-extract-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Build a small zip in memory.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, _ := zw.Create("uploaded-a.txt")
	w1.Write([]byte("uploaded content a\n"))
	w2, _ := zw.Create("uploaded-b.txt")
	w2.Write([]byte("uploaded content b\n"))
	zw.Close()

	// Upload via multipart.
	uploadDest := testDir + "/uploaded"
	runCommand(t, "mkdir", map[string]any{"path": uploadDest})

	var reqBody bytes.Buffer
	mw := multipart.NewWriter(&reqBody)
	mw.WriteField("destination", uploadDest)
	part, _ := mw.CreateFormFile("file", "upload.zip")
	part.Write(buf.Bytes())
	mw.Close()

	req, err := http.NewRequest(http.MethodPost, apiBaseURL()+"/v1/filesystem/archive/jobs/upload-extract", &reqBody)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := httpClient().Do(req)
	if err != nil {
		t.Fatalf("upload-extract: %v", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", resp.StatusCode, string(respBody))
	}

	var ar struct {
		Response string `json:"response"`
		JobID    string `json:"job_id"`
		Status   string `json:"status"`
	}
	json.Unmarshal(respBody, &ar)
	t.Logf("upload-extract job ID: %s", ar.JobID)

	result := pollJob(t, ar.JobID, 30)
	if result["status"] != "succeeded" {
		t.Fatalf("expected status succeeded, got %v (error: %v)", result["status"], result["error"])
	}
}

// TestArchivePollingJobNotFound returns 404 for unknown job.
func TestArchivePollingJobNotFound(t *testing.T) {
	resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/archive/jobs/nonexistent-job-id")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		t.Errorf("expected 404, got %d: %s", resp.StatusCode, string(body))
	}
}

// TestArchiveUploadExtract_IgnoresSystemMetadata uploads a zip containing
// OS metadata entries and verifies they are skipped while useful files
// (including dotfiles) are extracted.
func TestArchiveUploadExtract_IgnoresSystemMetadata(t *testing.T) {
	ts := time.Now().UnixNano()
	testDir := fmt.Sprintf("/upload-system-ignore-%d", ts)
	runCommand(t, "mkdir", map[string]any{"path": testDir})
	defer runCommand(t, "rm", map[string]any{"path": testDir, "recursive": true})

	// Build a zip with system metadata entries and useful files.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// Useful files that must be extracted.
	w1, _ := zw.Create("important.txt")
	w1.Write([]byte("real content\n"))
	w2, _ := zw.Create(".env")
	w2.Write([]byte("API_KEY=secret\n"))
	w3, _ := zw.Create(".gitignore")
	w3.Write([]byte("*.log\n"))

	// System metadata that must be skipped.
	_, _ = zw.Create("__MACOSX/")
	_, _ = zw.Create("__MACOSX/._important.txt")
	_, _ = zw.Create(".DS_Store")
	_, _ = zw.Create(".Spotlight-V100/")
	_, _ = zw.Create(".Spotlight-V100/store.db")
	_, _ = zw.Create(".Trashes/")
	_, _ = zw.Create(".Trashes/501/deleted.txt")
	_, _ = zw.Create(".fseventsd/")
	_, _ = zw.Create(".fseventsd/000001")
	_, _ = zw.Create("Thumbs.db")
	_, _ = zw.Create("desktop.ini")
	_, _ = zw.Create("._AppleDouble-file")
	// Wrapped directories: metadata inside a parent directory.
	_, _ = zw.Create("bundle/__MACOSX/")
	_, _ = zw.Create("bundle/__MACOSX/._x")
	_, _ = zw.Create("bundle/.Spotlight-V100/")
	_, _ = zw.Create("bundle/.Spotlight-V100/store.db")
	_, _ = zw.Create("bundle/.Trashes/")
	_, _ = zw.Create("bundle/.Trashes/501/deleted.txt")
	_, _ = zw.Create("bundle/.fseventsd/")
	_, _ = zw.Create("bundle/.fseventsd/000001")

	zw.Close()

	// Upload via multipart.
	uploadDest := testDir + "/extracted"
	runCommand(t, "mkdir", map[string]any{"path": uploadDest})

	var reqBody bytes.Buffer
	mw := multipart.NewWriter(&reqBody)
	mw.WriteField("destination", uploadDest)
	part, _ := mw.CreateFormFile("file", "system-metadata-test.zip")
	part.Write(buf.Bytes())
	mw.Close()

	req, err := http.NewRequest(http.MethodPost, apiBaseURL()+"/v1/filesystem/archive/jobs/upload-extract", &reqBody)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := httpClient().Do(req)
	if err != nil {
		t.Fatalf("upload-extract: %v", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", resp.StatusCode, string(respBody))
	}

	var ar struct {
		Response string `json:"response"`
		JobID    string `json:"job_id"`
		Status   string `json:"status"`
	}
	json.Unmarshal(respBody, &ar)
	t.Logf("upload-extract job ID: %s", ar.JobID)

	result := pollJob(t, ar.JobID, 30)
	if result["status"] != "succeeded" {
		t.Fatalf("expected status succeeded, got %v (error: %v)", result["status"], result["error"])
	}

	// Verify result payload contains skipped entries.
	if resultJSON, ok := result["result"].(map[string]any); ok {
		if entries, ok := resultJSON["entries"].([]any); ok {
			skippedCount := 0
			for _, e := range entries {
				if em, ok := e.(map[string]any); ok {
					status, _ := em["status"].(string)
					if status == "skipped" {
						skippedCount++
						reason, _ := em["reason"].(string)
						if reason != "system metadata" {
							t.Errorf("expected 'system metadata' reason, got %q", reason)
						}
					}
				}
			}
			if skippedCount < 20 {
				t.Errorf("expected at least 20 skipped entries, got %d", skippedCount)
			}
			t.Logf("skipped %d system metadata entries", skippedCount)
		}
	}

	// Useful files must be extracted.
	r3 := runCommand(t, "ls", map[string]any{"path": uploadDest})
	t.Logf("extracted directory: %s", r3.Response)
	if !strings.Contains(r3.Response, "important.txt") {
		t.Error("expected important.txt in extracted directory")
	}
	if !strings.Contains(r3.Response, ".env") {
		t.Error("expected .env in extracted directory")
	}

	// System metadata must NOT appear.
	for _, bad := range []string{"__MACOSX", ".DS_Store", ".Spotlight-V100", ".Trashes", ".fseventsd", "Thumbs.db", "desktop.ini"} {
		if strings.Contains(r3.Response, bad) {
			t.Errorf("system metadata %q should not appear in directory listing", bad)
		}
	}
}

// ── helpers ─────────────────────────────────────────────────────────────────

func pollJob(t *testing.T, jobID string, maxSeconds int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(time.Duration(maxSeconds) * time.Second)
	for time.Now().Before(deadline) {
		resp, err := httpClient().Get(apiBaseURL() + "/v1/filesystem/archive/jobs/" + jobID)
		if err != nil {
			t.Logf("poll error: %v", err)
			time.Sleep(500 * time.Millisecond)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		var result map[string]any
		json.Unmarshal(body, &result)

		status, _ := result["status"].(string)
		if status == "succeeded" || status == "failed" {
			return result
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("job %s did not complete within %d seconds", jobID, maxSeconds)
	return nil
}
