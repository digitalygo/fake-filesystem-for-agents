package converter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseSidecarError_ValidJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body []byte
		want string
	}{
		{
			name: "standard error",
			body: []byte(`{"error":"unsupported source format 'foo'"}`),
			want: "unsupported source format 'foo'",
		},
		{
			name: "error with special chars",
			body: []byte(`{"error":"invalid multipart form: request Content-Type isn't multipart/form-data"}`),
			want: "invalid multipart form: request Content-Type isn't multipart/form-data",
		},
		{
			name: "empty error field falls back to raw body",
			body: []byte(`{"error":""}`),
			want: `{"error":""}`,
		},
		{
			name: "missing error field falls back to raw body",
			body: []byte(`{}`),
			want: "{}",
		},
		{
			name: "invalid JSON",
			body: []byte("not json at all"),
			want: "not json at all",
		},
		{
			name: "empty body",
			body: []byte{},
			want: "",
		},
		{
			name: "extra fields ignored",
			body: []byte(`{"error":"bad format","code":400}`),
			want: "bad format",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseSidecarError(tt.body)
			if got != tt.want {
				t.Errorf("parseSidecarError(%q) = %q, want %q", tt.body, got, tt.want)
			}
		})
	}
}

func TestValidationError_ImplementsError(t *testing.T) {
	t.Parallel()
	ve := &ValidationError{Message: "test message"}
	var e error = ve
	if e.Error() != "test message" {
		t.Errorf("Error() = %q, want %q", e.Error(), "test message")
	}
}

func TestHTTPClientPing_CallsReadyz(t *testing.T) {
	t.Parallel()

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ready"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	err := client.Ping(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/readyz" {
		t.Errorf("Ping called %q, want /readyz", gotPath)
	}
}

func TestHTTPClientPing_Ready(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"status":"ready"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("expected nil error for ready sidecar, got: %v", err)
	}
}

func TestHTTPClientPing_NotReady(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"status":"not ready","missing":["pandoc","ffmpeg"]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	err := client.Ping(context.Background())
	if err == nil {
		t.Fatal("expected error when converter not ready, got nil")
	}
	if !strings.Contains(err.Error(), "status 503") {
		t.Errorf("expected status 503 in error, got: %v", err)
	}
}

func TestHTTPClientPing_HealthzIgnored(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"status":"ok"}`)
		case "/readyz":
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"status":"not ready","missing":["pandoc"]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	err := client.Ping(context.Background())
	if err == nil {
		t.Fatal("Ping should fail when readyz returns 503 even if healthz is ok")
	}
}

// ── ConvertDocument via httptest ────────────────────────────────────────────

func TestHTTPClient_ConvertDocument_Success(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/document/convert" {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		_ = r.ParseMultipartForm(50 << 20)
		srcFmt := r.FormValue("source_format")
		tgtFmt := r.FormValue("target_format")

		if srcFmt == "" || tgtFmt == "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"source_format and target_format are required"}`)
			return
		}

		w.Header().Set("Content-Type", DocumentMIMEType(tgtFmt))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("converted-content"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("# Test"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(resp.Data, []byte("converted-content")) {
		t.Errorf("expected 'converted-content', got %q", string(resp.Data))
	}
	if resp.ContentType != "application/pdf" {
		t.Errorf("expected application/pdf, got %s", resp.ContentType)
	}
}

func TestHTTPClient_ConvertDocument_SuccessWithOctetStream(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(50 << 20)
		// Explicitly empty Content-Type is not possible with std http.ResponseWriter
		// (Go auto-detects). This test verifies the code path where the sidecar
		// sends a Content-Type. In practice, the sidecar always sets it.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("data"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("# Test"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.ContentType != "application/octet-stream" {
		t.Errorf("expected application/octet-stream, got %s", resp.ContentType)
	}
}

