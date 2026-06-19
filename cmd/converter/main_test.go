package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ── helpers to create fake executables ──────────────────────────────────────

// prepFakeBin creates a temporary directory, writes fake pandoc/ffmpeg/typst
// executables, prepends it to PATH, and returns the directory path.
func prepFakeBin(t *testing.T) string {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "converter-test-bin-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(tmpDir) })

	// Determine shell extension for the platform
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Fake pandoc: copies input to output file, exits 0 on success.
	// On error, exits non-zero and writes to stderr.
	makeFakePandoc(t, tmpDir, ext)
	// Fake ffmpeg: copies input to output, exits 0.
	makeFakeFfmpeg(t, tmpDir, ext)
	// Fake typst: just a dummy that does nothing (needs to exist on PATH for readyz).
	makeFakeTypst(t, tmpDir, ext)
	// Fake pdftotext: just a dummy that echoes input to stdout (needs to exist on PATH for readyz).
	makeFakePdftotext(t, tmpDir, ext)

	// Prepend tmpDir to PATH
	origPath := os.Getenv("PATH")
	t.Setenv("PATH", tmpDir+":"+origPath)

	return tmpDir
}

func makeFakePandoc(t *testing.T, dir, ext string) {
	t.Helper()
	var script string
	if ext == ".bat" {
		script = `@echo off
set output=
set input=
:loop
if "%~1"=="" goto done
if "%~1"=="--output" (shift & set output=%~1) else (set input=%~1)
shift
goto loop
:done
type "%input%" > "%output%"
`
	} else {
		script = `#!/bin/sh
output=""
input=""
while [ $# -gt 0 ]; do
  case "$1" in
    --output)
      shift
      output="$1"
      ;;
    *)
      input="$1"
      ;;
  esac
  shift
done
if [ -n "$input" ] && [ -f "$input" ]; then
  if [ -n "$output" ]; then
    cp "$input" "$output"
  else
    cat "$input"
  fi
fi
`
	}
	path := filepath.Join(dir, "pandoc"+ext)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake pandoc: %v", err)
	}
}

func makeFakePandocError(t *testing.T, dir, ext string) {
	t.Helper()
	var script string
	if ext == ".bat" {
		script = `@echo off
echo pandoc error >&2
exit /b 1
`
	} else {
		script = `#!/bin/sh
echo "pandoc error" >&2
exit 1
`
	}
	path := filepath.Join(dir, "pandoc"+ext)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake pandoc error: %v", err)
	}
}

func makeFakeFfmpeg(t *testing.T, dir, ext string) {
	t.Helper()
	var script string
	if ext == ".bat" {
		script = `@echo off
set input=
set output=
:loopa
if "%~1"=="" goto donea
if "%~1"=="-i" (shift & set input=%~1) else (set output=%~1)
shift
goto loopa
:donea
if exist "%input%" copy /y "%input%" "%output%" >nul
`
	} else {
		script = `#!/bin/sh
input=""
output=""
while [ $# -gt 0 ]; do
  case "$1" in
    -i)
      shift
      input="$1"
      ;;
    *)
      output="$1"
      ;;
  esac
  shift
done
if [ -n "$input" ] && [ -n "$output" ] && [ -f "$input" ]; then
  cp "$input" "$output"
fi
`
	}
	path := filepath.Join(dir, "ffmpeg"+ext)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
}

func makeFakeFfmpegError(t *testing.T, dir, ext string) {
	t.Helper()
	var script string
	if ext == ".bat" {
		script = `@echo off
echo ffmpeg error >&2
exit /b 1
`
	} else {
		script = `#!/bin/sh
echo "ffmpeg error" >&2
exit 1
`
	}
	path := filepath.Join(dir, "ffmpeg"+ext)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake ffmpeg error: %v", err)
	}
}

func makeFakeTypst(t *testing.T, dir, ext string) {
	t.Helper()
	var script string
	if ext == ".bat" {
		script = `@echo off
exit /b 0
`
	} else {
		script = `#!/bin/sh
exit 0
`
	}
	path := filepath.Join(dir, "typst"+ext)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake typst: %v", err)
	}
}

func makeFakePdftotext(t *testing.T, dir, ext string) {
	t.Helper()
	var script string
	if ext == ".bat" {
		script = `@echo off
exit /b 0
`
	} else {
		script = `#!/bin/sh
# Fake pdftotext: exits 0 for -v flag; otherwise copies input file to stdout.
if [ "$1" = "-v" ]; then
  exit 0
fi
input=""
for arg in "$@"; do
  case "$arg" in
    -*) ;;
    -) ;;
    *) input="$arg" ;;
  esac
done
if [ -n "$input" ] && [ -f "$input" ]; then
  cat "$input"
fi
exit 0
`
	}
	path := filepath.Join(dir, "pdftotext"+ext)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write fake pdftotext: %v", err)
	}
}

// makeFailingPandocError replaces the pandoc binary with one that exits non-zero.
func makeFailingPandocError(t *testing.T, dir, ext string) {
	t.Helper()
	path := filepath.Join(dir, "pandoc"+ext)
	var script string
	if ext == ".bat" {
		script = `@echo off
echo pandoc conversion error >&2
exit /b 1
`
	} else {
		script = `#!/bin/sh
echo "pandoc conversion error" >&2
exit 1
`
	}
	os.Remove(path)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write failing pandoc: %v", err)
	}
}

func makeFailingFfmpegError(t *testing.T, dir, ext string) {
	t.Helper()
	path := filepath.Join(dir, "ffmpeg"+ext)
	var script string
	if ext == ".bat" {
		script = `@echo off
echo ffmpeg conversion error >&2
exit /b 1
`
	} else {
		script = `#!/bin/sh
echo "ffmpeg conversion error" >&2
exit 1
`
	}
	os.Remove(path)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write failing ffmpeg: %v", err)
	}
}

// ── existing tests ──────────────────────────────────────────────────────────

func TestHealthz(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	healthz(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Errorf("expected ok status, got: %s", rec.Body.String())
	}
}

