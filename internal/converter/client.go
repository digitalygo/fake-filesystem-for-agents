package converter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

// Converter is the interface for the file conversion service.
type Converter interface {
	Ping(ctx context.Context) error
	ConvertDocument(ctx context.Context, req DocumentRequest) (*ConvertResponse, error)
	ConvertMedia(ctx context.Context, req MediaRequest) (*ConvertResponse, error)
	ExtractText(ctx context.Context, req ExtractTextRequest) (*ConvertResponse, error)
}

// DocumentRequest holds the parameters for a document conversion.
type DocumentRequest struct {
	SourceData     []byte
	SourceFormat   string
	TargetFormat   string
	TemplateData   []byte
	TemplateFormat string
}

// ExtractTextRequest holds the parameters for a text extraction request.
type ExtractTextRequest struct {
	SourceData   []byte
	SourceFormat string
}

// MediaRequest holds the parameters for a media conversion.
type MediaRequest struct {
	SourceData   []byte
	SourceFormat string
	TargetFormat string
	// Allowlisted ffmpeg parameters.
	VideoCodec   string
	AudioCodec   string
	VideoBitrate string
	AudioBitrate string
	Width        int
	Height       int
	FrameRate    int
	SampleRate   int
	Channels     int
	Preset       string
	CRF          int
	StartTime    string
	Duration     string
}

// ConvertResponse holds the result of a conversion.
type ConvertResponse struct {
	Data        []byte
	ContentType string
}

// ValidationError wraps sidecar 4xx errors, which are command-level
// failures (bad source format, bad target format, etc.).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// sidecarErrorBody mirrors the JSON error shape the sidecar returns.
type sidecarErrorBody struct {
	Error string `json:"error"`
}

// parseSidecarError extracts a clean error message from the sidecar JSON body.
// Falls back to the raw body text if JSON parsing fails.
func parseSidecarError(body []byte) string {
	var se sidecarErrorBody
	if err := json.Unmarshal(body, &se); err == nil && se.Error != "" {
		return se.Error
	}
	return string(body)
}

// Hard caps on sidecar response bodies prevent unbounded memory growth.
const (
	// MaxDocResponseBytes caps document conversion response reads at 100 MB.
	MaxDocResponseBytes = 100 << 20
	// MaxMediaResponseBytes caps media conversion response reads at 500 MB.
	MaxMediaResponseBytes = 500 << 20
)

// HTTPClient is the default Converter implementation over HTTP.
type HTTPClient struct {
	baseURL    string
	httpClient *http.Client
}

// NewHTTPClient creates a Converter backed by the converter sidecar at baseURL.
func NewHTTPClient(baseURL string) *HTTPClient {
	return &HTTPClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:    5,
				IdleConnTimeout: 60 * time.Second,
			},
		},
	}
}

// Ping checks if the converter sidecar is ready (executables on PATH).
func (c *HTTPClient) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/readyz", nil)
	if err != nil {
		return fmt.Errorf("converter ping: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("converter ping: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("converter ping: status %d", resp.StatusCode)
	}
	return nil
}

// ConvertDocument sends a document conversion request to the sidecar.
func (c *HTTPClient) ConvertDocument(ctx context.Context, req DocumentRequest) (*ConvertResponse, error) {
	body, contentType, err := buildDocumentMultipart(req)
	if err != nil {
		return nil, fmt.Errorf("convert document: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/document/convert", body)
	if err != nil {
		return nil, fmt.Errorf("convert document: %w", err)
	}
	httpReq.Header.Set("Content-Type", contentType)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("convert document: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return nil, &ValidationError{Message: parseSidecarError(respBody)}
		}
		return nil, fmt.Errorf("convert document: status %d: %s", resp.StatusCode, parseSidecarError(respBody))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("convert document: read response: %w", err)
	}

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}

	return &ConvertResponse{Data: data, ContentType: ct}, nil
}

// ConvertMedia sends a media conversion request to the sidecar.
func (c *HTTPClient) ConvertMedia(ctx context.Context, req MediaRequest) (*ConvertResponse, error) {
	body, contentType, err := buildMediaMultipart(req)
	if err != nil {
		return nil, fmt.Errorf("convert media: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/media/convert", body)
	if err != nil {
		return nil, fmt.Errorf("convert media: %w", err)
	}
	httpReq.Header.Set("Content-Type", contentType)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("convert media: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return nil, &ValidationError{Message: parseSidecarError(respBody)}
		}
		return nil, fmt.Errorf("convert media: status %d: %s", resp.StatusCode, parseSidecarError(respBody))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxMediaResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("convert media: read response: %w", err)
	}

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}

	return &ConvertResponse{Data: data, ContentType: ct}, nil
}