func TestHTTPClient_ConvertDocument_ValidationError4xx(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"unsupported source format 'foo'"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("d"),
		SourceFormat: "foo",
		TargetFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	valErr, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected *ValidationError, got %T: %v", err, err)
	}
	if !strings.Contains(valErr.Message, "unsupported source format") {
		t.Errorf("unexpected message: %s", valErr.Message)
	}
}

func TestHTTPClient_ConvertDocument_4xx_FallbackToRawBody(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		// Return non-JSON body — should fall back to raw body
		fmt.Fprint(w, "raw error text")
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("d"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	valErr, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected *ValidationError, got %T", err)
	}
	if valErr.Message != "raw error text" {
		t.Errorf("expected 'raw error text', got %q", valErr.Message)
	}
}

func TestHTTPClient_ConvertDocument_InfraError5xx(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"conversion failed"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("# Test"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	// 5xx should NOT be a ValidationError
	if _, ok := err.(*ValidationError); ok {
		t.Fatal("5xx should not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "status 500") {
		t.Errorf("expected status 500 in error, got: %v", err)
	}
}

func TestHTTPClient_ConvertDocument_WithTemplate(t *testing.T) {
	t.Parallel()

	var gotTemplateFormat string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(50 << 20)
		gotTemplateFormat = r.FormValue("template_format")

		_, _, tplErr := r.FormFile("template")
		hasTemplate := tplErr == nil

		w.Header().Set("Content-Type", "application/pdf")
		w.WriteHeader(http.StatusOK)
		if hasTemplate {
			w.Write([]byte("converted-with-template"))
		} else {
			w.Write([]byte("converted"))
		}
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:     []byte("# Test"),
		SourceFormat:   "md",
		TargetFormat:   "pdf",
		TemplateData:   []byte("template body"),
		TemplateFormat: "docx",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(resp.Data, []byte("converted-with-template")) {
		t.Errorf("expected 'converted-with-template', got %q", string(resp.Data))
	}
	if gotTemplateFormat != "docx" {
		t.Errorf("expected template_format=docx, got %s", gotTemplateFormat)
	}
}

// ── ConvertMedia via httptest ───────────────────────────────────────────────

func TestHTTPClient_ConvertMedia_Success(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/media/convert" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = r.ParseMultipartForm(200 << 20)

		srcFmt := r.FormValue("source_format")
		tgtFmt := r.FormValue("target_format")
		if srcFmt == "" || tgtFmt == "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"source_format and target_format are required"}`)
			return
		}

		w.Header().Set("Content-Type", MediaMIMEType(tgtFmt))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("converted-media"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake mp4"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(resp.Data, []byte("converted-media")) {
		t.Errorf("expected 'converted-media', got %q", string(resp.Data))
	}
	if resp.ContentType != "video/webm" {
		t.Errorf("expected video/webm, got %s", resp.ContentType)
	}
}

func TestHTTPClient_ConvertMedia_ValidationError4xx(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"unsupported media source format: pdf"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("d"),
		SourceFormat: "pdf",
		TargetFormat: "mp4",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	valErr, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected *ValidationError, got %T", err)
	}
	if !strings.Contains(valErr.Message, "unsupported media source format") {
		t.Errorf("unexpected message: %s", valErr.Message)
	}
}

func TestHTTPClient_ConvertMedia_InfraError5xx(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"conversion failed"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake mp4"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if _, ok := err.(*ValidationError); ok {
		t.Fatal("5xx should not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "status 500") {
		t.Errorf("expected status 500 in error, got: %v", err)
	}
}