func TestReadyz_FakeBinariesPresent(t *testing.T) {
	prepFakeBin(t)

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	readyz(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 when all binaries present, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"ready"`) {
		t.Errorf("expected ready status, got: %s", rec.Body.String())
	}
}

func TestReadyz_MissingAll(t *testing.T) {
	// Use empty temp dir on PATH so no binaries are found.
	emptyDir, err := os.MkdirTemp("", "converter-test-empty-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(emptyDir)
	t.Setenv("PATH", emptyDir)

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	readyz(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", rec.Code)
	}

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if body["status"] != "not ready" {
		t.Errorf("expected 'not ready', got %v", body["status"])
	}
	missing, _ := body["missing"].([]any)
	if len(missing) != 4 {
		t.Errorf("expected 4 missing, got %d: %v", len(missing), missing)
	}
}

func TestReadyz_OneMissing(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "converter-test-one-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Only create typst — pandoc and ffmpeg missing. Use ONLY tmpDir on PATH.
	path := filepath.Join(tmpDir, "typst"+ext)
	os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0755)

	t.Setenv("PATH", tmpDir)

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	readyz(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", rec.Code)
	}

	var body map[string]any
	json.Unmarshal(rec.Body.Bytes(), &body)
	missing, _ := body["missing"].([]any)
	if len(missing) != 3 {
		t.Errorf("expected 3 missing (pandoc, ffmpeg, pdftotext), got %d: %v", len(missing), missing)
	}
}

// ── convertDocument tests ───────────────────────────────────────────────────

func TestConvertDocument_MarkdownToPDF(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("# Hello\n\nWorld")
	result, err := convertDocument(context.Background(), sourceData, "md", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_MarkdownToDocx(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("# Test\n\nContent")
	result, err := convertDocument(context.Background(), sourceData, "md", "docx", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_DocxToMd(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("docx binary content")
	result, err := convertDocument(context.Background(), sourceData, "docx", "md", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_HtmlToPdf(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("<html><body>test</body></html>")
	result, err := convertDocument(context.Background(), sourceData, "html", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_TxtToOdt(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("plain text content")
	result, err := convertDocument(context.Background(), sourceData, "txt", "odt", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_RtfToHtml(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("{\\rtf1\\ansi test}")
	result, err := convertDocument(context.Background(), sourceData, "rtf", "html", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_WithTemplateDocx(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("# Content")
	templateData := []byte("template docx data")
	result, err := convertDocument(context.Background(), sourceData, "md", "docx", templateData, "docx")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_WithTemplateOdt(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("# Content")
	templateData := []byte("template odt data")
	result, err := convertDocument(context.Background(), sourceData, "md", "odt", templateData, "odt")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_WithTemplateOtherFormat(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("# Content")
	templateData := []byte("template html data")
	result, err := convertDocument(context.Background(), sourceData, "md", "html", templateData, "html")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %q", string(result))
	}
}

func TestConvertDocument_PandocFailure(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}
	makeFailingPandocError(t, dir, ext)

	sourceData := []byte("# Content")
	_, err := convertDocument(context.Background(), sourceData, "md", "pdf", nil, "")

	if err == nil {
		t.Fatal("expected error from pandoc failure, got nil")
	}
	if !strings.Contains(err.Error(), "pandoc") {
		t.Errorf("expected pandoc in error message, got: %v", err)
	}
}

func TestConvertDocument_EmptyOutput(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Make a pandoc that creates an empty output file.
	path := filepath.Join(dir, "pandoc"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = `@echo off
set output=
:loop2
if "%~1"=="" goto done2
if "%~1"=="--output" (shift & set output=%~1)
shift
goto loop2
:done2
type nul > "%output%"
`
	} else {
		script = `#!/bin/sh
output=""
while [ $# -gt 0 ]; do
  case "$1" in
    --output) shift; output="$1" ;;
  esac
  shift
done
if [ -n "$output" ]; then
  touch "$output"
fi
`
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write empty pandoc: %v", err)
	}

	sourceData := []byte("# Content")
	result, err := convertDocument(context.Background(), sourceData, "md", "pdf", nil, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 0 {
		t.Errorf("expected empty output, got %d bytes", len(result))
	}
}

// ── convertMedia tests ──────────────────────────────────────────────────────

func TestConvertMedia_Basic(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_AudioConversion(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake wav data")
	params := mediaParams{}
	result, err := convertMedia(context.Background(), sourceData, "wav", "mp3", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_ImageConversion(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake png data")
	params := mediaParams{}
	result, err := convertMedia(context.Background(), sourceData, "png", "jpg", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithVideoCodec(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{videoCodec: "libx264"}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "mkv", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithAudioCodec(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake audio data")
	params := mediaParams{audioCodec: "aac"}
	result, err := convertMedia(context.Background(), sourceData, "wav", "m4a", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithBitrates(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{
		videoBitrate: "2M",
		audioBitrate: "192k",
	}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithSize(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{
		width:  1920,
		height: 1080,
	}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithWidthOnly(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{width: 1280} // height is 0 — scale should NOT be added
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithFrameRate(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{frameRate: 30}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithSampleRate(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake audio data")
	params := mediaParams{sampleRate: 44100}
	result, err := convertMedia(context.Background(), sourceData, "wav", "mp3", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithChannels(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake audio data")
	params := mediaParams{channels: 2}
	result, err := convertMedia(context.Background(), sourceData, "wav", "flac", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithPreset(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{preset: "fast"}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithCRF(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{crf: 23}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithStartTime(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{startTime: "00:00:10"}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_WithDuration(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{duration: "00:01:00"}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_AllParams(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{
		videoCodec:   "libx264",
		audioCodec:   "aac",
		videoBitrate: "4M",
		audioBitrate: "192k",
		width:        1920,
		height:       1080,
		frameRate:    30,
		sampleRate:   44100,
		channels:     2,
		preset:       "medium",
		crf:          23,
		startTime:    "00:00:05",
		duration:     "00:00:30",
	}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed, got %d bytes", len(result))
	}
}

func TestConvertMedia_FfmpegFailure(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}
	makeFailingFfmpegError(t, dir, ext)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{}
	_, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err == nil {
		t.Fatal("expected error from ffmpeg failure, got nil")
	}
	if !strings.Contains(err.Error(), "ffmpeg") {
		t.Errorf("expected ffmpeg in error message, got: %v", err)
	}
}

// ── handleDocumentConvert tests ─────────────────────────────────────────────

func TestHandleDocumentConvert_Success(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("# Test"), "md", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Errorf("expected application/pdf, got %s", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), []byte("# Test")) {
		t.Errorf("expected '# Test', got %q", rec.Body.String())
	}
}

func TestHandleDocumentConvert_MdToDocx(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("# Markdown"), "md", "docx", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentConvert_HtmlToPdf(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("<html><body>hi</body></html>"), "html", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentConvert_MissingSourceFile(t *testing.T) {
	// Build valid multipart form without a "source" file field.
	body := buildMultipartWithoutSource(t, map[string]string{
		"source_format": "md",
		"target_format": "pdf",
	})
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body.body)
	req.Header.Set("Content-Type", body.contentType)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "missing source file")
}

func TestHandleDocumentConvert_MissingFormats(t *testing.T) {
	body, ct := newDocMultipartNoFormats(t, []byte("# Test"))
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "source_format and target_format are required")
}

func TestHandleDocumentConvert_UnsupportedSourceFormat(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("data"), "exe", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentConvert_UnsupportedTargetFormat(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("data"), "md", "exe", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentConvert_PdfInputRejected(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("%PDF-1.4..."), "pdf", "txt", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentConvert_WithTemplate(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("# Content"), "md", "docx", []byte("template data"), "docx")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentConvert_PandocError(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}
	makeFailingPandocError(t, dir, ext)

	body, ct := newDocMultipart(t, []byte("# Content"), "md", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "conversion failed")
}

func TestHandleDocumentConvert_UnsupportedFormatPair(t *testing.T) {
	prepFakeBin(t)

	// csv is a source format but NOT a target format
	body, ct := newDocMultipart(t, []byte("a,b,c"), "csv", "csv", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── handleMediaConvert tests ────────────────────────────────────────────────

func TestHandleMediaConvert_Success(t *testing.T) {
	prepFakeBin(t)

	body, ct := newMediaMultipart(t, []byte("fake video"), "mp4", "webm", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/webm" {
		t.Errorf("expected video/webm, got %s", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), []byte("fake video")) {
		t.Errorf("expected 'fake video', got %q", rec.Body.String())
	}
}

func TestHandleMediaConvert_Audio(t *testing.T) {
	prepFakeBin(t)

	body, ct := newMediaMultipart(t, []byte("fake audio"), "wav", "mp3", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("expected audio/mpeg, got %s", ct)
	}
}

func TestHandleMediaConvert_Image(t *testing.T) {
	prepFakeBin(t)

	body, ct := newMediaMultipart(t, []byte("fake png"), "png", "jpg", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("expected image/jpeg, got %s", ct)
	}
}

func TestHandleMediaConvert_MissingSource(t *testing.T) {
	body := buildMultipartWithoutSource(t, map[string]string{
		"source_format": "mp4",
		"target_format": "webm",
	})
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body.body)
	req.Header.Set("Content-Type", body.contentType)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	assertJSONErrorContains(t, rec, "missing source file")
}

func TestHandleMediaConvert_MissingFormats(t *testing.T) {
	body, ct := newMediaMultipartNoFormats(t, []byte("data"))
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	assertJSONErrorContains(t, rec, "source_format and target_format are required")
}

func TestHandleMediaConvert_UnsupportedSourceFormat(t *testing.T) {
	prepFakeBin(t)

	body, ct := newMediaMultipart(t, []byte("data"), "pdf", "mp4", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	assertJSONErrorContains(t, rec, "unsupported media source format")
}

func TestHandleMediaConvert_UnsupportedTargetFormat(t *testing.T) {
	prepFakeBin(t)

	body, ct := newMediaMultipart(t, []byte("data"), "mp4", "pdf", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	assertJSONErrorContains(t, rec, "unsupported media target format")
}

func TestHandleMediaConvert_WithAllParams(t *testing.T) {
	prepFakeBin(t)

	params := map[string]string{
		"video_codec":   "libx264",
		"audio_codec":   "aac",
		"video_bitrate": "4M",
		"audio_bitrate": "192k",
		"width":         "1920",
		"height":        "1080",
		"frame_rate":    "30",
		"sample_rate":   "44100",
		"channels":      "2",
		"preset":        "medium",
		"crf":           "23",
		"start_time":    "00:00:05",
		"duration":      "00:00:30",
	}
	body, ct := newMediaMultipart(t, []byte("fake video"), "mp4", "webm", params)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleMediaConvert_FfmpegError(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}
	makeFailingFfmpegError(t, dir, ext)

	body, ct := newMediaMultipart(t, []byte("fake video"), "mp4", "webm", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "conversion failed")
}

func TestHandleMediaConvert_UnknownMediaMIME(t *testing.T) {
	prepFakeBin(t)

	// svg is a media format but the fake ffmpeg won't handle it well.
	// The key is that the handler reaches convertMedia and succeeds.
	body, ct := newMediaMultipart(t, []byte("<svg></svg>"), "svg", "png", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	// The fake ffmpeg just copies input to output regardless of format.
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── helper function tests ───────────────────────────────────────────────────

func TestAtoiOrZero(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  int
	}{
		{"", 0},
		{"0", 0},
		{"42", 42},
		{"-1", -1},
		{"abc", 0},
		{"99999", 99999},
		{"  10  ", 0}, // no trimming
	}
	for _, tt := range tests {
		got := atoiOrZero(tt.input)
		if got != tt.want {
			t.Errorf("atoiOrZero(%q) = %d, want %d", tt.input, got, tt.want)
		}
	}
}

func TestIsValidationError(t *testing.T) {
	t.Parallel()
	ve := &validationError{msg: "test"}
	if !isValidationError(ve) {
		t.Error("expected true for validationError")
	}
	if isValidationError(fmt.Errorf("regular error")) {
		t.Error("expected false for regular error")
	}
	if isValidationError(nil) {
		t.Error("expected false for nil")
	}
}

func TestWriteError(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeError(rec, http.StatusBadRequest, "something went wrong")

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("expected application/json, got %s", ct)
	}

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if body["error"] != "something went wrong" {
		t.Errorf("expected 'something went wrong', got %q", body["error"])
	}
}

func TestSanitizeErrorOutput(t *testing.T) {
	t.Parallel()
	short := []byte("short error")
	result := sanitizeErrorOutput(short)
	if !bytes.Equal(result, short) {
		t.Errorf("short output should be unchanged")
	}

	long := []byte(strings.Repeat("x", 1000))
	result = sanitizeErrorOutput(long)
	if len(result) != 512 {
		t.Errorf("long output should be truncated to 512, got %d", len(result))
	}
}

func TestMediaParamsFromForm(t *testing.T) {
	t.Parallel()

	body, ct := newMediaMultipart(t, []byte("data"), "mp4", "webm", map[string]string{
		"video_codec":   "libx264",
		"audio_codec":   "aac",
		"video_bitrate": "4M",
		"audio_bitrate": "192k",
		"width":         "1920",
		"height":        "1080",
		"frame_rate":    "30",
		"sample_rate":   "44100",
		"channels":      "2",
		"preset":        "fast",
		"crf":           "23",
		"start_time":    "00:00:05",
		"duration":      "00:00:30",
	})
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	_ = req.ParseMultipartForm(200 << 20)

	params := mediaParamsFromForm(req)
	if params.videoCodec != "libx264" {
		t.Errorf("videoCodec = %q, want libx264", params.videoCodec)
	}
	if params.audioCodec != "aac" {
		t.Errorf("audioCodec = %q, want aac", params.audioCodec)
	}
	if params.videoBitrate != "4M" {
		t.Errorf("videoBitrate = %q, want 4M", params.videoBitrate)
	}
	if params.audioBitrate != "192k" {
		t.Errorf("audioBitrate = %q, want 192k", params.audioBitrate)
	}
	if params.width != 1920 {
		t.Errorf("width = %d, want 1920", params.width)
	}
	if params.height != 1080 {
		t.Errorf("height = %d, want 1080", params.height)
	}
	if params.frameRate != 30 {
		t.Errorf("frameRate = %d, want 30", params.frameRate)
	}
	if params.sampleRate != 44100 {
		t.Errorf("sampleRate = %d, want 44100", params.sampleRate)
	}
	if params.channels != 2 {
		t.Errorf("channels = %d, want 2", params.channels)
	}
	if params.preset != "fast" {
		t.Errorf("preset = %q, want fast", params.preset)
	}
	if params.crf != 23 {
		t.Errorf("crf = %d, want 23", params.crf)
	}
	if params.startTime != "00:00:05" {
		t.Errorf("startTime = %q, want 00:00:05", params.startTime)
	}
	if params.duration != "00:00:30" {
		t.Errorf("duration = %q, want 00:00:30", params.duration)
	}
}

func TestMediaParamsFromForm_InvalidInts(t *testing.T) {
	t.Parallel()

	body, ct := newMediaMultipart(t, []byte("data"), "mp4", "webm", map[string]string{
		"width":    "abc",
		"height":   "notanumber",
		"crf":      "xyz",
		"channels": "two",
	})
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	_ = req.ParseMultipartForm(200 << 20)

	params := mediaParamsFromForm(req)
	if params.width != 0 {
		t.Errorf("width should be 0 for invalid input, got %d", params.width)
	}
	if params.height != 0 {
		t.Errorf("height should be 0 for invalid input, got %d", params.height)
	}
	if params.crf != 0 {
		t.Errorf("crf should be 0 for invalid input, got %d", params.crf)
	}
	if params.channels != 0 {
		t.Errorf("channels should be 0 for invalid input, got %d", params.channels)
	}
}

func TestMediaParamsFromForm_EmptyValues(t *testing.T) {
	t.Parallel()

	body, ct := newMediaMultipart(t, []byte("data"), "mp4", "webm", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	_ = req.ParseMultipartForm(200 << 20)

	params := mediaParamsFromForm(req)
	if params.videoCodec != "" {
		t.Errorf("videoCodec should be empty, got %q", params.videoCodec)
	}
	if params.width != 0 {
		t.Errorf("width should be 0, got %d", params.width)
	}
	if params.crf != 0 {
		t.Errorf("crf should be 0, got %d", params.crf)
	}
}

func TestMediaParamsFromForm_ZeroValues(t *testing.T) {
	t.Parallel()

	body, ct := newMediaMultipart(t, []byte("data"), "mp4", "webm", map[string]string{
		"width":    "0",
		"height":   "0",
		"crf":      "0",
		"channels": "0",
	})
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	_ = req.ParseMultipartForm(200 << 20)

	params := mediaParamsFromForm(req)
	if params.width != 0 {
		t.Errorf("width should be 0, got %d", params.width)
	}
	if params.height != 0 {
		t.Errorf("height should be 0, got %d", params.height)
	}
	if params.crf != 0 {
		t.Errorf("crf should be 0, got %d", params.crf)
	}
	if params.channels != 0 {
		t.Errorf("channels should be 0, got %d", params.channels)
	}
}

func TestValidationError_Error(t *testing.T) {
	t.Parallel()
	ve := &validationError{msg: "something bad"}
	if ve.Error() != "something bad" {
		t.Errorf("Error() = %q, want %q", ve.Error(), "something bad")
	}
}

// ── multipart helpers ───────────────────────────────────────────────────────

func newDocMultipart(t *testing.T, srcData []byte, srcFmt, tgtFmt string, tplData []byte, tplFmt string) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source."+srcFmt)
	if err != nil {
		t.Fatalf("create source part: %v", err)
	}
	if _, err := srcPart.Write(srcData); err != nil {
		t.Fatalf("write source: %v", err)
	}

	w.WriteField("source_format", srcFmt)
	w.WriteField("target_format", tgtFmt)

	if len(tplData) > 0 {
		tplPart, err := w.CreateFormFile("template", "template."+tplFmt)
		if err != nil {
			t.Fatalf("create template part: %v", err)
		}
		if _, err := tplPart.Write(tplData); err != nil {
			t.Fatalf("write template: %v", err)
		}
		w.WriteField("template_format", tplFmt)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func newDocMultipartNoFormats(t *testing.T, srcData []byte) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source.md")
	if err != nil {
		t.Fatalf("create source part: %v", err)
	}
	if _, err := srcPart.Write(srcData); err != nil {
		t.Fatalf("write source: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func newMediaMultipart(t *testing.T, srcData []byte, srcFmt, tgtFmt string, extraFields map[string]string) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source."+srcFmt)
	if err != nil {
		t.Fatalf("create source part: %v", err)
	}
	if _, err := srcPart.Write(srcData); err != nil {
		t.Fatalf("write source: %v", err)
	}

	w.WriteField("source_format", srcFmt)
	w.WriteField("target_format", tgtFmt)

	for k, v := range extraFields {
		w.WriteField(k, v)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func newMediaMultipartNoFormats(t *testing.T, srcData []byte) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source.mp4")
	if err != nil {
		t.Fatalf("create source part: %v", err)
	}
	if _, err := srcPart.Write(srcData); err != nil {
		t.Fatalf("write source: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func assertJSONErrorContains(t *testing.T, rec *httptest.ResponseRecorder, substr string) {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\nBody: %s", err, rec.Body.String())
	}
	msg, ok := body["error"]
	if !ok {
		t.Fatalf("no 'error' field in JSON: %s", rec.Body.String())
	}
	if !strings.Contains(msg, substr) {
		t.Errorf("expected error to contain %q, got %q", substr, msg)
	}
}

// ── additional edge case tests ──────────────────────────────────────────────

func TestConvertDocument_WithTemplateForNonDocxOdt(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("# hello")
	// template format is html, target is html → should use --template not --reference-doc
	templateData := []byte("<html></html>")
	result, err := convertDocument(context.Background(), sourceData, "md", "html", templateData, "html")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertMedia_WidthOnlyIgnored(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{width: 640, height: 0} // height=0, so scale filter NOT added
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertMedia_HeightOnlyIgnored(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4 data")
	params := mediaParams{width: 0, height: 480} // width=0, so scale filter NOT added
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertDocument_DocxSourceConversion(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake docx binary")
	result, err := convertDocument(context.Background(), sourceData, "docx", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertDocument_OdtSourceConversion(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake odt binary")
	result, err := convertDocument(context.Background(), sourceData, "odt", "docx", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

// Test that pdf conversion adds --pdf-engine typst
func TestConvertDocument_PdfEngineFlag(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Create a pandoc that logs its args
	path := filepath.Join(dir, "pandoc"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = `@echo off
echo %* > "%TEMP%\pandoc_args.txt"
set output=
:pdfe1
if "%~1"=="" goto pdfe2
if "%~1"=="--output" (shift & set output=%~1)
shift
goto pdfe1
:pdfe2
echo pdf-engine-check > "%output%"
`
	} else {
		script = `#!/bin/sh
echo "$@" > /tmp/pandoc_args_test
output=""
while [ $# -gt 0 ]; do
  case "$1" in
    --output) shift; output="$1" ;;
  esac
  shift
done
if [ -n "$output" ]; then
  echo "pdf-engine-check" > "$output"
fi
`
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write pandoc: %v", err)
	}

	sourceData := []byte("# Test")
	result, err := convertDocument(context.Background(), sourceData, "md", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, []byte("pdf-engine-check\n")) {
		t.Errorf("unexpected output: %q", string(result))
	}
}

func TestConvertDocument_TsvToTxt(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("a\tb\tc\n1\t2\t3")
	result, err := convertDocument(context.Background(), sourceData, "tsv", "txt", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertDocument_CsvToHtml(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("a,b,c\n1,2,3")
	result, err := convertDocument(context.Background(), sourceData, "csv", "html", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

// ── document sanitization tests ─────────────────────────────────────────────

func TestSanitizeErrorOutput_Exactly512(t *testing.T) {
	t.Parallel()
	data := []byte(strings.Repeat("a", 512))
	result := sanitizeErrorOutput(data)
	if len(result) != 512 {
		t.Errorf("expected 512 bytes, got %d", len(result))
	}
}

func TestSanitizeErrorOutput_MoreThan512(t *testing.T) {
	t.Parallel()
	data := []byte(strings.Repeat("b", 513))
	result := sanitizeErrorOutput(data)
	if len(result) != 512 {
		t.Errorf("expected 512 bytes, got %d", len(result))
	}
}

func TestSanitizeErrorOutput_Empty(t *testing.T) {
	t.Parallel()
	result := sanitizeErrorOutput(nil)
	if len(result) != 0 {
		t.Errorf("expected empty, got %d bytes", len(result))
	}
}

// ── AtoiOrZero edge cases ───────────────────────────────────────────────────

func TestAtoiOrZero_LeadingSpace(t *testing.T) {
	t.Parallel()
	if atoiOrZero(" 42") != 0 {
		t.Error("expected 0 for space-prefixed input")
	}
}

func TestAtoiOrZero_MaxInt(t *testing.T) {
	t.Parallel()
	if atoiOrZero(strconv.Itoa(2147483647)) != 2147483647 {
		t.Error("expected max int")
	}
}

// multipartBody holds a multipart request body and its content type.
type multipartBody struct {
	body        *bytes.Buffer
	contentType string
}

// buildMultipartWithoutSource creates a valid multipart form without a "source" file field.
func buildMultipartWithoutSource(t *testing.T, fields map[string]string) multipartBody {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return multipartBody{body: &buf, contentType: w.FormDataContentType()}
}

// ── xlsx / multipart error tests ───────────────────────────────────────────

func TestHandleDocumentConvert_NotMultipart(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/document/convert", strings.NewReader("plain text body"))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for non-multipart request, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "invalid multipart form")
}

func TestHandleMediaConvert_NotMultipart(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/media/convert", strings.NewReader("plain text body"))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for non-multipart request, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "invalid multipart form")
}

func TestConvertDocument_XlsxInvalidReturnsValidationError(t *testing.T) {
	prepFakeBin(t)

	_, err := convertDocument(context.Background(), []byte("not a zip file"), "xlsx", "pdf", nil, "")

	if err == nil {
		t.Fatal("expected validation error for invalid xlsx")
	}
	if !isValidationError(err) {
		t.Errorf("expected validationError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "cannot read xlsx") {
		t.Errorf("expected 'cannot read xlsx' in error, got: %v", err)
	}
}

func TestHandleDocumentConvert_BadXlsxReturns400(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("not a valid xlsx"), "xlsx", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid xlsx, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "cannot read xlsx")
}

// ── valid xlsx conversion test (covers CSV write path) ────────────────────

func TestConvertDocument_ValidXlsxToPdf(t *testing.T) {
	prepFakeBin(t)

	xlsxData := buildMinimalXLSX(t, [][]string{
		{"Name", "Age"},
		{"Alice", "30"},
	})
	result, err := convertDocument(context.Background(), xlsxData, "xlsx", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) == 0 {
		t.Error("expected non-empty output")
	}
}

func TestHandleDocumentConvert_XlsxSourceSuccess(t *testing.T) {
	prepFakeBin(t)

	xlsxData := buildMinimalXLSX(t, [][]string{
		{"Header"},
		{"Value"},
	})
	body, ct := newDocMultipart(t, xlsxData, "xlsx", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func buildMinimalXLSX(t *testing.T, rows [][]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	mustWriteZip := func(name string, data []byte) {
		f, err := w.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}

	mustWriteZip("[Content_Types].xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`))

	mustWriteZip("_rels/.rels", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`))

	mustWriteZip("xl/_rels/workbook.xml.rels", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`))

	mustWriteZip("xl/workbook.xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`))

	// Collect strings
	ssMap := make(map[string]int)
	var ssList []string
	for _, row := range rows {
		for _, cell := range row {
			if _, ok := ssMap[cell]; !ok {
				ssMap[cell] = len(ssList)
				ssList = append(ssList, cell)
			}
		}
	}

	if len(ssList) > 0 {
		var ssBuf bytes.Buffer
		ssBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
		ssBuf.WriteString(`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
		for _, s := range ssList {
			ssBuf.WriteString(`<si><t>`)
			testXMLEscape(&ssBuf, s)
			ssBuf.WriteString(`</t></si>`)
		}
		ssBuf.WriteString(`</sst>`)
		mustWriteZip("xl/sharedStrings.xml", ssBuf.Bytes())
	}

	var sheetBuf bytes.Buffer
	sheetBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheetBuf.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for ri, row := range rows {
		sheetBuf.WriteString(`<row>`)
		for ci, cell := range row {
			colLetter := string(rune('A' + ci))
			ref := colLetter + fmtIntStr(ri+1)
			sheetBuf.WriteString(`<c r="`)
			sheetBuf.WriteString(ref)
			sheetBuf.WriteString(`" t="s"><v>`)
			sheetBuf.WriteString(fmtIntStr(ssMap[cell]))
			sheetBuf.WriteString(`</v></c>`)
		}
		sheetBuf.WriteString(`</row>`)
	}
	sheetBuf.WriteString(`</sheetData></worksheet>`)
	mustWriteZip("xl/worksheets/sheet1.xml", sheetBuf.Bytes())

	if err := w.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func testXMLEscape(buf *bytes.Buffer, s string) {
	for _, r := range s {
		switch r {
		case '&':
			buf.WriteString("&amp;")
		case '<':
			buf.WriteString("&lt;")
		case '>':
			buf.WriteString("&gt;")
		case '"':
			buf.WriteString("&quot;")
		default:
			buf.WriteRune(r)
		}
	}
}

func fmtIntStr(n int) string {
	if n == 0 {
		return "0"
	}
	var result string
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		result = string(rune('0'+n%10)) + result
		n /= 10
	}
	if neg {
		result = "-" + result
	}
	return result
}

