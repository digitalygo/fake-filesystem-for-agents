package converter

import (
	"testing"
)

func TestIsDocumentSource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		want   bool
	}{
		{"md", true},
		{"markdown", true},
		{"MARKDOWN", true},
		{"docx", true},
		{"odt", true},
		{"txt", true},
		{"rtf", true},
		{"html", true},
		{"htm", true},
		{"csv", true},
		{"tsv", true},
		{"xlsx", true},
		{"pdf", false},
		{"exe", false},
		{"mp4", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsDocumentSource(tt.format); got != tt.want {
			t.Errorf("IsDocumentSource(%q) = %v, want %v", tt.format, got, tt.want)
		}
	}
}

func TestIsDocumentTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		want   bool
	}{
		{"md", true},
		{"markdown", true},
		{"docx", true},
		{"odt", true},
		{"txt", true},
		{"rtf", true},
		{"html", true},
		{"htm", true},
		{"pdf", true},
		{"xlsx", false},
		{"csv", false},
		{"tsv", false},
		{"mp4", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsDocumentTarget(tt.format); got != tt.want {
			t.Errorf("IsDocumentTarget(%q) = %v, want %v", tt.format, got, tt.want)
		}
	}
}

func TestValidateDocumentPair(t *testing.T) {
	t.Parallel()
	tests := []struct {
		src, tgt string
		wantErr  bool
	}{
		{"md", "pdf", false},
		{"markdown", "docx", false},
		{"docx", "md", false},
		{"odt", "txt", false},
		{"txt", "html", false},
		{"rtf", "odt", false},
		{"html", "pdf", false},
		{"htm", "rtf", false},
		{"csv", "txt", false},
		{"tsv", "html", false},
		{"xlsx", "csv", true}, // csv is not a document target
		// Let me check: csv is a document source but NOT in documentTargetFormats
		// Actually, csv is NOT in documentTargetFormats. Let me fix the test.
		{"xlsx", "md", false}, // xlsx→md should work, xlsx converts to csv then pandoc
		{"md", "exe", true},   // unsupported target
		{"pdf", "md", true},   // pdf input rejected
		{"exe", "pdf", true},  // unsupported source
		{"mp4", "mp4", true},  // not document formats
	}
	for _, tt := range tests {
		err := ValidateDocumentPair(tt.src, tt.tgt)
		if (err != nil) != tt.wantErr {
			t.Errorf("ValidateDocumentPair(%q, %q) error = %v, wantErr = %v", tt.src, tt.tgt, err, tt.wantErr)
		}
	}
}

func TestExtToFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path string
		want string
	}{
		{"/doc.md", "md"},
		{"/doc.MD", "md"},
		{"/doc.docx", "docx"},
		{"/doc.odt", "odt"},
		{"/doc.txt", "txt"},
		{"/doc.rtf", "rtf"},
		{"/doc.html", "html"},
		{"/doc.htm", "htm"},
		{"/doc.csv", "csv"},
		{"/doc.tsv", "tsv"},
		{"/doc.xlsx", "xlsx"},
		{"/doc.pdf", "pdf"},
		{"/doc", ""},
		{"/dir/doc.txt", "txt"},
	}
	for _, tt := range tests {
		if got := ExtToFormat(tt.path); got != tt.want {
			t.Errorf("ExtToFormat(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestIsTextOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		want   bool
	}{
		{"md", true},
		{"markdown", true},
		{"txt", true},
		{"html", true},
		{"htm", true},
		{"csv", true},
		{"tsv", true},
		{"pdf", false},
		{"docx", false},
		{"odt", false},
		{"rtf", false},
	}
	for _, tt := range tests {
		if got := IsTextOutput(tt.format); got != tt.want {
			t.Errorf("IsTextOutput(%q) = %v, want %v", tt.format, got, tt.want)
		}
	}
}

func TestDocumentMIMEType(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ext  string
		want string
	}{
		{"md", "text/markdown"},
		{"docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"pdf", "application/pdf"},
		{"html", "text/html"},
		{"txt", "text/plain"},
		{"unknown", ""},
	}
	for _, tt := range tests {
		if got := DocumentMIMEType(tt.ext); got != tt.want {
			t.Errorf("DocumentMIMEType(%q) = %q, want %q", tt.ext, got, tt.want)
		}
	}
}

func TestIsMediaFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		want   bool
	}{
		{"mp4", true},
		{"mp3", true},
		{"png", true},
		{"jpg", true},
		{"jpeg", true},
		{"webm", true},
		{"mov", true},
		{"wav", true},
		{"pdf", false},
		{"docx", false},
	}
	for _, tt := range tests {
		if got := IsMediaFormat(tt.format); got != tt.want {
			t.Errorf("IsMediaFormat(%q) = %v, want %v", tt.format, got, tt.want)
		}
	}
}

func TestMediaMIMEType(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ext  string
		want string
	}{
		{"mp4", "video/mp4"},
		{"mp3", "audio/mpeg"},
		{"png", "image/png"},
		{"unknown", "application/octet-stream"},
	}
	for _, tt := range tests {
		if got := MediaMIMEType(tt.ext); got != tt.want {
			t.Errorf("MediaMIMEType(%q) = %q, want %q", tt.ext, got, tt.want)
		}
	}
}

func TestIsXLSX(t *testing.T) {
	t.Parallel()
	if !IsXLSX("xlsx") {
		t.Error("xlsx should be detected")
	}
	if !IsXLSX("XLSX") {
		t.Error("XLSX should be detected")
	}
	if IsXLSX("csv") {
		t.Error("csv should not be detected as xlsx")
	}
}

func TestDocumentPandocFrom(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		want   string
	}{
		{"md", "markdown"},
		{"markdown", "markdown"},
		{"MARKDOWN", "markdown"},
		{"docx", "docx"},
		{"odt", "odt"},
		{"txt", "markdown"},
		{"rtf", "rtf"},
		{"html", "html"},
		{"htm", "html"},
		{"csv", "csv"},
		{"tsv", "tsv"},
		{"xlsx", "csv"},
		{"unknown", "unknown"},
	}
	for _, tt := range tests {
		if got := DocumentPandocFrom(tt.format); got != tt.want {
			t.Errorf("DocumentPandocFrom(%q) = %q, want %q", tt.format, got, tt.want)
		}
	}
}

func TestDocumentPandocTo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		format string
		want   string
	}{
		{"md", "markdown"},
		{"markdown", "markdown"},
		{"docx", "docx"},
		{"odt", "odt"},
		{"txt", "plain"},
		{"rtf", "rtf"},
		{"html", "html"},
		{"htm", "html"},
		{"pdf", "pdf"},
		{"unknown", "unknown"},
	}
	for _, tt := range tests {
		if got := DocumentPandocTo(tt.format); got != tt.want {
			t.Errorf("DocumentPandocTo(%q) = %q, want %q", tt.format, got, tt.want)
		}
	}
}