func TestHTTPClient_ConvertMedia_AllParams(t *testing.T) {
	t.Parallel()

	var gotParams map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(200 << 20)
		gotParams = map[string]string{
			"video_codec":   r.FormValue("video_codec"),
			"audio_codec":   r.FormValue("audio_codec"),
			"video_bitrate": r.FormValue("video_bitrate"),
			"audio_bitrate": r.FormValue("audio_bitrate"),
			"width":         r.FormValue("width"),
			"height":        r.FormValue("height"),
			"frame_rate":    r.FormValue("frame_rate"),
			"sample_rate":   r.FormValue("sample_rate"),
			"channels":      r.FormValue("channels"),
			"preset":        r.FormValue("preset"),
			"crf":           r.FormValue("crf"),
			"start_time":    r.FormValue("start_time"),
			"duration":      r.FormValue("duration"),
		}
		w.Header().Set("Content-Type", "video/webm")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
		VideoCodec:   "libx264",
		AudioCodec:   "aac",
		VideoBitrate: "4M",
		AudioBitrate: "192k",
		Width:        1920,
		Height:       1080,
		FrameRate:    30,
		SampleRate:   44100,
		Channels:     2,
		Preset:       "medium",
		CRF:          23,
		StartTime:    "00:00:05",
		Duration:     "00:00:30",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotParams["video_codec"] != "libx264" {
		t.Errorf("video_codec = %q", gotParams["video_codec"])
	}
	if gotParams["width"] != "1920" {
		t.Errorf("width = %q", gotParams["width"])
	}
	if gotParams["height"] != "1080" {
		t.Errorf("height = %q", gotParams["height"])
	}
	if gotParams["frame_rate"] != "30" {
		t.Errorf("frame_rate = %q", gotParams["frame_rate"])
	}
	if gotParams["sample_rate"] != "44100" {
		t.Errorf("sample_rate = %q", gotParams["sample_rate"])
	}
	if gotParams["channels"] != "2" {
		t.Errorf("channels = %q", gotParams["channels"])
	}
	if gotParams["preset"] != "medium" {
		t.Errorf("preset = %q", gotParams["preset"])
	}
	if gotParams["crf"] != "23" {
		t.Errorf("crf = %q", gotParams["crf"])
	}
	if gotParams["start_time"] != "00:00:05" {
		t.Errorf("start_time = %q", gotParams["start_time"])
	}
	if gotParams["duration"] != "00:00:30" {
		t.Errorf("duration = %q", gotParams["duration"])
	}
}