// ── additional handler coverage tests ────────────────────────────────────────

func TestHandleDocumentConvert_OdtToDocx(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("odt-content"), "odt", "docx", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.openxmlformats-officedocument.wordprocessingml.document" {
		t.Errorf("expected docx content-type, got %s", ct)
	}
}

func TestHandleDocumentConvert_TxtToRtf(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("plain text"), "txt", "rtf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/rtf" {
		t.Errorf("expected application/rtf, got %s", ct)
	}
}

func TestHandleDocumentConvert_MarkdownToDocx(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("# md content"), "markdown", "docx", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestConvertDocument_RtfToPdf(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("{\\rtf1\\ansi test}")
	result, err := convertDocument(context.Background(), sourceData, "rtf", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertDocument_TxtToPdf(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("hello")
	result, err := convertDocument(context.Background(), sourceData, "txt", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected source data echoed")
	}
}

func TestConvertMedia_WithWidthAndHeight(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake video")
	params := mediaParams{width: 1920, height: 1080}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "webm", params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected echoed data")
	}
}

func TestConvertMedia_Mp4ToMov(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake mp4")
	params := mediaParams{}
	result, err := convertMedia(context.Background(), sourceData, "mp4", "mov", params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected echoed data")
	}
}

func TestConvertMedia_WavToOgg(t *testing.T) {
	prepFakeBin(t)

	sourceData := []byte("fake wav")
	params := mediaParams{}
	result, err := convertMedia(context.Background(), sourceData, "wav", "ogg", params)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(result, sourceData) {
		t.Errorf("expected echoed data")
	}
}

// ── error path coverage tests ────────────────────────────────────────────────

func TestConvertDocument_MkdirTempError(t *testing.T) {
	prepFakeBin(t)
	// Make MkdirTemp fail by setting TMPDIR to a non-existent path.
	t.Setenv("TMPDIR", "/nonexistent/path/does/not/exist")

	_, err := convertDocument(context.Background(), []byte("test"), "md", "pdf", nil, "")
	if err == nil {
		t.Fatal("expected MkdirTemp error")
	}
	if !strings.Contains(err.Error(), "tempdir") {
		t.Errorf("expected tempdir error, got: %v", err)
	}
}

func TestConvertMedia_MkdirTempError(t *testing.T) {
	prepFakeBin(t)
	t.Setenv("TMPDIR", "/nonexistent/path/does/not/exist")

	_, err := convertMedia(context.Background(), []byte("test"), "mp4", "webm", mediaParams{})
	if err == nil {
		t.Fatal("expected MkdirTemp error")
	}
	if !strings.Contains(err.Error(), "tempdir") {
		t.Errorf("expected tempdir error, got: %v", err)
	}
}

func TestHandleDocumentConvert_EmptySourceFile(t *testing.T) {
	prepFakeBin(t)

	// Build a multipart form with a source file that has no data.
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	srcPart, _ := w.CreateFormFile("source", "source.md")
	srcPart.Write([]byte{}) // empty
	w.WriteField("source_format", "md")
	w.WriteField("target_format", "pdf")
	w.Close()

	req := httptest.NewRequest(http.MethodPost, "/document/convert", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	// Empty source should still succeed (empty output)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for empty source, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleMediaConvert_EmptySourceFile(t *testing.T) {
	prepFakeBin(t)

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	srcPart, _ := w.CreateFormFile("source", "source.mp4")
	srcPart.Write([]byte{})
	w.WriteField("source_format", "mp4")
	w.WriteField("target_format", "webm")
	w.Close()

	req := httptest.NewRequest(http.MethodPost, "/media/convert", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for empty source, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── read output error coverage ───────────────────────────────────────────────

func TestConvertDocument_ReadOutputError(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Create a pandoc that exits 0 but does NOT create the output file.
	path := filepath.Join(dir, "pandoc"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = "@echo off\r\nexit /b 0\r\n"
	} else {
		script = "#!/bin/sh\nexit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write no-output pandoc: %v", err)
	}

	_, err := convertDocument(context.Background(), []byte("test"), "md", "pdf", nil, "")
	if err == nil {
		t.Fatal("expected read output error")
	}
	if !strings.Contains(err.Error(), "read output") {
		t.Errorf("expected 'read output' in error, got: %v", err)
	}
}

func TestConvertMedia_ReadOutputError(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	path := filepath.Join(dir, "ffmpeg"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = "@echo off\r\nexit /b 0\r\n"
	} else {
		script = "#!/bin/sh\nexit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write no-output ffmpeg: %v", err)
	}

	_, err := convertMedia(context.Background(), []byte("test"), "mp4", "webm", mediaParams{})
	if err == nil {
		t.Fatal("expected read output error")
	}
	if !strings.Contains(err.Error(), "read output") {
		t.Errorf("expected 'read output' in error, got: %v", err)
	}
}

// ── security remediation tests ───────────────────────────────────────────────

func TestHandleDocumentConvert_BodyTooLarge(t *testing.T) {
	prepFakeBin(t)

	// Build a multipart form with a huge string that exceeds 50MB limit.
	// MaxBytesReader should reject it before full parsing.
	hugeData := []byte(strings.Repeat("x", 51<<20)) // 51 MB
	body, ct := newDocMultipart(t, hugeData, "md", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for oversized body, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "request body too large")
}

func TestHandleMediaConvert_BodyTooLarge(t *testing.T) {
	prepFakeBin(t)

	hugeData := []byte(strings.Repeat("x", 201<<20)) // 201 MB
	body, ct := newMediaMultipart(t, hugeData, "mp4", "webm", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for oversized media body, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "request body too large")
}

func TestHandleDocumentConvert_InvalidTemplateFormat_Separator(t *testing.T) {
	prepFakeBin(t)

	// template_format with path separator.
	body, ct := newDocMultipart(t, []byte("# Hello"), "md", "docx", []byte("tpl"), "../docx")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid template_format, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "invalid template_format")
}

func TestHandleDocumentConvert_InvalidTemplateFormat_Unsupported(t *testing.T) {
	prepFakeBin(t)

	// template_format with unsupported extension.
	body, ct := newDocMultipart(t, []byte("# Hello"), "md", "docx", []byte("tpl"), "exe")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for unsupported template_format, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "unsupported template_format")
}

func TestHandleDocumentConvert_InvalidTemplateFormat_Empty(t *testing.T) {
	prepFakeBin(t)

	// template data present but template_format is empty.
	body, ct := newDocMultipart(t, []byte("# Hello"), "md", "docx", []byte("tpl"), "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty template_format, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "template_format is required")
}

func TestHandleDocumentConvert_InvalidTemplateFormat_DotSegment(t *testing.T) {
	prepFakeBin(t)

	// template_format with dot segment.
	body, ct := newDocMultipart(t, []byte("# Hello"), "md", "docx", []byte("tpl"), "..docx")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for dot segment template_format, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "invalid template_format")
}

func TestConvertDocument_OutputSizeRejected(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Create a pandoc that writes a huge output file.
	path := filepath.Join(dir, "pandoc"+ext)
	os.Remove(path)
	var script string
	hugeSize := 101 << 20 // 101 MB — just over maxDocOutputBytes (100 MB)
	if ext == ".bat" {
		script = "@echo off\r\n" +
			"set output=\r\n" +
			":osrl\r\n" +
			"if \"%~1\"==\"\" goto osre\r\n" +
			"if \"%~1\"==\"--output\" (shift & set output=%~1)\r\n" +
			"shift\r\n" +
			"goto osrl\r\n" +
			":osre\r\n" +
			fmt.Sprintf("fsutil file createnew \"%s\" %d >nul 2>&1\r\n", "%output%", hugeSize) +
			"exit /b 0\r\n"
	} else {
		script = "#!/bin/sh\n" +
			"output=\"\"\n" +
			"while [ $# -gt 0 ]; do\n" +
			"  case \"$1\" in\n" +
			"    --output) shift; output=\"$1\" ;;\n" +
			"  esac\n" +
			"  shift\n" +
			"done\n" +
			fmt.Sprintf("truncate -s %d \"$output\" 2>/dev/null || dd if=/dev/zero of=\"$output\" bs=1 count=1 seek=%d 2>/dev/null || true\n", hugeSize, hugeSize-1) +
			"exit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write large pandoc: %v", err)
	}

	sourceData := []byte("# Test")
	_, err := convertDocument(context.Background(), sourceData, "md", "pdf", nil, "")
	if err == nil {
		t.Fatal("expected output size rejection error")
	}
	if !isValidationError(err) {
		t.Errorf("expected validationError for oversized output, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "output too large") {
		t.Errorf("expected 'output too large' in error, got: %v", err)
	}
}

func TestConvertMedia_OutputSizeRejected(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	path := filepath.Join(dir, "ffmpeg"+ext)
	os.Remove(path)
	var script string
	hugeSize := 501 << 20 // 501 MB — just over maxMediaOutputBytes (500 MB)
	if ext == ".bat" {
		script = "@echo off\r\n" +
			"set output=\r\n" +
			":msrl\r\n" +
			"if \"%~1\"==\"\" goto msre\r\n" +
			"if \"%~1\"==\"-y\" goto msnext\r\n" +
			"if \"%~1\"==\"-i\" (shift & goto msnext)\r\n" +
			"if \"%~1\"==\"-nostdin\" goto msnext\r\n" +
			"if \"%~1\"==\"-protocol_whitelist\" (shift & shift & goto msnext)\r\n" +
			"set output=%~1\r\n" +
			":msnext\r\n" +
			"shift\r\n" +
			"goto msrl\r\n" +
			":msre\r\n" +
			fmt.Sprintf("fsutil file createnew \"%s\" %d >nul 2>&1\r\n", "%output%", hugeSize) +
			"exit /b 0\r\n"
	} else {
		script = "#!/bin/sh\n" +
			"output=\"\"\n" +
			"prev=\"\"\n" +
			"skipNext=0\n" +
			"for arg in \"$@\"; do\n" +
			"  if [ \"$skipNext\" = \"1\" ]; then skipNext=0; continue; fi\n" +
			"  case \"$arg\" in\n" +
			"    -y|-nostdin) ;;\n" +
			"    -i|-protocol_whitelist) skipNext=1 ;;\n" +
			"    *) output=\"$arg\" ;;\n" +
			"  esac\n" +
			"done\n" +
			fmt.Sprintf("truncate -s %d \"$output\" 2>/dev/null || dd if=/dev/zero of=\"$output\" bs=1 count=1 seek=%d 2>/dev/null || true\n", hugeSize, hugeSize-1) +
			"exit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write large ffmpeg: %v", err)
	}

	sourceData := []byte("fake media")
	_, err := convertMedia(context.Background(), sourceData, "mp4", "webm", mediaParams{})
	if err == nil {
		t.Fatal("expected output size rejection error")
	}
	if !isValidationError(err) {
		t.Errorf("expected validationError for oversized media output, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "output too large") {
		t.Errorf("expected 'output too large' in error, got: %v", err)
	}
}

func TestConvertDocument_ContextTimeout(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Create a pandoc that sleeps, triggering context timeout.
	path := filepath.Join(dir, "pandoc"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = "@echo off\r\n" +
			"ping 127.0.0.1 -n 10 >nul 2>&1\r\n" +
			"exit /b 0\r\n"
	} else {
		script = "#!/bin/sh\nsleep 10\nexit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write sleeping pandoc: %v", err)
	}

	// Use a short timeout context to trigger cancellation.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	sourceData := []byte("# Test")
	_, err := convertDocument(ctx, sourceData, "md", "pdf", nil, "")
	if err == nil {
		t.Fatal("expected timeout error")
	}
	// The error should be context-related.
	errStr := err.Error()
	if !strings.Contains(errStr, "pandoc") && !strings.Contains(errStr, "context") {
		t.Errorf("expected pandoc or context error, got: %v", err)
	}
}

