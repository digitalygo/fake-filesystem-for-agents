package s3prefix_test

import (
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/s3prefix"
)

func TestValidate_AcceptsCanonicalPrefixes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		prefix string
	}{
		{"task example", "vfs/alpha"},
		{"single segment", "vfs"},
		{"single character", "a"},
		{"single digit", "0"},
		{"hyphenated segments", "vfs/alpha-beta"},
		{"trailing hyphen in segment", "vfs/alpha-"},
		{"digits allowed", "v1fs2/x9y8"},
		{"deep nesting", "a/b/c/d/e"},
		{"max length", strings.Repeat("a", s3prefix.MaxLen)},
		{"max length with separators", strings.Repeat("ab/", 42) + "ab"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := s3prefix.Validate(tt.prefix); err != nil {
				t.Errorf("Validate(%q) = %v, want nil", tt.prefix, err)
			}
		})
	}
}

func TestValidate_RejectsNonCanonicalPrefixes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		prefix string
	}{
		{"empty", ""},
		{"too long", strings.Repeat("a", s3prefix.MaxLen+1)},
		{"leading slash", "/vfs"},
		{"trailing slash", "vfs/"},
		{"repeated slash", "vfs//alpha"},
		{"only slashes", "//"},
		{"uppercase", "VFS"},
		{"mixed case", "vfs/Alpha"},
		{"dot segment", "vfs/../escape"},
		{"dot in segment", "vfs.alpha"},
		{"trailing dot", "vfs."},
		{"whitespace inside", "vfs alpha"},
		{"leading whitespace", " vfs"},
		{"trailing whitespace", "vfs "},
		{"tab", "vfs\talpha"},
		{"newline", "vfs\nalpha"},
		{"percent encoding", "vfs%2Falpha"},
		{"lone percent", "vfs%"},
		{"hyphen at segment start", "vfs/-alpha"},
		{"only hyphen segment", "-"},
		{"underscore", "vfs_alpha"},
		{"plus", "vfs+alpha"},
		{"equals", "vfs=alpha"},
		{"question mark", "vfs?alpha"},
		{"hash", "vfs#alpha"},
		{"colon", "vfs:alpha"},
		{"backslash", "vfs\\alpha"},
		{"non-ascii", "vfs/ä"},
		{"emoji", "vfs/📁"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := s3prefix.Validate(tt.prefix); err == nil {
				t.Errorf("Validate(%q) = nil, want error", tt.prefix)
			}
		})
	}
}

func TestValidate_ErrorsDoNotEchoInput(t *testing.T) {
	t.Parallel()

	for _, prefix := range []string{"", "/secret/leak", "vfs/%2Fetc", strings.Repeat("x", 200)} {
		err := s3prefix.Validate(prefix)
		if err == nil {
			t.Fatalf("Validate(%q) = nil, want error", prefix)
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "leak") || strings.Contains(err.Error(), "etc") {
			t.Errorf("error message echoes input value: %s", err)
		}
	}
}
