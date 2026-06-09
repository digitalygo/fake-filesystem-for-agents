// Package domain defines the core domain types for the virtual filesystem.
// Plan 1 bootstrap: basic types only — full domain model in later plans.
package domain

// NodeKind represents the type of a virtual filesystem node.
type NodeKind string

const (
	// KindFile is a regular file.
	KindFile NodeKind = "file"
	// KindDirectory is a directory.
	KindDirectory NodeKind = "directory"
)

// IsValid reports whether k is a recognized NodeKind.
func (k NodeKind) IsValid() bool {
	switch k {
	case KindFile, KindDirectory:
		return true
	default:
		return false
	}
}