func buildDocumentMultipart(req DocumentRequest) (io.Reader, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source."+req.SourceFormat)
	if err != nil {
		return nil, "", err
	}
	if _, err := srcPart.Write(req.SourceData); err != nil {
		return nil, "", err
	}

	if err := w.WriteField("source_format", req.SourceFormat); err != nil {
		return nil, "", err
	}
	if err := w.WriteField("target_format", req.TargetFormat); err != nil {
		return nil, "", err
	}

	if len(req.TemplateData) > 0 {
		tplPart, err := w.CreateFormFile("template", "template."+req.TemplateFormat)
		if err != nil {
			return nil, "", err
		}
		if _, err := tplPart.Write(req.TemplateData); err != nil {
			return nil, "", err
		}
		if err := w.WriteField("template_format", req.TemplateFormat); err != nil {
			return nil, "", err
		}
	}

	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return &buf, w.FormDataContentType(), nil
}

func buildMediaMultipart(req MediaRequest) (io.Reader, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source."+req.SourceFormat)
	if err != nil {
		return nil, "", err
	}
	if _, err := srcPart.Write(req.SourceData); err != nil {
		return nil, "", err
	}

	if err := w.WriteField("source_format", req.SourceFormat); err != nil {
		return nil, "", err
	}
	if err := w.WriteField("target_format", req.TargetFormat); err != nil {
		return nil, "", err
	}

	// Optional parameters — only write non-zero values.
	writeIfNotEmpty := func(name, value string) {
		if value != "" {
			_ = w.WriteField(name, value)
		}
	}
	writeIfNotEmpty("video_codec", req.VideoCodec)
	writeIfNotEmpty("audio_codec", req.AudioCodec)
	writeIfNotEmpty("video_bitrate", req.VideoBitrate)
	writeIfNotEmpty("audio_bitrate", req.AudioBitrate)
	if req.Width > 0 {
		_ = w.WriteField("width", fmt.Sprintf("%d", req.Width))
	}
	if req.Height > 0 {
		_ = w.WriteField("height", fmt.Sprintf("%d", req.Height))
	}
	if req.FrameRate > 0 {
		_ = w.WriteField("frame_rate", fmt.Sprintf("%d", req.FrameRate))
	}
	if req.SampleRate > 0 {
		_ = w.WriteField("sample_rate", fmt.Sprintf("%d", req.SampleRate))
	}
	if req.Channels > 0 {
		_ = w.WriteField("channels", fmt.Sprintf("%d", req.Channels))
	}
	writeIfNotEmpty("preset", req.Preset)
	if req.CRF > 0 {
		_ = w.WriteField("crf", fmt.Sprintf("%d", req.CRF))
	}
	writeIfNotEmpty("start_time", req.StartTime)
	writeIfNotEmpty("duration", req.Duration)

	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return &buf, w.FormDataContentType(), nil
}

// ExtractText sends a text extraction request to the sidecar.
func (c *HTTPClient) ExtractText(ctx context.Context, req ExtractTextRequest) (*ConvertResponse, error) {
	body, contentType, err := buildExtractTextMultipart(req)
	if err != nil {
		return nil, fmt.Errorf("extract text: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/document/extract-text", body)
	if err != nil {
		return nil, fmt.Errorf("extract text: %w", err)
	}
	httpReq.Header.Set("Content-Type", contentType)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("extract text: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return nil, &ValidationError{Message: parseSidecarError(respBody)}
		}
		return nil, fmt.Errorf("extract text: status %d: %s", resp.StatusCode, parseSidecarError(respBody))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("extract text: read response: %w", err)
	}

	return &ConvertResponse{Data: data, ContentType: "text/plain; charset=utf-8"}, nil
}

func buildExtractTextMultipart(req ExtractTextRequest) (io.Reader, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	srcPart, err := w.CreateFormFile("source", "source."+req.SourceFormat)
	if err != nil {
		return nil, "", err
	}
	if _, err := srcPart.Write(req.SourceData); err != nil {
		return nil, "", err
	}

	if err := w.WriteField("source_format", req.SourceFormat); err != nil {
		return nil, "", err
	}

	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return &buf, w.FormDataContentType(), nil
}

// NopConverter is a Converter that always returns "converter not configured".
// It is used as a safe nil-object default.
type NopConverter struct{}

func (NopConverter) Ping(_ context.Context) error {
	return fmt.Errorf("converter not configured")
}

func (NopConverter) ConvertDocument(_ context.Context, _ DocumentRequest) (*ConvertResponse, error) {
	return nil, fmt.Errorf("converter not configured")
}

func (NopConverter) ConvertMedia(_ context.Context, _ MediaRequest) (*ConvertResponse, error) {
	return nil, fmt.Errorf("converter not configured")
}

func (NopConverter) ExtractText(_ context.Context, _ ExtractTextRequest) (*ConvertResponse, error) {
	return nil, fmt.Errorf("converter not configured")
}
