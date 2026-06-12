// Package main is the entrypoint for the virtual filesystem API server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/config"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/db"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/httpserver"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/service"
)

func main() {
	os.Exit(run())
}

func run() int {
	cfg := config.New().FromEnv()
	if err := cfg.Validate(); err != nil {
		slog.Error("invalid config", "error", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := db.Connect(ctx, db.DefaultConfig(cfg.PostgresDSN))
	if err != nil {
		slog.Error("db connect", "error", err)
		return 1
	}
	defer pool.Close()

	s3Cfg := blob.S3Config{
		Endpoint:     cfg.S3Endpoint,
		AccessKeyID:  cfg.S3AccessKeyID,
		SecretKey:    cfg.S3SecretKey,
		Bucket:       cfg.S3Bucket,
		Region:       cfg.S3Region,
		UsePathStyle: cfg.S3UsePathStyle,
	}
	store, err := blob.NewS3Store(ctx, s3Cfg)
	if err != nil {
		slog.Error("blob store init", "error", err)
		return 1
	}

	repo := repository.NewPostgres(pool)
	svc := service.New(repo, store)
	var convClient converter.Converter
	if cfg.ConverterEndpoint != "" {
		convClient = converter.NewHTTPClient(cfg.ConverterEndpoint)
		svc.SetConverter(convClient)
	}

	mux := http.NewServeMux()
	h := &handler{svc: svc, repo: repo, blob: store, converter: convClient}

	// Operational endpoints.
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.HandleFunc("GET /readyz", h.readyz)

	// Command endpoint.
	mux.HandleFunc("POST /v1/filesystem/commands/{command}", h.command)
	// Catch requests to POST /v1/filesystem/commands/ without a command name.
	mux.HandleFunc("POST /v1/filesystem/commands/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: "missing command"})
	})

	// Binary download endpoint.
	mux.HandleFunc("GET /v1/filesystem/binary", h.binary)

	wrapped := recoveryMiddleware(requestLogMiddleware(limitBodyMiddleware(mux, 10<<20))) // 10 MiB

	srv := httpserver.New("0.0.0.0", cfg.HTTPPort, wrapped)
	srv.SetReady()

	slog.Info("starting server", "addr", "0.0.0.0:"+cfg.HTTPPort)

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	defer shutdownCancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigCh
		shutdownCancel()
	}()

	if err := srv.ListenAndServe(shutdownCtx); err != nil && err != http.ErrServerClosed {
		slog.Error("server error", "error", err)
		return 1
	}

	return 0
}

// ── handler ────────────────────────────────────────────────────────────────

type handler struct {
	svc       *service.Service
	repo      repository.Repository
	blob      blob.Store
	converter converter.Converter
}

// ── operational endpoints ──────────────────────────────────────────────────

func (h *handler) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"status":"ok"}`)
}

func (h *handler) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	errs := make([]string, 0, 3)

	if err := h.repo.Ping(ctx); err != nil {
		errs = append(errs, "postgres unreachable")
	}
	// ltree is available if postgres is reachable and migrations ran (root exists).
	if root, err := h.repo.Root(ctx); err != nil || root == nil {
		errs = append(errs, "ltree persistence not ready")
	}
	if err := h.blob.Ping(ctx); err != nil {
		errs = append(errs, "blob storage unreachable")
	}
	if h.converter != nil {
		if err := h.converter.Ping(ctx); err != nil {
			errs = append(errs, "converter unreachable")
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if len(errs) == 0 {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ready"}`)
	} else {
		w.WriteHeader(http.StatusServiceUnavailable)
		resp := map[string]any{
			"status": "not ready",
			"errors": errs,
		}
		json.NewEncoder(w).Encode(resp)
	}
}

// ── command dispatch ───────────────────────────────────────────────────────