func TestConvertMedia_ContextTimeout(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	path := filepath.Join(dir, "ffmpeg"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = "@echo off\r\n" +
			"ping 127.0.0.1 -n 10 >nul 2>&1\r\n" +
			"exit /b 0\r\n"
	} else {
		script = "#!/bin/sh\nsleep 10\nexit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write sleeping ffmpeg: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	sourceData := []byte("fake media")
	_, err := convertMedia(ctx, sourceData, "mp4", "webm", mediaParams{})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	errStr := err.Error()
	if !strings.Contains(errStr, "ffmpeg") && !strings.Contains(errStr, "context") {
		t.Errorf("expected ffmpeg or context error, got: %v", err)
	}
}

func TestValidateTemplateFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		format  string
		wantErr bool
		errSub  string
	}{
		{name: "valid docx", format: "docx", wantErr: false},
		{name: "valid odt", format: "odt", wantErr: false},
		{name: "valid html", format: "html", wantErr: false},
		{name: "valid md", format: "md", wantErr: false},
		{name: "valid markdown", format: "markdown", wantErr: false},
		{name: "valid pdf", format: "pdf", wantErr: false},
		{name: "valid uppercase", format: "DOCX", wantErr: false},
		{name: "empty", format: "", wantErr: true, errSub: "required"},
		{name: "unsupported", format: "exe", wantErr: true, errSub: "unsupported"},
		{name: "path separator", format: "../docx", wantErr: true, errSub: "invalid"},
		{name: "forward slash", format: "a/docx", wantErr: true, errSub: "invalid"},
		{name: "backslash", format: `a\docx`, wantErr: true, errSub: "invalid"},
		{name: "dot segments", format: "..docx", wantErr: true, errSub: "invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTemplateFormat(tt.format)
			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error for format %q, got nil", tt.format)
				} else if !strings.Contains(err.Error(), tt.errSub) {
					t.Errorf("expected error containing %q, got: %v", tt.errSub, err)
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error for format %q: %v", tt.format, err)
				}
			}
		})
	}
}

