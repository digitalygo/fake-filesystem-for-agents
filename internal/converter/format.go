// Package converter provides file conversion format rules and the HTTP client
// for the converter sidecar.
package converter

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Document source formats.
var documentSourceFormats = map[string]bool{
	"md":       true,
	"markdown": true,
	"docx":     true,
	"odt":      true,
	"txt":      true,
	"rtf":      true,
	"html":     true,
	"htm":      true,
	"csv":      true,
	"tsv":      true,
	"xlsx":     true,
}

// Document target formats.
var documentTargetFormats = map[string]bool{
	"md":       true,
	"markdown": true,
	"docx":     true,
	"odt":      true,
	"txt":      true,
	"rtf":      true,
	"html":     true,
	"htm":      true,
	"pdf":      true,
}

// documentMIMETypes maps extensions to MIME types.
var documentMIMETypes = map[string]string{
	"md":       "text/markdown",
	"markdown": "text/markdown",
	"docx":     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"odt":      "application/vnd.oasis.opendocument.text",
	"txt":      "text/plain",
	"rtf":      "application/rtf",
	"html":     "text/html",
	"htm":      "text/html",
	"csv":      "text/csv",
	"tsv":      "text/tab-separated-values",
	"xlsx":     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"pdf":      "application/pdf",
}

// textOutputFormats are target formats stored as ContentText (readable via read_file).
var textOutputFormats = map[string]bool{
	"md":       true,
	"markdown": true,
	"txt":      true,
	"html":     true,
	"htm":      true,
	"csv":      true,
	"tsv":      true,
}

// mediaExtensions maps common media container extensions.
var mediaExtensions = map[string]bool{
	"mp4":  true,
	"webm": true,
	"mkv":  true,
	"mov":  true,
	"avi":  true,
	"mp3":  true,
	"wav":  true,
	"flac": true,
	"ogg":  true,
	"aac":  true,
	"wma":  true,
	"m4a":  true,
	"opus": true,
	"gif":  true,
	"png":  true,
	"jpg":  true,
	"jpeg": true,
	"webp": true,
	"bmp":  true,
	"tiff": true,
	"svg":  true,
}

// mediaMIMETypes maps common media extensions to MIME types.
var mediaMIMETypes = map[string]string{
	"mp4":  "video/mp4",
	"webm": "video/webm",
	"mkv":  "video/x-matroska",
	"mov":  "video/quicktime",
	"avi":  "video/x-msvideo",
	"mp3":  "audio/mpeg",
	"wav":  "audio/wav",
	"flac": "audio/flac",
	"ogg":  "audio/ogg",
	"aac":  "audio/aac",
	"wma":  "audio/x-ms-wma",
	"m4a":  "audio/mp4",
	"opus": "audio/opus",
	"gif":  "image/gif",
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"webp": "image/webp",
	"bmp":  "image/bmp",
	"tiff": "image/tiff",
	"svg":  "image/svg+xml",
}

// ExtToFormat returns the lowercased file extension without the dot.
func ExtToFormat(p string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(p), "."))
	if ext == "" {
		return ""
	}
	return ext
}

// IsDocumentSource reports whether format is a supported document input.
func IsDocumentSource(format string) bool {
	return documentSourceFormats[strings.ToLower(format)]
}

// IsDocumentTarget reports whether format is a supported document output.
func IsDocumentTarget(format string) bool {
	return documentTargetFormats[strings.ToLower(format)]
}

// IsMediaFormat reports whether ext is a common media extension.
func IsMediaFormat(format string) bool {
	return mediaExtensions[strings.ToLower(format)]
}

// IsTextOutput reports whether a document target format should be stored as ContentText.
func IsTextOutput(format string) bool {
	return textOutputFormats[strings.ToLower(format)]
}

// DocumentMIMEType returns the MIME type for a document extension, or empty string.
func DocumentMIMEType(ext string) string {
	return documentMIMETypes[strings.ToLower(ext)]
}

// MediaMIMEType returns the MIME type for a media extension, or application/octet-stream.
func MediaMIMEType(ext string) string {
	if mt, ok := mediaMIMETypes[strings.ToLower(ext)]; ok {
		return mt
	}
	return "application/octet-stream"
}

// ValidateDocumentPair checks whether the source→target format pair is supported.
func ValidateDocumentPair(srcFmt, tgtFmt string) error {
	src := strings.ToLower(srcFmt)
	tgt := strings.ToLower(tgtFmt)

	if !IsDocumentSource(src) {
		return fmt.Errorf("convert_file: unsupported source format '%s'", srcFmt)
	}
	if !IsDocumentTarget(tgt) {
		return fmt.Errorf("convert_file: unsupported target format '%s'", tgtFmt)
	}
	// pdf is not a supported input format (it was not listed as source).
	if src == "pdf" {
		return fmt.Errorf("convert_file: PDF input is not supported")
	}
	return nil
}

// DocumentPandocFrom returns the pandoc input format flag value.
func DocumentPandocFrom(format string) string {
	switch strings.ToLower(format) {
	case "md", "markdown":
		return "markdown"
	case "docx":
		return "docx"
	case "odt":
		return "odt"
	case "txt":
		return "markdown"
	case "rtf":
		return "rtf"
	case "html", "htm":
		return "html"
	case "csv":
		return "csv"
	case "tsv":
		return "tsv"
	case "xlsx":
		return "csv" // xlsx is converted to csv internally before pandoc
	default:
		return format
	}
}

// DocumentPandocTo returns the pandoc output format flag value.
func DocumentPandocTo(format string) string {
	switch strings.ToLower(format) {
	case "md", "markdown":
		return "markdown"
	case "docx":
		return "docx"
	case "odt":
		return "odt"
	case "txt":
		return "plain"
	case "rtf":
		return "rtf"
	case "html", "htm":
		return "html"
	case "pdf":
		return "pdf"
	default:
		return format
	}
}

// IsXLSX returns true if the format is xlsx (needs special pre-processing).
func IsXLSX(format string) bool {
	return strings.ToLower(format) == "xlsx"
}