func TestHTTPClient_ConvertMedia_DefaultContentType(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Sidecar always sets Content-Type. Test with explicit octet-stream.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("data"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.ContentType != "application/octet-stream" {
		t.Errorf("expected application/octet-stream, got %s", resp.ContentType)
	}
}

func TestHTTPClient_ConvertMedia_AudioConversion(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(200 << 20)
		tgtFmt := r.FormValue("target_format")
		w.Header().Set("Content-Type", MediaMIMEType(tgtFmt))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("audio-data"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake wav"),
		SourceFormat: "wav",
		TargetFormat: "mp3",
		AudioCodec:   "libmp3lame",
		AudioBitrate: "320k",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.ContentType != "audio/mpeg" {
		t.Errorf("expected audio/mpeg, got %s", resp.ContentType)
	}
}

func TestHTTPClient_ConvertMedia_ImageConversion(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(200 << 20)
		tgtFmt := r.FormValue("target_format")
		w.Header().Set("Content-Type", MediaMIMEType(tgtFmt))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("image-data"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake png"),
		SourceFormat: "png",
		TargetFormat: "jpg",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.ContentType != "image/jpeg" {
		t.Errorf("expected image/jpeg, got %s", resp.ContentType)
	}
}

// ── NopConverter tests ──────────────────────────────────────────────────────

func TestNopConverter_Ping(t *testing.T) {
	t.Parallel()
	n := &NopConverter{}
	err := n.Ping(context.Background())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "converter not configured") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestNopConverter_ConvertDocument(t *testing.T) {
	t.Parallel()
	n := &NopConverter{}
	_, err := n.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("data"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "converter not configured") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestNopConverter_ConvertMedia(t *testing.T) {
	t.Parallel()
	n := &NopConverter{}
	_, err := n.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("data"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "converter not configured") {
		t.Errorf("unexpected error: %v", err)
	}
}

// ── buildDocumentMultipart tests ────────────────────────────────────────────

func TestBuildDocumentMultipart_Basic(t *testing.T) {
	t.Parallel()

	body, ct, err := buildDocumentMultipart(DocumentRequest{
		SourceData:   []byte("source content"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("expected non-empty body")
	}
	if !bytes.Contains(data, []byte("source.md")) {
		t.Error("expected source filename in body")
	}
	if !bytes.Contains(data, []byte("source_format")) {
		t.Error("expected source_format in body")
	}
	if !bytes.Contains(data, []byte("target_format")) {
		t.Error("expected target_format in body")
	}
}

func TestBuildDocumentMultipart_WithTemplate(t *testing.T) {
	t.Parallel()

	body, ct, err := buildDocumentMultipart(DocumentRequest{
		SourceData:     []byte("source content"),
		SourceFormat:   "md",
		TargetFormat:   "docx",
		TemplateData:   []byte("template data"),
		TemplateFormat: "docx",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !bytes.Contains(data, []byte("template.docx")) {
		t.Error("expected template filename in body")
	}
	if !bytes.Contains(data, []byte("template_format")) {
		t.Error("expected template_format in body")
	}
}

// ── buildMediaMultipart tests ───────────────────────────────────────────────

func TestBuildMediaMultipart_Basic(t *testing.T) {
	t.Parallel()

	body, ct, err := buildMediaMultipart(MediaRequest{
		SourceData:   []byte("media data"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("expected non-empty body")
	}
}

func TestBuildMediaMultipart_AllParams(t *testing.T) {
	t.Parallel()

	body, ct, err := buildMediaMultipart(MediaRequest{
		SourceData:   []byte("media data"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
		VideoCodec:   "libx264",
		AudioCodec:   "aac",
		VideoBitrate: "4M",
		AudioBitrate: "192k",
		Width:        1920,
		Height:       1080,
		FrameRate:    30,
		SampleRate:   44100,
		Channels:     2,
		Preset:       "fast",
		CRF:          23,
		StartTime:    "00:00:05",
		Duration:     "00:00:30",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// Verify all fields are present
	expectedFields := []string{
		"video_codec", "libx264",
		"audio_codec", "aac",
		"video_bitrate", "4M",
		"audio_bitrate", "192k",
		"width", "1920",
		"height", "1080",
		"frame_rate", "30",
		"sample_rate", "44100",
		"channels", "2",
		"preset", "fast",
		"crf", "23",
		"start_time", "00:00:05",
		"duration", "00:00:30",
	}
	for i := 0; i < len(expectedFields); i += 2 {
		if !bytes.Contains(data, []byte(expectedFields[i])) || !bytes.Contains(data, []byte(expectedFields[i+1])) {
			t.Errorf("expected field %s=%s in body", expectedFields[i], expectedFields[i+1])
		}
	}
}

func TestBuildMediaMultipart_ZeroValuesOmitted(t *testing.T) {
	t.Parallel()

	body, ct, err := buildMediaMultipart(MediaRequest{
		SourceData:   []byte("media data"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
		Width:        0,
		Height:       0,
		CRF:          0,
		Channels:     0,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	// Zero values should not appear as fields
	if bytes.Contains(data, []byte(`name="width"`)) {
		t.Error("width should be omitted when zero")
	}
	if bytes.Contains(data, []byte(`name="height"`)) {
		t.Error("height should be omitted when zero")
	}
	if bytes.Contains(data, []byte(`name="crf"`)) {
		t.Error("crf should be omitted when zero")
	}
	if bytes.Contains(data, []byte(`name="channels"`)) {
		t.Error("channels should be omitted when zero")
	}
}

// ── HTTPClient trailing slash handling ──────────────────────────────────────

func TestNewHTTPClient_TrimsTrailingSlash(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Should be called with /readyz not //readyz
		if r.URL.Path != "/readyz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ready"}`)
	}))
	defer srv.Close()

	// Pass URL with trailing slash
	client := NewHTTPClient(srv.URL + "/")
	err := client.Ping(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// ── parseSidecarError edge cases ───────────────────────────────────────────

func TestParseSidecarError_JSONWithNull(t *testing.T) {
	t.Parallel()
	result := parseSidecarError([]byte(`{"error":null}`))
	if result != `{"error":null}` {
		t.Errorf("expected raw body fallback, got %q", result)
	}
}

func TestParseSidecarError_TruncatedJSON(t *testing.T) {
	t.Parallel()
	result := parseSidecarError([]byte(`{"error":"incomplete`))
	if result != `{"error":"incomplete` {
		t.Errorf("expected raw body fallback, got %q", result)
	}
}

// ── additional edge case coverage tests ──────────────────────────────────────

func TestHTTPClient_ConvertMedia_4xx_FallbackToRawBody(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "raw media validation error")
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("d"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	valErr, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected *ValidationError, got %T", err)
	}
	if valErr.Message != "raw media validation error" {
		t.Errorf("expected 'raw media validation error', got %q", valErr.Message)
	}
}

func TestHTTPClient_ConvertMedia_5xxWithJSONBody(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"ffmpeg crashed"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake mp4"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if _, ok := err.(*ValidationError); ok {
		t.Fatal("5xx should not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "status 500") {
		t.Errorf("expected status 500 in error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "ffmpeg crashed") {
		t.Errorf("expected 'ffmpeg crashed' in error, got: %v", err)
	}
}

func TestHTTPClient_ConvertMedia_5xxWithRawBody(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "server crashed")
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertMedia(context.Background(), MediaRequest{
		SourceData:   []byte("fake mp4"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if _, ok := err.(*ValidationError); ok {
		t.Fatal("5xx should not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "server crashed") {
		t.Errorf("expected 'server crashed', got: %v", err)
	}
}

func TestHTTPClient_ConvertDocument_5xxWithRawBody(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "pandoc crashed")
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ConvertDocument(context.Background(), DocumentRequest{
		SourceData:   []byte("# Test"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if _, ok := err.(*ValidationError); ok {
		t.Fatal("5xx should not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "pandoc crashed") {
		t.Errorf("expected 'pandoc crashed', got: %v", err)
	}
}

func TestHTTPClientPing_ConnectionError(t *testing.T) {
	t.Parallel()

	// Point to a non-routable IP that will cause connection refused/timeout.
	client := NewHTTPClient("http://0.0.0.0:19999")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := client.Ping(ctx)
	if err == nil {
		t.Fatal("expected connection error, got nil")
	}
	t.Logf("connection error (expected): %v", err)
}

func TestHTTPClientConvertDocument_ConnectionError(t *testing.T) {
	t.Parallel()

	client := NewHTTPClient("http://0.0.0.0:19999")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := client.ConvertDocument(ctx, DocumentRequest{
		SourceData:   []byte("# Test"),
		SourceFormat: "md",
		TargetFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected connection error, got nil")
	}
	t.Logf("connection error (expected): %v", err)
}

func TestHTTPClientConvertMedia_ConnectionError(t *testing.T) {
	t.Parallel()

	client := NewHTTPClient("http://0.0.0.0:19999")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := client.ConvertMedia(ctx, MediaRequest{
		SourceData:   []byte("fake"),
		SourceFormat: "mp4",
		TargetFormat: "webm",
	})
	if err == nil {
		t.Fatal("expected connection error, got nil")
	}
	t.Logf("connection error (expected): %v", err)
}

// ── additional buildDocumentMultipart coverage ────────────────────────────────

func TestBuildDocumentMultipart_NoTemplate(t *testing.T) {
	t.Parallel()

	body, ct, err := buildDocumentMultipart(DocumentRequest{
		SourceData:   []byte("hello"),
		SourceFormat: "md",
		TargetFormat: "pdf",
		TemplateData: nil,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// Verify that template fields are NOT present.
	if bytes.Contains(data, []byte("template_format")) {
		t.Error("template_format should not be present when no template data")
	}
	if bytes.Contains(data, []byte("template.")) {
		t.Error("template file should not be present when no template data")
	}
}

func TestBuildDocumentMultipart_AllFormats(t *testing.T) {
	t.Parallel()
	formats := []string{"md", "html", "docx", "odt", "txt", "rtf", "pdf", "csv", "tsv"}
	for _, srcFmt := range formats {
		for _, tgtFmt := range formats {
			body, ct, err := buildDocumentMultipart(DocumentRequest{
				SourceData:   []byte("test"),
				SourceFormat: srcFmt,
				TargetFormat: tgtFmt,
			})
			if err != nil {
				t.Errorf("%s->%s: unexpected error: %v", srcFmt, tgtFmt, err)
				continue
			}
			if !strings.HasPrefix(ct, "multipart/form-data") {
				t.Errorf("%s->%s: expected multipart, got %s", srcFmt, tgtFmt, ct)
			}
			data, _ := io.ReadAll(body)
			if len(data) == 0 {
				t.Errorf("%s->%s: empty body", srcFmt, tgtFmt)
			}
		}
	}
}

// ── Verify NopConverter satisfies Converter interface ────────────────────────

func TestNopConverter_SatisfiesInterface(t *testing.T) {
	t.Parallel()
	var _ Converter = &NopConverter{}
	// Compile-time check — if it compiles, NopConverter implements Converter.
}

// ── ExtractText client tests ─────────────────────────────────────────────────

func TestHTTPClient_ExtractText_Success(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/document/extract-text" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = r.ParseMultipartForm(50 << 20)
		srcFmt := r.FormValue("source_format")
		if srcFmt == "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"source_format is required"}`)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("extracted text content"))
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	resp, err := client.ExtractText(context.Background(), ExtractTextRequest{
		SourceData:   []byte("fake pdf bytes"),
		SourceFormat: "pdf",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(resp.Data, []byte("extracted text content")) {
		t.Errorf("expected 'extracted text content', got %q", string(resp.Data))
	}
	if !strings.Contains(resp.ContentType, "text/plain") {
		t.Errorf("expected text/plain, got %s", resp.ContentType)
	}
}

func TestHTTPClient_ExtractText_ValidationError4xx(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"unsupported format for text extraction: 'exe'"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ExtractText(context.Background(), ExtractTextRequest{
		SourceData:   []byte("data"),
		SourceFormat: "exe",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	valErr, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("expected *ValidationError, got %T", err)
	}
	if !strings.Contains(valErr.Message, "unsupported format for text extraction") {
		t.Errorf("unexpected message: %s", valErr.Message)
	}
}

func TestHTTPClient_ExtractText_InfraError5xx(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":"text extraction failed"}`)
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL)
	_, err := client.ExtractText(context.Background(), ExtractTextRequest{
		SourceData:   []byte("pdf data"),
		SourceFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if _, ok := err.(*ValidationError); ok {
		t.Fatal("5xx should not be a ValidationError")
	}
	if !strings.Contains(err.Error(), "status 500") {
		t.Errorf("expected status 500 in error, got: %v", err)
	}
}

func TestNopConverter_ExtractText(t *testing.T) {
	t.Parallel()
	n := &NopConverter{}
	_, err := n.ExtractText(context.Background(), ExtractTextRequest{
		SourceData:   []byte("data"),
		SourceFormat: "pdf",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "converter not configured") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestBuildExtractTextMultipart_Basic(t *testing.T) {
	t.Parallel()

	body, ct, err := buildExtractTextMultipart(ExtractTextRequest{
		SourceData:   []byte("pdf content"),
		SourceFormat: "pdf",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(ct, "multipart/form-data") {
		t.Errorf("expected multipart/form-data, got %s", ct)
	}

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !bytes.Contains(data, []byte("source.pdf")) {
		t.Error("expected source filename in body")
	}
	if !bytes.Contains(data, []byte("source_format")) {
		t.Error("expected source_format in body")
	}
}