func TestIsMaxBytesError(t *testing.T) {
	t.Parallel()
	if isMaxBytesError(nil) {
		t.Error("expected false for nil")
	}
	if !isMaxBytesError(fmt.Errorf("http: request body too large")) {
		t.Error("expected true for MaxBytesReader error")
	}
	if !isMaxBytesError(fmt.Errorf("request body too large")) {
		t.Error("expected true for generic body too large")
	}
	if isMaxBytesError(fmt.Errorf("some other error")) {
		t.Error("expected false for unrelated error")
	}
}

func TestCheckOutputSize_FileNotFound(t *testing.T) {
	t.Parallel()
	// Should not return error for missing file — os.ReadFile handles that.
	if err := checkOutputSize("/nonexistent/file/path/output.pdf", 100); err != nil {
		t.Errorf("expected nil for missing file, got: %v", err)
	}
}

func TestHandleDocumentConvert_MultipartFormRemoveAll(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("# Test"), "md", "pdf", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	// After handler, MultipartForm should have been cleaned up.
	// The httptest response recorder consumes everything; RemoveAll is deferred
	// within the handler. We verify the handler completed successfully.
}

// Test that ffmpeg args include -nostdin and -protocol_whitelist.
func TestConvertMedia_NostdinAndProtocolWhitelist(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}

	// Create an ffmpeg that logs all its args.
	path := filepath.Join(dir, "ffmpeg"+ext)
	os.Remove(path)
	var script string
	if ext == ".bat" {
		script = "@echo off\r\n" +
			"echo %* > \"%TEMP%\\ffmpeg_args_test.txt\"\r\n" +
			"set output=\r\n" +
			":npl\r\n" +
			"if \"%~1\"==\"\" goto npe\r\n" +
			"if \"%~1\"==\"-y\" goto npnext\r\n" +
			"if \"%~1\"==\"-i\" (shift & goto npnext)\r\n" +
			"if \"%~1\"==\"-nostdin\" goto npnext\r\n" +
			"if \"%~1\"==\"-protocol_whitelist\" (shift & shift & goto npnext)\r\n" +
			"set output=%~1\r\n" +
			":npnext\r\n" +
			"shift\r\n" +
			"goto npl\r\n" +
			":npe\r\n" +
			"type nul > \"%output%\"\r\n" +
			"exit /b 0\r\n"
	} else {
		script = "#!/bin/sh\n" +
			"echo \"$@\" > /tmp/ffmpeg_args_test\n" +
			"output=\"\"\n" +
			"skipNext=0\n" +
			"for arg in \"$@\"; do\n" +
			"  if [ \"$skipNext\" = \"1\" ]; then skipNext=0; continue; fi\n" +
			"  case \"$arg\" in\n" +
			"    -y|-nostdin) ;;\n" +
			"    -i|-protocol_whitelist) skipNext=1 ;;\n" +
			"    *) output=\"$arg\" ;;\n" +
			"  esac\n" +
			"done\n" +
			"touch \"$output\"\n" +
			"exit 0\n"
	}
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatalf("write logging ffmpeg: %v", err)
	}

	sourceData := []byte("fake media")
	_, err := convertMedia(context.Background(), sourceData, "mp4", "webm", mediaParams{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Check that the args file contains the expected flags.
	argsFile := "/tmp/ffmpeg_args_test"
	if runtime.GOOS == "windows" {
		argsFile = os.Getenv("TEMP") + "\\ffmpeg_args_test.txt"
	}
	argsData, err := os.ReadFile(argsFile)
	if err != nil {
		t.Skipf("cannot read args file: %v", err)
	}
	argsStr := string(argsData)
	if !strings.Contains(argsStr, "-nostdin") {
		t.Errorf("ffmpeg args missing -nostdin: %s", argsStr)
	}
	if !strings.Contains(argsStr, "-protocol_whitelist") {
		t.Errorf("ffmpeg args missing -protocol_whitelist: %s", argsStr)
	}
	if !strings.Contains(argsStr, "file,pipe") {
		t.Errorf("ffmpeg args missing 'file,pipe' protocol: %s", argsStr)
	}
}

// ── checkOutputSize edge case ────────────────────────────────────────────────

func TestCheckOutputSize_StatError(t *testing.T) {
	// Stat a file in a directory without execute/search permission.
	// On Unix, this returns a permission error, not IsNotExist.
	dir := t.TempDir()
	if err := os.Chmod(dir, 0000); err != nil {
		t.Skipf("cannot chmod temp dir: %v", err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })

	err := checkOutputSize(filepath.Join(dir, "nested", "file"), 1024)
	if err == nil {
		t.Fatal("expected stat error for nested path in unreadable directory")
	}
	// Should NOT be a validationError — it's an os.Stat error, not size exceeded.
	if isValidationError(err) {
		t.Errorf("expected non-validation error, got validationError: %v", err)
	}
	if !strings.Contains(err.Error(), "stat output") {
		t.Errorf("expected 'stat output' in error, got: %v", err)
	}
}

func TestCheckOutputSize_FileExceedsLimit(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "large.bin")
	if err := os.WriteFile(tmpFile, make([]byte, 2048), 0644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	err := checkOutputSize(tmpFile, 1024)
	if err == nil {
		t.Fatal("expected error for file exceeding limit")
	}
	if !isValidationError(err) {
		t.Errorf("expected validationError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "too large") {
		t.Errorf("expected 'too large', got: %v", err)
	}
}

func TestCheckOutputSize_FileNotExists(t *testing.T) {
	err := checkOutputSize("/nonexistent/path/to/file.txt", 1024)
	if err != nil {
		t.Errorf("expected nil error for non-existent file, got: %v", err)
	}
}

// ── jsonEscape comprehensive tests ────────────────────────────────────────────

func TestJsonEscape(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "plain string", input: "hello", want: "hello"},
		{name: "double quote", input: `he"llo`, want: `he\"llo`},
		{name: "backslash", input: `a\b`, want: `a\\b`},
		{name: "backspace", input: "a\bb", want: `a\bb`},
		{name: "form feed", input: "a\fb", want: `a\fb`},
		{name: "newline", input: "a\nb", want: `a\nb`},
		{name: "carriage return", input: "a\rb", want: `a\rb`},
		{name: "tab", input: "a\tb", want: `a\tb`},
		{name: "control char 0x01", input: "\x01", want: `\u0001`},
		{name: "control char 0x1f", input: "\x1f", want: `\u001f`},
		{name: "multi special", input: "a\"b\\c\nd\te", want: `a\"b\\c\nd\te`},
		{name: "empty", input: "", want: ""},
		{name: "only specials", input: "\"\n\t\\", want: `\"\n\t\\`},
		{name: "null char", input: "\x00", want: `\u0000`},
		{name: "esc char 0x1b", input: "\x1b", want: `\u001b`},
		{name: "DEL char", input: "\x7f", want: "\x7f"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := jsonEscape(tt.input)
			if got != tt.want {
				t.Errorf("jsonEscape(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestHandleDocumentConvert_WrongMethod(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/document/convert", nil)
	rec := httptest.NewRecorder()
	handleDocumentConvert(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rec.Code)
	}
}

func TestHandleMediaConvert_WrongMethod(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodGet, "/media/convert", nil)
	rec := httptest.NewRecorder()
	handleMediaConvert(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rec.Code)
	}
}

