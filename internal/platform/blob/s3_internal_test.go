package blob

import (
	"net/url"
	"strings"
	"testing"
)

func TestCopySourceValueEncoding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		bucket   string
		physical string
		want     string
	}{
		{"canonical identity", "test-bucket", "vfs/local/tmp/ab/cd", "test-bucket/vfs/local/tmp/ab/cd"},
		{"spaces", "my bucket", "vfs local/k ey", "my%20bucket/vfs%20local/k%20ey"},
		{"question mark", "b", "k?y/x", "b/k%3Fy/x"},
		{"percent escaped", "b", "a%2Fb", "b/a%252Fb"},
		{"hash escaped", "b", "a#b", "b/a%23b"},
		{"plus preserved", "b", "a+b", "b/a+b"},
		{"unicode", "b", "klärf/ü", "b/kl%C3%A4rf/%C3%BC"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := copySourceValue(tt.bucket, tt.physical)
			if got != tt.want {
				t.Errorf("copySourceValue(%q, %q) = %q, want %q", tt.bucket, tt.physical, got, tt.want)
			}
			decoded, err := url.PathUnescape(got)
			if err != nil {
				t.Fatalf("output must be valid URL encoding: %v", err)
			}
			if decoded != tt.bucket+"/"+tt.physical {
				t.Errorf("decoded CopySource = %q, want %q", decoded, tt.bucket+"/"+tt.physical)
			}
		})
	}
}

func TestValidateCommittedKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{"valid", strings.Repeat("a", 64), false},
		{"valid mixed hex", strings.Repeat("ab", 32), false},
		{"valid digits", strings.Repeat("0", 64), false},
		{"empty", "", true},
		{"too short", strings.Repeat("a", 63), true},
		{"too long", strings.Repeat("a", 65), true},
		{"uppercase", strings.ToUpper(strings.Repeat("ab", 32)), true},
		{"non hex", strings.Repeat("g", 64), true},
		{"contains slash", strings.Repeat("a", 32) + "/" + strings.Repeat("a", 32), true},
		{"prefixed", "vfs/local/" + strings.Repeat("a", 64), true},
		{"trailing newline", strings.Repeat("a", 64) + "\n", true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateCommittedKey(tt.key)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateCommittedKey(%q) error = %v, wantErr %v", tt.key, err, tt.wantErr)
			}
		})
	}
}

func TestValidateTempToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		token   string
		wantErr bool
	}{
		{"valid", "tmp/" + strings.Repeat("a", 64) + "/" + strings.Repeat("b", 32), false},
		{"missing tmp prefix", strings.Repeat("a", 64) + "/x", true},
		{"uppercase prefix", "TMP/" + strings.Repeat("a", 64) + "/x", true},
		{"no separator", "tmp/" + strings.Repeat("a", 64), true},
		{"short hash", "tmp/abc/x", true},
		{"non hex hash", "tmp/" + strings.Repeat("g", 64) + "/x", true},
		{"empty upload id", "tmp/" + strings.Repeat("a", 64) + "/", true},
		{"non hex upload id", "tmp/" + strings.Repeat("a", 64) + "/zz!", true},
		{"uppercase hash", "tmp/" + strings.ToUpper(strings.Repeat("ab", 32)) + "/ab", true},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateTempToken(tt.token)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateTempToken(%q) error = %v, wantErr %v", tt.token, err, tt.wantErr)
			}
		})
	}
}

func TestValidateLogicalKeyAcceptsBothNamespaces(t *testing.T) {
	t.Parallel()

	if err := validateLogicalKey(strings.Repeat("ab", 32)); err != nil {
		t.Errorf("committed key must be accepted, got %v", err)
	}
	if err := validateLogicalKey("tmp/" + strings.Repeat("a", 64) + "/cd"); err != nil {
		t.Errorf("temp token must be accepted, got %v", err)
	}
	if err := validateLogicalKey("ping/0123456789abcdef"); err == nil {
		t.Error("probe-style key must be rejected")
	}
}

func TestPhysicalMapping(t *testing.T) {
	t.Parallel()

	s := &s3Store{bucket: "test-bucket", prefix: "vfs/local"}
	if got := s.physical("tmp/ab/cd"); got != "vfs/local/tmp/ab/cd" {
		t.Errorf("physical(tmp token) = %q", got)
	}
	if got := s.physical(strings.Repeat("ab", 32)); got != "vfs/local/"+strings.Repeat("ab", 32) {
		t.Errorf("physical(committed key) = %q", got)
	}
	if got := s.physical("ping/0123456789abcdef"); got != "vfs/local/ping/0123456789abcdef" {
		t.Errorf("physical(probe key) = %q", got)
	}
}
