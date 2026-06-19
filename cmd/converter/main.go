// Command converter is a sidecar that performs file conversions via pandoc,
// typst, and ffmpeg.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
)

// Hard body limits for conversion endpoints.
const (
	maxDocBodyBytes   = 50 << 20  // 50 MB
	maxMediaBodyBytes = 200 << 20 // 200 MB
	// Maximum output file size read back into memory after conversion.
	maxDocOutputBytes   = 100 << 20 // 100 MB
	maxMediaOutputBytes = 500 << 20 // 500 MB
	// Per-conversion timeout bounds.
	docConversionTimeout   = 5 * time.Minute
	mediaConversionTimeout = 10 * time.Minute
	textExtractionTimeout = 5 * time.Minute
	// maxStderrBytes caps the combined stdout/stderr captured from pandoc/ffmpeg.
	maxStderrBytes = 65536
	// maxExtractTextBytes caps the output of text extraction (stdout from child process).
	// Aligned with maxDocBodyBytes (50 MiB); plain text output should never exceed this.
	maxExtractTextBytes = 50 << 20 // 50 MiB
)

// Template format allowlist — only safe extensions, no path separators.
var templateFormatAllowlist = map[string]bool{
	"docx":     true,
	"odt":      true,
	"html":     true,
	"htm":      true,
	"md":       true,
	"markdown": true,
	"txt":      true,
	"rtf":      true,
	"pdf":      true,
}