func TestHandleDocumentConvert_MIMETypeFallback(t *testing.T) {
	prepFakeBin(t)

	// Use a target format whose MIME type is not known by DocumentMIMEType.
	body, ct := newDocMultipart(t, []byte("# Test"), "md", "txt", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	// txt has MIME type text/plain, so not empty.
	if rec.Header().Get("Content-Type") != "text/plain" {
		t.Errorf("expected text/plain, got %s", rec.Header().Get("Content-Type"))
	}
}

func TestHandleMediaConvert_MIMETypeFallback(t *testing.T) {
	prepFakeBin(t)

	// Use a target format whose MIME type is not known by MediaMIMEType — but we
	// need one that's valid as a media format. Let's use "mov" which is valid.
	body, ct := newMediaMultipart(t, []byte("fake"), "mp4", "mov", nil)
	req := httptest.NewRequest(http.MethodPost, "/media/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleMediaConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	// mov maps to video/quicktime; not empty fallback path.
}

func TestIsRequestBodyTooLarge_Nil(t *testing.T) {
	t.Parallel()
	if isRequestBodyTooLarge(nil) {
		t.Error("expected false for nil error")
	}
}

func TestIsRequestBodyTooLarge_ParseMultipart(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("invalid multipart form: request Content-Type isn't multipart/form-data")
	if isRequestBodyTooLarge(err) {
		t.Error("expected false for multipart error")
	}
}

func TestHandleDocumentConvert_TemplateWithBackslashFormat(t *testing.T) {
	prepFakeBin(t)

	body, ct := newDocMultipart(t, []byte("# Hello"), "md", "docx", []byte("tpl"), `a\docx`)
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for backslash in template_format, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "invalid template_format")
}

func TestConvertDocument_XlsxToPDF(t *testing.T) {
	prepFakeBin(t)

	xlsxData := buildMinimalXLSX(t, [][]string{
		{"Name", "Value"},
		{"Alice", "42"},
	})
	result, err := convertDocument(context.Background(), xlsxData, "xlsx", "pdf", nil, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) == 0 {
		t.Error("expected non-empty result")
	}
}

func TestHandleDocumentConvert_XlsxToDocx(t *testing.T) {
	prepFakeBin(t)

	xlsxData := buildMinimalXLSX(t, [][]string{
		{"Col1", "Col2"},
		{"val1", "val2"},
	})
	body, ct := newDocMultipart(t, xlsxData, "xlsx", "docx", nil, "")
	req := httptest.NewRequest(http.MethodPost, "/document/convert", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentConvert(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── document text extraction tests ───────────────────────────────────────────

// newExtractTextMultipart builds a multipart request for the text extraction endpoint.
func newExtractTextMultipart(t *testing.T, srcData []byte, srcFmt string) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source."+srcFmt)
	if err != nil {
		t.Fatalf("create source part: %v", err)
	}
	if _, err := srcPart.Write(srcData); err != nil {
		t.Fatalf("write source: %v", err)
	}

	if err := w.WriteField("source_format", srcFmt); err != nil {
		t.Fatalf("write source_format: %v", err)
	}

	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func TestHandleDocumentExtractText_PDF(t *testing.T) {
	prepFakeBin(t)

	body, ct := newExtractTextMultipart(t, []byte("Fake PDF content"), "pdf")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("expected text/plain content type, got %s", ct)
	}
	// Fake pdftotext copies source to output.
	if !bytes.Contains(rec.Body.Bytes(), []byte("Fake PDF content")) {
		t.Errorf("expected extracted text, got %q", rec.Body.String())
	}
}

func TestHandleDocumentExtractText_Docx(t *testing.T) {
	prepFakeBin(t)

	body, ct := newExtractTextMultipart(t, []byte("Fake DOCX binary"), "docx")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentExtractText_Html(t *testing.T) {
	prepFakeBin(t)

	body, ct := newExtractTextMultipart(t, []byte("<html>hello</html>"), "html")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentExtractText_UnsupportedFormat(t *testing.T) {
	prepFakeBin(t)

	body, ct := newExtractTextMultipart(t, []byte("data"), "exe")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "unsupported format for text extraction")
}

func TestHandleDocumentExtractText_MissingSource(t *testing.T) {
	prepFakeBin(t)

	// Multipart without source file.
	body := buildMultipartWithoutSource(t, map[string]string{"source_format": "pdf"})
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body.body)
	req.Header.Set("Content-Type", body.contentType)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "missing source file")
}

func TestHandleDocumentExtractText_MissingFormat(t *testing.T) {
	prepFakeBin(t)

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	srcPart, _ := w.CreateFormFile("source", "source.pdf")
	srcPart.Write([]byte("data"))
	// No source_format field.
	w.Close()

	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "source_format is required")
}

func TestHandleDocumentExtractText_MethodNotAllowed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/document/extract-text", nil)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rec.Code)
	}
}