// CommandRequest is the unified JSON request body for all commands.
type CommandRequest struct {
	Path          string `json:"path,omitempty"`
	From          int    `json:"from,omitempty"`
	To            int    `json:"to,omitempty"`
	Recursive     bool   `json:"recursive,omitempty"`
	Overwrite     bool   `json:"overwrite,omitempty"`
	Parents       bool   `json:"parents,omitempty"`
	Source        string `json:"source,omitempty"`
	Destination   string `json:"destination,omitempty"`
	MaxDepth      int    `json:"max_depth,omitempty"`
	MaxNodes      int    `json:"max_nodes,omitempty"`
	Mode          string `json:"mode,omitempty"`
	OldTextValue  string `json:"old_text_value,omitempty"`
	NewTextValue  string `json:"new_text_value,omitempty"`
	ContentText   string `json:"content_text,omitempty"`
	ContentBinary string `json:"content_binary,omitempty"`
	Pattern       string `json:"pattern,omitempty"`
	TemplatePath  string `json:"template_path,omitempty"`
	VideoCodec    string `json:"video_codec,omitempty"`
	AudioCodec    string `json:"audio_codec,omitempty"`
	VideoBitrate  string `json:"video_bitrate,omitempty"`
	AudioBitrate  string `json:"audio_bitrate,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	FrameRate     int    `json:"frame_rate,omitempty"`
	SampleRate    int    `json:"sample_rate,omitempty"`
	Channels      int    `json:"channels,omitempty"`
	Preset        string `json:"preset,omitempty"`
	CRF           int    `json:"crf,omitempty"`
	StartTime     string `json:"start_time,omitempty"`
	Duration      string `json:"duration,omitempty"`
	Regex         bool   `json:"regex,omitempty"`
	IgnoreCase    bool   `json:"ignore_case,omitempty"`
	IncludeGlob   string `json:"include_glob,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

func (h *handler) command(w http.ResponseWriter, r *http.Request) {
	cmd := r.PathValue("command")
	if cmd == "" {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: "missing command"})
		return
	}

	var req CommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: "invalid request body: " + err.Error()})
		return
	}

	// Transport boundary — reject malformed paths before service dispatch.
	if err := validateRequestFields(&req, cmd); err != nil {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: err.Error()})
		return
	}

	// Server-enforced caps for caller-controlled limits.
	applyServerCaps(&req)

	var result service.CommandResult
	var err error

	switch cmd {
	case "ls":
		result, err = h.svc.LSPath(r.Context(), req.Path)
	case "read_file":
		result, err = h.svc.ReadFile(r.Context(), req.Path, req.From, req.To)
	case "touch":
		result, err = h.svc.Touch(r.Context(), req.Path)
	case "rm":
		result, err = h.svc.Rm(r.Context(), req.Path, req.Recursive)
	case "cp":
		result, err = h.svc.Cp(r.Context(), req.Source, req.Destination, req.Recursive, req.Overwrite)
	case "mv":
		result, err = h.svc.Mv(r.Context(), req.Source, req.Destination, req.Overwrite)
	case "mkdir":
		result, err = h.svc.Mkdir(r.Context(), req.Path, req.Parents)
	case "tree":
		result, err = h.svc.Tree(r.Context(), req.Path, req.MaxDepth, req.MaxNodes)
	case "edit_file":
		result, err = h.svc.EditFile(r.Context(), req.Path, req.Mode, req.OldTextValue, req.NewTextValue)
	case "write_file":
		result, err = h.svc.WriteFile(r.Context(), req.Path, req.ContentText, req.ContentBinary, req.Overwrite)
	case "glob":
		result, err = h.svc.Glob(r.Context(), req.Pattern, req.Limit)
	case "grep":
		result, err = h.svc.Grep(r.Context(), req.Pattern, req.Path, req.Regex, req.IgnoreCase, req.IncludeGlob, req.Limit)
	case "get_file_metadata":
		result, err = h.svc.GetFileMetadata(r.Context(), req.Path)
	case "convert_file":
		result, err = h.svc.ConvertFile(r.Context(), service.ConvertFileParams{
			Source:       req.Source,
			Destination:  req.Destination,
			TemplatePath: req.TemplatePath,
			Overwrite:    req.Overwrite,
			VideoCodec:   req.VideoCodec,
			AudioCodec:   req.AudioCodec,
			VideoBitrate: req.VideoBitrate,
			AudioBitrate: req.AudioBitrate,
			Width:        req.Width,
			Height:       req.Height,
			FrameRate:    req.FrameRate,
			SampleRate:   req.SampleRate,
			Channels:     req.Channels,
			Preset:       req.Preset,
			CRF:          req.CRF,
			StartTime:    req.StartTime,
			Duration:     req.Duration,
		})
	default:
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: "unknown command: " + cmd})
		return
	}

	if err != nil {
		// Infrastructure failure — return 500 with sanitized error.
		slog.Error("command failed", "command", cmd, "error", err)
		writeJSON(w, http.StatusInternalServerError, service.CommandResult{Response: "internal server error"})
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// ── binary download ────────────────────────────────────────────────────────

func (h *handler) binary(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: "missing path parameter"})
		return
	}

	// Transport boundary — reject malformed binary path.
	if msg := absPathValidator(p); msg != "" {
		writeJSON(w, http.StatusBadRequest, service.CommandResult{Response: msg})
		return
	}

	result, err := h.svc.GetFileBinary(r.Context(), p)
	if err != nil {
		// Check if this is a command-level error (typed CommandError) or infrastructure error.
		var cmdErr *service.CommandError
		if errors.As(err, &cmdErr) {
			writeJSON(w, http.StatusOK, service.CommandResult{Response: cmdErr.Text})
		} else {
			slog.Error("binary infrastructure failure", "path", p, "error", err)
			writeJSON(w, http.StatusInternalServerError, service.CommandResult{Response: "internal server error"})
		}
		return
	}
	defer result.Reader.Close()

	ct := result.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}

	w.Header().Set("Content-Type", ct)
	if result.Filename != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, result.Filename))
	}
	if result.Size > 0 {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", result.Size))
	}
	w.WriteHeader(http.StatusOK)

	buf := make([]byte, 32*1024)
	_, copyErr := copyBuffer(w, result.Reader, buf)
	if copyErr != nil {
		slog.Error("binary stream error", "path", p, "error", copyErr)
	}
}

