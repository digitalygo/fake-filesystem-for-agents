// Package path provides POSIX path validation and canonicalization.
// Plan 1 bootstrap: core normalization and segment-level validation.
// Extended in later plans with ltree encoding.
package path

import (
	"fmt"
	"strings"
)

// Validate checks that p is an absolute POSIX path, rejects "." and ".."
// segments anywhere (including trailing), canonicalizes the result, and
// returns it. Filenames containing dots as part of the name (e.g. "...",
// "file.txt.") are allowed; only the exact segments "." and ".." are blocked.
func Validate(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("path: empty string is not a valid path")
	}
	if p[0] != '/' {
		return "", fmt.Errorf("path: must be absolute, got %q", p)
	}

	// Canonicalize first so repeated slashes don't produce empty segments.
	c := Canonical(p)

	// Split into segments and reject "." and ".." as complete segments.
	// Skip the leading empty segment from splitting "/".
	parts := strings.Split(c, "/")
	for _, seg := range parts {
		if seg == "" {
			continue // leading/trailing empty from root or trailing slash
		}
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("path: relative segments not allowed in %q", p)
		}
	}

	return c, nil
}

// Canonical normalizes a path by collapsing repeated slashes and removing
// trailing slashes (except for root).
func Canonical(p string) string {
	if p == "/" {
		return "/"
	}

	// Collapse repeated slashes.
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}

	// Strip trailing slash unless it's the root.
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "/"
	}

	return p
}

// IsRoot reports whether p is the root path.
func IsRoot(p string) bool {
	return p == "/"
}

// Parent returns the parent directory of p, or "/" if p is already root-level.
// p must be canonical.
func Parent(p string) string {
	if p == "/" {
		return "/"
	}
	idx := strings.LastIndex(p, "/")
	if idx <= 0 {
		return "/"
	}
	return p[:idx]
}