// textExtractionFormats lists all document formats that support text extraction.
// PDF uses pdftotext; all others use pandoc --to plain.
var textExtractionFormats = map[string]bool{
	"pdf":      true,
	"docx":     true,
	"odt":      true,
	"rtf":      true,
	"html":     true,
	"htm":      true,
	"csv":      true,
	"tsv":      true,
	"xlsx":     true,
	"md":       true,
	"markdown": true,
	"txt":      true,
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	// Dependency checks on startup.
	for _, dep := range [][2]string{
		{"pandoc", "--version"},
		{"typst", "--version"},
		{"ffmpeg", "-version"},
		{"pdftotext", "-v"},
	} {
		if err := checkExecutable(dep[0], dep[1]); err != nil {
			slog.Warn("executable not found", "name", dep[0], "error", err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/readyz", readyz)
	mux.HandleFunc("/healthz", healthz)
	mux.HandleFunc("/document/convert", handleDocumentConvert)
	mux.HandleFunc("/document/extract-text", handleDocumentExtractText)
	mux.HandleFunc("/media/convert", handleMediaConvert)

	srv := &http.Server{
		Addr:    ":8080",
		Handler: mux,
	}

	slog.Info("converter sidecar starting", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("server error", "error", err)
		os.Exit(1)
	}
}

func checkExecutable(name string, flag string) error {
	cmd := exec.Command(name, flag)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

// ── HTTP handlers ────────────────────────────────────────────────────────────

func readyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	deps := [][2]string{
		{"pandoc", "--version"},
		{"typst", "--version"},
		{"ffmpeg", "-version"},
		{"pdftotext", "-v"},
	}
	var missing []string
	for _, dep := range deps {
		if err := checkExecutable(dep[0], dep[1]); err != nil {
			missing = append(missing, dep[0])
			slog.Warn("readiness check failed", "name", dep[0], "error", err)
		}
	}
	if len(missing) == 0 {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ready"}`)
	} else {
		w.WriteHeader(http.StatusServiceUnavailable)
		missingJSON := make([]string, len(missing))
		for i, m := range missing {
			missingJSON[i] = `"` + m + `"`
		}
		fmt.Fprintf(w, `{"status":"not ready","missing":[%s]}`, strings.Join(missingJSON, ","))
	}
}

func healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"status":"ok"}`)
}

func handleDocumentConvert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, `{"error":"method not allowed"}`)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDocBodyBytes)

	sourceData, sourceFmt, tgtFmt, templateData, templateFmt, err := parseDocRequest(r)
	if err != nil {
		writeValidationError(w, err)
		return
	}

	// Validate the document format pair early.
	if err := converter.ValidateDocumentPair(sourceFmt, tgtFmt); err != nil {
		writeValidationError(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), docConversionTimeout)
	defer cancel()

	if len(templateData) > 0 || templateFmt != "" {
		if err := validateTemplateFormat(templateFmt); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	result, err := convertDocument(ctx, sourceData, sourceFmt, tgtFmt, templateData, templateFmt)
	if err != nil {
		var ve *validationError
		if errorsAs(err, &ve) {
			writeValidationError(w, err)
			return
		}
		slog.Error("document conversion failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, `{"error":"conversion failed"}`)
		return
	}

	ct := converter.DocumentMIMEType(tgtFmt)
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	w.Write(result)
}

func handleMediaConvert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, `{"error":"method not allowed"}`)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMediaBodyBytes)

	sourceData, sourceFmt, tgtFmt, params, err := parseMediaRequest(r)
	if err != nil {
		writeValidationError(w, err)
		return
	}

	// Validate source and target media formats.
	if !converter.IsMediaFormat(sourceFmt) {
		writeError(w, http.StatusBadRequest, "unsupported media source format '"+sourceFmt+"'")
		return
	}
	if !converter.IsMediaFormat(tgtFmt) {
		writeError(w, http.StatusBadRequest, "unsupported media target format '"+tgtFmt+"'")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), mediaConversionTimeout)
	defer cancel()

	result, err := convertMedia(ctx, sourceData, sourceFmt, tgtFmt, params)
	if err != nil {
		var ve *validationError
		if errorsAs(err, &ve) {
			writeValidationError(w, err)
			return
		}
		slog.Error("media conversion failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, `{"error":"conversion failed"}`)
		return
	}

	ct := converter.MediaMIMEType(tgtFmt)
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	w.Write(result)
}

func handleDocumentExtractText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, `{"error":"method not allowed"}`)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDocBodyBytes)

	sourceData, sourceFmt, err := parseExtractTextRequest(r)
	if err != nil {
		writeValidationError(w, err)
		return
	}

	if !textExtractionFormats[sourceFmt] {
		writeError(w, http.StatusBadRequest, "unsupported format for text extraction: '"+sourceFmt+"'")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), textExtractionTimeout)
	defer cancel()

	result, err := extractText(ctx, sourceData, sourceFmt)
	if err != nil {
		var ve *validationError
		if errorsAs(err, &ve) {
			writeValidationError(w, err)
			return
		}
		slog.Error("text extraction failed", "format", sourceFmt, "error", err)
		writeJSON(w, http.StatusInternalServerError, `{"error":"text extraction failed"}`)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write(result)
}

func parseExtractTextRequest(r *http.Request) (sourceData []byte, sourceFmt string, err error) {
	if err := r.ParseMultipartForm(maxDocBodyBytes); err != nil {
		return nil, "", &validationError{msg: "invalid multipart form: " + err.Error()}
	}

	srcFile, _, err := r.FormFile("source")
	if err != nil {
		return nil, "", &validationError{msg: "missing source file"}
	}
	defer srcFile.Close()

	sourceData, err = io.ReadAll(srcFile)
	if err != nil {
		return nil, "", &validationError{msg: "cannot read source file: " + err.Error()}
	}

	sourceFmt = strings.TrimSpace(r.FormValue("source_format"))
	if sourceFmt == "" {
		return nil, "", &validationError{msg: "source_format is required"}
	}

	return sourceData, strings.ToLower(sourceFmt), nil
}

func parseDocRequest(r *http.Request) (sourceData []byte, sourceFmt, tgtFmt string, templateData []byte, templateFmt string, err error) {
	if err := r.ParseMultipartForm(maxDocBodyBytes); err != nil {
		return nil, "", "", nil, "", &validationError{msg: "invalid multipart form: " + err.Error()}
	}

	srcFile, srcHeader, err := r.FormFile("source")
	if err != nil {
		return nil, "", "", nil, "", &validationError{msg: "missing source file"}
	}
	defer srcFile.Close()

	sourceData, err = io.ReadAll(srcFile)
	if err != nil {
		return nil, "", "", nil, "", &validationError{msg: "cannot read source file: " + err.Error()}
	}

	sourceFmt = strings.TrimSpace(r.FormValue("source_format"))
	tgtFmt = strings.TrimSpace(r.FormValue("target_format"))
	if sourceFmt == "" || tgtFmt == "" {
		return nil, "", "", nil, "", &validationError{msg: "source_format and target_format are required"}
	}

	_ = srcHeader // used for size checks if needed

	templateFmt = strings.TrimSpace(r.FormValue("template_format"))
	// Always try to read template file when present, even if template_format
	// is empty — the handler validates and rejects missing format after parse.
	tplFile, _, tplErr := r.FormFile("template")
	if tplErr == nil {
		defer tplFile.Close()
		templateData, err = io.ReadAll(tplFile)
		if err != nil {
			return nil, "", "", nil, "", &validationError{msg: "cannot read template file: " + err.Error()}
		}
	}
	return sourceData, sourceFmt, tgtFmt, templateData, templateFmt, nil
}

func parseMediaRequest(r *http.Request) (sourceData []byte, sourceFmt, tgtFmt string, params mediaParams, err error) {
	if err := r.ParseMultipartForm(maxMediaBodyBytes); err != nil {
		return nil, "", "", mediaParams{}, &validationError{msg: "invalid multipart form: " + err.Error()}
	}

	srcFile, _, err := r.FormFile("source")
	if err != nil {
		return nil, "", "", mediaParams{}, &validationError{msg: "missing source file"}
	}
	defer srcFile.Close()

	sourceData, err = io.ReadAll(srcFile)
	if err != nil {
		return nil, "", "", mediaParams{}, &validationError{msg: "cannot read source file: " + err.Error()}
	}

	sourceFmt = strings.TrimSpace(r.FormValue("source_format"))
	tgtFmt = strings.TrimSpace(r.FormValue("target_format"))
	if sourceFmt == "" || tgtFmt == "" {
		return nil, "", "", mediaParams{}, &validationError{msg: "source_format and target_format are required"}
	}

	params = mediaParamsFromForm(r)
	return sourceData, sourceFmt, tgtFmt, params, nil
}

// ── core conversion logic ───────────────────────────────────────────────────

func convertDocument(ctx context.Context, sourceData []byte, srcFmt, tgtFmt string, templateData []byte, templateFmt string) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "converter-doc-*")
	if err != nil {
		return nil, fmt.Errorf("tempdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "source."+srcFmt)
	if err := os.WriteFile(srcPath, sourceData, 0644); err != nil {
		return nil, fmt.Errorf("write source: %w", err)
	}

	// Handle xlsx: convert to CSV first.
	if converter.IsXLSX(srcFmt) {
		csvData, err := converter.XLSXToCSV(sourceData)
		if err != nil {
			return nil, &validationError{msg: fmt.Sprintf("cannot read xlsx: %v", err)}
		}
		srcPath = filepath.Join(tmpDir, "source.csv")
		if err := os.WriteFile(srcPath, []byte(csvData), 0644); err != nil {
			return nil, fmt.Errorf("write csv: %w", err)
		}
		srcFmt = "csv"
	}

	outPath := filepath.Join(tmpDir, "output."+tgtFmt)

	args := []string{
		"--from", converter.DocumentPandocFrom(srcFmt),
		"--to", converter.DocumentPandocTo(tgtFmt),
		"--output", outPath,
		"-s",
	}

	if len(templateData) > 0 {
		tplPath := filepath.Join(tmpDir, "template."+templateFmt)
		if err := os.WriteFile(tplPath, templateData, 0644); err != nil {
			return nil, fmt.Errorf("write template: %w", err)
		}
		tgtLower := strings.ToLower(tgtFmt)
		if tgtLower == "docx" || tgtLower == "odt" {
			args = append(args, "--reference-doc", tplPath)
		} else {
			args = append(args, "--template", tplPath)
		}
	}

	// Use typst as PDF engine for document→pdf.
	if tgtFmt == "pdf" {
		args = append(args, "--pdf-engine", "typst")
	}

	args = append(args, srcPath)

	cmd := exec.CommandContext(ctx, "pandoc", args...)
	cmd.Dir = tmpDir
	cmd.Stdin = nil

	// Capture stderr with a hard cap to prevent unbounded buffering.
	// Output goes to the file, not stdout.
	cmd.Stdout = io.Discard
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("pandoc: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("pandoc: %w", err)
	}
	stderrData, _ := io.ReadAll(io.LimitReader(stderrPipe, maxStderrBytes))
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("pandoc: %w: %s", err, string(stderrData))
	}

	// Bound output size before reading into memory.
	if err := checkOutputSize(outPath, maxDocOutputBytes); err != nil {
		return nil, err
	}

	result, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("read output: %w", err)
	}
	if len(result) == 0 {
		return result, nil
	}
	return result, nil
}

func convertMedia(ctx context.Context, sourceData []byte, srcFmt, tgtFmt string, params mediaParams) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "converter-media-*")
	if err != nil {
		return nil, fmt.Errorf("tempdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "source."+srcFmt)
	if err := os.WriteFile(srcPath, sourceData, 0644); err != nil {
		return nil, fmt.Errorf("write source: %w", err)
	}

	outPath := filepath.Join(tmpDir, "output."+tgtFmt)

	// Overwrite flag to avoid interactive prompts.
	args := []string{"-nostdin", "-protocol_whitelist", "file,pipe", "-y", "-i", srcPath}

	// Bitrates.
	appendArg := func(flag, val string) {
		if val != "" {
			args = append(args, flag, val)
		}
	}
	if params.videoCodec != "" {
		args = append(args, "-c:v", params.videoCodec)
	}
	if params.audioCodec != "" {
		args = append(args, "-c:a", params.audioCodec)
	}
	appendArg("-b:v", params.videoBitrate)
	appendArg("-b:a", params.audioBitrate)
	if params.width > 0 && params.height > 0 {
		args = append(args, "-vf", fmt.Sprintf("scale=%d:%d", params.width, params.height))
	}
	if params.frameRate > 0 {
		args = append(args, "-r", strconv.Itoa(params.frameRate))
	}
	if params.sampleRate > 0 {
		args = append(args, "-ar", strconv.Itoa(params.sampleRate))
	}
	if params.channels > 0 {
		args = append(args, "-ac", strconv.Itoa(params.channels))
	}
	appendArg("-preset", params.preset)
	if params.crf > 0 {
		args = append(args, "-crf", strconv.Itoa(params.crf))
	}
	appendArg("-ss", params.startTime)
	appendArg("-t", params.duration)

	// Output.
	args = append(args, outPath)

	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Dir = tmpDir
	cmd.Stdin = nil

	// Capture stderr with a hard cap to prevent unbounded buffering.
	// Output goes to the file, not stdout.
	cmd.Stdout = io.Discard
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("ffmpeg: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w", err)
	}
	stderrData, _ := io.ReadAll(io.LimitReader(stderrPipe, maxStderrBytes))
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w: %s", err, string(sanitizeErrorOutput(stderrData)))
	}

	// Bound output size before reading into memory.
	if err := checkOutputSize(outPath, maxMediaOutputBytes); err != nil {
		return nil, err
	}

	result, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("read output: %w", err)
	}
	return result, nil
}

// extractText extracts plain text from a document using pdftotext (PDF) or
// pandoc (all other supported formats). Returns the extracted UTF-8 text.
func extractText(ctx context.Context, sourceData []byte, srcFmt string) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "converter-extract-*")
	if err != nil {
		return nil, fmt.Errorf("tempdir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	srcPath := filepath.Join(tmpDir, "source."+srcFmt)
	if err := os.WriteFile(srcPath, sourceData, 0644); err != nil {
		return nil, fmt.Errorf("write source: %w", err)
	}

	// Handle xlsx: convert to CSV first, then extract from CSV.
	if converter.IsXLSX(srcFmt) {
		csvData, err := converter.XLSXToCSV(sourceData)
		if err != nil {
			return nil, &validationError{msg: fmt.Sprintf("cannot read xlsx: %v", err)}
		}
		srcPath = filepath.Join(tmpDir, "source.csv")
		if err := os.WriteFile(srcPath, []byte(csvData), 0644); err != nil {
			return nil, fmt.Errorf("write csv: %w", err)
		}
		srcFmt = "csv"
	}

	// PDF uses pdftotext; all other formats use pandoc.
	if srcFmt == "pdf" {
		return extractTextPDF(ctx, tmpDir, srcPath)
	}
	return extractTextPandoc(ctx, tmpDir, srcPath, srcFmt)
}

// extractTextPDF runs pdftotext on the given file and returns stdout.
// Uses StdoutPipe + io.LimitReader to bound child process output in memory
// before the process completes, preventing unbounded buffering.
func extractTextPDF(ctx context.Context, tmpDir, srcPath string) ([]byte, error) {
	// -layout preserves physical layout; last arg "-" means write to stdout.
	cmd := exec.CommandContext(ctx, "pdftotext", "-layout", srcPath, "-")
	cmd.Dir = tmpDir
	cmd.Stdin = nil

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pdftotext: %w", err)
	}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("pdftotext: %w", err)
	}

	// Read capped output; maxExtractTextBytes+1 lets us detect overflow.
	result, err := io.ReadAll(io.LimitReader(stdoutPipe, maxExtractTextBytes+1))
	if err != nil {
		// Process may still be running; Wait will reap it.
		_ = cmd.Wait()
		return nil, fmt.Errorf("pdftotext: read stdout: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("pdftotext: %w: %s", err, string(stderr.Bytes()))
	}

	if len(result) > maxExtractTextBytes {
		return nil, &validationError{
			msg: fmt.Sprintf("extracted text too large: %d bytes (max %d)", len(result), maxExtractTextBytes),
		}
	}
	if len(result) == 0 {
		return result, nil // empty output is valid (scanned PDF with no text layer)
	}
	return result, nil
}

// extractTextPandoc runs pandoc --to plain on the given file and returns stdout.
// Uses StdoutPipe + io.LimitReader to bound child process output in memory
// before the process completes, preventing unbounded buffering.
func extractTextPandoc(ctx context.Context, tmpDir, srcPath, srcFmt string) ([]byte, error) {
	fromArg := converter.DocumentPandocFrom(srcFmt)
	args := []string{
		"--from", fromArg,
		"--to", "plain",
		"-s",
		srcPath,
	}

	cmd := exec.CommandContext(ctx, "pandoc", args...)
	cmd.Dir = tmpDir
	cmd.Stdin = nil

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pandoc: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("pandoc: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("pandoc: %w", err)
	}

	// Read capped stdout before draining stderr — blocks until stdout closes.
	result, err := io.ReadAll(io.LimitReader(stdoutPipe, maxExtractTextBytes+1))
	if err != nil {
		_ = cmd.Wait()
		return nil, fmt.Errorf("pandoc: read stdout: %w", err)
	}
	// Drain stderr (capped).
	stderrData, _ := io.ReadAll(io.LimitReader(stderrPipe, maxStderrBytes))

	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("pandoc: %w: %s", err, string(stderrData))
	}

	if len(result) > maxExtractTextBytes {
		return nil, &validationError{
			msg: fmt.Sprintf("extracted text too large: %d bytes (max %d)", len(result), maxExtractTextBytes),
		}
	}
	return result, nil
}

// ── media params ────────────────────────────────────────────────────────────

type mediaParams struct {
	videoCodec   string
	audioCodec   string
	videoBitrate string
	audioBitrate string
	width        int
	height       int
	frameRate    int
	sampleRate   int
	channels     int
	preset       string
	crf          int
	startTime    string
	duration     string
}

// ── helpers ─────────────────────────────────────────────────────────────────

func atoiOrZero(s string) int {
	if s == "" {
		return 0
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return v
}

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

// errorsAs wraps errors.As for validationError.
func errorsAs(err error, target **validationError) bool {
	return errors.As(err, target)
}

// sanitizeErrorOutput removes non-printable bytes from ffmpeg stderr,
// keeping only ASCII printable characters, and truncates to max 512 bytes.
func sanitizeErrorOutput(raw []byte) []byte {
	buf := make([]byte, 0, len(raw))
	for _, b := range raw {
		if b >= 32 && b <= 126 || b == '\n' || b == '\r' || b == '\t' {
			buf = append(buf, b)
		}
	}
	if len(buf) > 512 {
		return buf[:512]
	}
	return buf
}

// writeJSON writes a JSON response.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}

// writeValidationError writes a 400 validation error.
func writeValidationError(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, fmt.Sprintf(`{"error":"%s"}`, jsonEscape(err.Error())))
}

func isRequestBodyTooLarge(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "http: request body too large") ||
		strings.Contains(err.Error(), "request body too large")
}

// checkOutputSize returns an error if the file at path exceeds maxBytes.
// Does not return an error if the file is missing — os.ReadFile will handle
// that case downstream.
func checkOutputSize(path string, maxBytes int64) error {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat output: %w", err)
	}
	if fi.Size() > maxBytes {
		return &validationError{
			msg: fmt.Sprintf("conversion output too large: %d bytes (max %d)", fi.Size(), maxBytes),
		}
	}
	return nil
}

// validateTemplateFormat checks that template_format is a simple allowed
// extension with no path separators, dot segments, or empty value. Must be
// called only when template data is present.
func validateTemplateFormat(f string) error {
	if f == "" {
		return fmt.Errorf("template_format is required when template data is supplied")
	}
	f = strings.ToLower(f)
	// Reject path separators, dot segments, and anything that could escape.
	if strings.Contains(f, "/") || strings.Contains(f, `\`) ||
		strings.Contains(f, "..") {
		return fmt.Errorf("invalid template_format '%s'", f)
	}
	if !templateFormatAllowlist[f] {
		return fmt.Errorf("unsupported template_format '%s'", f)
	}
	return nil
}

// jsonEscape escapes a string for inclusion in a JSON string value.
func jsonEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 32 {
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// ── test-accessible helpers ─────────────────────────────────────────────────

// isValidationError reports whether err is a validationError.
func isValidationError(err error) bool {
	var ve *validationError
	return errors.As(err, &ve)
}

// writeError writes a JSON error response with the given status code.
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, fmt.Sprintf(`{"error":"%s"}`, jsonEscape(message)))
}

// isMaxBytesError reports whether err is an http.MaxBytesError.
func isMaxBytesError(err error) bool {
	return isRequestBodyTooLarge(err)
}

// mediaParamsFromForm extracts media conversion parameters from a parsed
// multipart form request.
func mediaParamsFromForm(r *http.Request) mediaParams {
	return mediaParams{
		videoCodec:   strings.TrimSpace(r.FormValue("video_codec")),
		audioCodec:   strings.TrimSpace(r.FormValue("audio_codec")),
		videoBitrate: strings.TrimSpace(r.FormValue("video_bitrate")),
		audioBitrate: strings.TrimSpace(r.FormValue("audio_bitrate")),
		width:        atoiOrZero(r.FormValue("width")),
		height:       atoiOrZero(r.FormValue("height")),
		frameRate:    atoiOrZero(r.FormValue("frame_rate")),
		sampleRate:   atoiOrZero(r.FormValue("sample_rate")),
		channels:     atoiOrZero(r.FormValue("channels")),
		preset:       strings.TrimSpace(r.FormValue("preset")),
		crf:          atoiOrZero(r.FormValue("crf")),
		startTime:    strings.TrimSpace(r.FormValue("start_time")),
		duration:     strings.TrimSpace(r.FormValue("duration")),
	}
}