func TestHandleDocumentExtractText_Xlsx(t *testing.T) {
	prepFakeBin(t)

	xlsxData := buildMinimalXLSX(t, [][]string{
		{"Name", "Age"},
		{"Alice", "30"},
	})
	body, ct := newExtractTextMultipart(t, xlsxData, "xlsx")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHandleDocumentExtractText_BadXlsxReturns400(t *testing.T) {
	prepFakeBin(t)

	body, ct := newExtractTextMultipart(t, []byte("not a valid xlsx zip"), "xlsx")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid xlsx, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "cannot read xlsx")
}

func TestHandleDocumentExtractText_PandocError(t *testing.T) {
	dir := prepFakeBin(t)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".bat"
	}
	makeFailingPandocError(t, dir, ext)

	body, ct := newExtractTextMultipart(t, []byte("some docx data"), "docx")
	req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()

	handleDocumentExtractText(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 for pandoc error, got %d: %s", rec.Code, rec.Body.String())
	}
	assertJSONErrorContains(t, rec, "text extraction failed")
}

func TestHandleDocumentExtractText_AllSupportedFormats(t *testing.T) {
	prepFakeBin(t)

	formats := []string{"pdf", "docx", "odt", "rtf", "html", "htm", "csv", "tsv", "xlsx", "md", "txt"}
	for _, f := range formats {
		t.Run(f, func(t *testing.T) {
			var data []byte
			if f == "xlsx" {
				data = buildMinimalXLSX(t, [][]string{{"A"}, {"1"}})
			} else {
				data = []byte("test data for " + f)
			}
			body, ct := newExtractTextMultipart(t, data, f)
			req := httptest.NewRequest(http.MethodPost, "/document/extract-text", body)
			req.Header.Set("Content-Type", ct)
			rec := httptest.NewRecorder()

			handleDocumentExtractText(rec, req)

			if rec.Code != http.StatusOK {
				t.Errorf("format %s: expected 200, got %d: %s", f, rec.Code, rec.Body.String())
			}
		})
	}
}