func copyBuffer(dst interface {
	Write([]byte) (int, error)
}, src io.Reader, buf []byte) (written int64, err error) {
	for {
		nr, er := src.Read(buf)
		if nr > 0 {
			nw, ew := dst.Write(buf[0:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if ew != nil {
				err = ew
				break
			}
			if nr != nw {
				err = io.ErrShortWrite
				break
			}
		}
		if er != nil {
			if er != io.EOF {
				err = er
			}
			break
		}
	}
	return
}

// ── middleware ──────────────────────────────────────────────────────────────

func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered", "panic", rec, "stack", string(debug.Stack()))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"response":"internal server error"}`)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func requestLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "duration", time.Since(start))
	})
}

func limitBodyMiddleware(next http.Handler, maxBytes int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
		next.ServeHTTP(w, r)
	})
}

// ── helpers ────────────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// ── transport validation ───────────────────────────────────────────────────

// absPathValidator checks that a path is absolute and free of traversal segments.
// Returns an error string suitable for a 400 response.
func absPathValidator(p string) string {
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		return "path must be absolute (start with /)"
	}
	if strings.Contains(p, "/../") || strings.Contains(p, "/./") || strings.HasSuffix(p, "/..") || strings.HasSuffix(p, "/.") {
		return "path must not contain traversal or dot segments"
	}
	return ""
}

func absPathValidatorRequired(p, fieldName string) string {
	if p == "" {
		return fieldName + " is required"
	}
	return absPathValidator(p)
}

func absPatternValidator(pattern string) string {
	if pattern == "" {
		return ""
	}
	if !strings.HasPrefix(pattern, "/") {
		return "glob pattern must be absolute (start with /)"
	}
	// Reject dot and traversal segments in the non-wildcard root of the pattern.
	if strings.Contains(pattern, "/../") || strings.HasPrefix(pattern, "../") ||
		strings.Contains(pattern, "/./") || strings.HasSuffix(pattern, "/.") ||
		strings.HasSuffix(pattern, "/..") {
		return "glob pattern must not contain traversal or dot segments"
	}
	return ""
}

// validateRequestFields checks all path/pattern fields in the request before command dispatch.
func validateRequestFields(req *CommandRequest, cmd string) error {
	switch cmd {
	case "ls", "read_file", "touch", "rm", "mkdir", "get_file_metadata":
		if msg := absPathValidatorRequired(req.Path, "path"); msg != "" {
			return errors.New(msg)
		}
	case "cp":
		if msg := absPathValidatorRequired(req.Source, "source"); msg != "" {
			return errors.New(msg)
		}
		if msg := absPathValidatorRequired(req.Destination, "destination"); msg != "" {
			return errors.New(msg)
		}
	case "mv":
		if msg := absPathValidatorRequired(req.Source, "source"); msg != "" {
			return errors.New(msg)
		}
		if msg := absPathValidatorRequired(req.Destination, "destination"); msg != "" {
			return errors.New(msg)
		}
	case "edit_file", "write_file":
		if msg := absPathValidatorRequired(req.Path, "path"); msg != "" {
			return errors.New(msg)
		}
	case "glob":
		if msg := absPatternValidator(req.Pattern); msg != "" {
			return errors.New(msg)
		}
	case "grep":
		if msg := absPathValidatorRequired(req.Path, "path"); msg != "" {
			return errors.New(msg)
		}
	case "tree":
		if msg := absPathValidatorRequired(req.Path, "path"); msg != "" {
			return errors.New(msg)
		}
	case "convert_file":
		if msg := absPathValidatorRequired(req.Source, "source"); msg != "" {
			return errors.New(msg)
		}
		if msg := absPathValidatorRequired(req.Destination, "destination"); msg != "" {
			return errors.New(msg)
		}
		if req.TemplatePath != "" {
			if msg := absPathValidator(req.TemplatePath); msg != "" {
				return errors.New(msg)
			}
		}
	}
	return nil
}

// applyServerCaps enforces server-side maximums for caller-controlled limits.
func applyServerCaps(req *CommandRequest) {
	// tree caps.
	const treeMaxDepth = 8
	const treeMaxNodes = 2000
	if req.MaxDepth <= 0 || req.MaxDepth > treeMaxDepth {
		req.MaxDepth = treeMaxDepth
	}
	if req.MaxNodes <= 0 || req.MaxNodes > treeMaxNodes {
		req.MaxNodes = treeMaxNodes
	}

	// glob limit cap.
	const globMaxLimit = 1000
	if req.Limit <= 0 || req.Limit > globMaxLimit {
		req.Limit = globMaxLimit
	}

	// grep limit cap.
	const grepMaxLimit = 200
	if req.Limit <= 0 || req.Limit > grepMaxLimit {
		req.Limit = grepMaxLimit
	}
}
