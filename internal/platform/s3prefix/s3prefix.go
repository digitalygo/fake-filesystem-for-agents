// Package s3prefix implements canonical validation for the mandatory S3 key
// prefix namespace that scopes every physical blob object key. The prefix is
// used verbatim: no normalization, percent decoding, or cleanup is applied.
package s3prefix

import (
	"errors"
	"fmt"
	"strings"
)

// MaxLen is the maximum total length of a canonical prefix.
const MaxLen = 128

// Validate reports whether prefix matches the canonical grammar:
//
//   - 1..128 characters in total;
//   - slash-separated segments;
//   - each segment starts with a lowercase alphanumeric character followed
//     only by lowercase alphanumeric characters or hyphens.
//
// Leading, trailing, and repeated slashes, dots, uppercase letters,
// whitespace, and percent encodings are rejected. Error messages describe the
// violated rule without echoing the input value.
func Validate(prefix string) error {
	if prefix == "" {
		return errors.New("s3prefix: must not be empty")
	}
	if len(prefix) > MaxLen {
		return fmt.Errorf("s3prefix: exceeds %d characters", MaxLen)
	}
	for i, seg := range strings.Split(prefix, "/") {
		if err := validateSegment(seg); err != nil {
			return fmt.Errorf("s3prefix: segment %d: %w", i+1, err)
		}
	}
	return nil
}

func validateSegment(seg string) error {
	if seg == "" {
		return errors.New("must not be empty (no leading, trailing, or repeated slashes)")
	}
	if !isLowerAlnum(seg[0]) {
		return errors.New("must start with a lowercase alphanumeric character")
	}
	for i := 1; i < len(seg); i++ {
		if seg[i] != '-' && !isLowerAlnum(seg[i]) {
			return errors.New("must contain only lowercase alphanumerics or hyphens")
		}
	}
	return nil
}

func isLowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}
