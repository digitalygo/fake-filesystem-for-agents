// Package path provides POSIX path validation, canonicalization, and ltree encoding.
package path

import (
	"encoding/hex"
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

	c := Canonical(p)

	parts := strings.Split(c, "/")
	for _, seg := range parts {
		if seg == "" {
			continue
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

	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}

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

// Base returns the last segment of a canonical path.
func Base(p string) string {
	if p == "/" {
		return ""
	}
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

const rootLabel = "root"
const ltreeSegmentPrefix = "s_"
const maxLtreeLabelLen = 256
const maxRawSegmentBytes = (maxLtreeLabelLen - len(ltreeSegmentPrefix)) / 2

// RootLabel returns the constant ltree root label.
func RootLabel() string {
	return rootLabel
}

// EncodeSegment encodes a single path segment into its ltree label
// representation using the "s_<hex-utf8-bytes>" format. Returns an error
// if the segment is empty or if its UTF-8 encoding exceeds the ltree
// label length limit.
func EncodeSegment(seg string) (string, error) {
	raw := []byte(seg)
	if len(raw) == 0 {
		return "", fmt.Errorf("path: cannot encode empty segment")
	}
	if len(raw) > maxRawSegmentBytes {
		return "", fmt.Errorf("path: segment length %d exceeds ltree label limit of %d bytes", len(raw), maxRawSegmentBytes)
	}
	return ltreeSegmentPrefix + hex.EncodeToString(raw), nil
}

// DecodeSegment decodes an ltree segment label back into its original path
// segment string. Expects the "s_<hex>" format.
func DecodeSegment(encoded string) (string, error) {
	if !strings.HasPrefix(encoded, ltreeSegmentPrefix) {
		return "", fmt.Errorf("path: invalid ltree segment encoding %q", encoded)
	}
	hexPart := encoded[len(ltreeSegmentPrefix):]
	if len(hexPart) == 0 {
		return "", fmt.Errorf("path: empty hex in ltree segment %q", encoded)
	}
	if len(hexPart)%2 != 0 {
		return "", fmt.Errorf("path: odd-length hex in ltree segment %q", encoded)
	}
	raw, err := hex.DecodeString(hexPart)
	if err != nil {
		return "", fmt.Errorf("path: invalid hex in ltree segment %q: %w", encoded, err)
	}
	return string(raw), nil
}

// ToLTREE converts a canonical POSIX path to its ltree representation.
// The root path "/" maps to the root label alone.
func ToLTREE(p string) (string, error) {
	c, err := Validate(p)
	if err != nil {
		return "", fmt.Errorf("path: ToLTREE: %w", err)
	}
	if c == "/" {
		return rootLabel, nil
	}
	segments := strings.Split(c, "/")
	parts := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		encoded, err := EncodeSegment(seg)
		if err != nil {
			return "", fmt.Errorf("path: ToLTREE segment %q: %w", seg, err)
		}
		parts = append(parts, encoded)
	}
	return rootLabel + "." + strings.Join(parts, "."), nil
}

// FromLTREE converts an ltree path back into a canonical POSIX path.
func FromLTREE(lt string) (string, error) {
	if lt == "" {
		return "", fmt.Errorf("path: empty ltree")
	}
	parts := strings.Split(lt, ".")
	if parts[0] != rootLabel {
		return "", fmt.Errorf("path: ltree must start with root label %q, got %q", rootLabel, parts[0])
	}
	if len(parts) == 1 {
		return "/", nil
	}
	var pathParts []string
	for _, part := range parts[1:] {
		if part == "" {
			return "", fmt.Errorf("path: empty segment in ltree %q", lt)
		}
		decoded, err := DecodeSegment(part)
		if err != nil {
			return "", fmt.Errorf("path: FromLTREE: %w", err)
		}
		pathParts = append(pathParts, decoded)
	}
	return "/" + strings.Join(pathParts, "/"), nil
}
