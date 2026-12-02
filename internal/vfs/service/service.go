// Package service provides the virtual filesystem command orchestration.
package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/converter"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/blob"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/repository"
)

// Converter is the conversion client interface, defined locally for clarity.
type Converter = converter.Converter

// Service orchestrates virtual filesystem commands.
type Service struct {
	converter Converter
	repo      repository.Repository
	blob      blob.Store
}

// New creates a Service backed by the given repository and blob store.
func New(repo repository.Repository, blob blob.Store) *Service {
	return &Service{
		repo: repo,
		blob: blob,
	}
}

// SetConverter injects the conversion client. If nil, conversion commands fail.
func (s *Service) SetConverter(c Converter) {
	s.converter = c
}

func (s *Service) converterClient() Converter {
	return s.converter
}

// CommandError represents a command-level failure that should be returned
// as HTTP 200 with stable shell-style error text in the response field.
type CommandError struct {
	Text string
}

func (e *CommandError) Error() string { return e.Text }

// NewCommandError creates a command-level error.
func NewCommandError(text string) *CommandError {
	return &CommandError{Text: text}
}

// CommandResult is the unified response envelope for non-streaming commands.
type CommandResult struct {
	Response  string    `json:"response"`
	Truncated bool      `json:"truncated,omitempty"`
	JobID     string    `json:"job_id,omitempty"`
	Status    string    `json:"status,omitempty"`
	Mutation  *Mutation `json:"mutation,omitempty"`
}

// BinaryResult holds streaming binary response data.
type BinaryResult struct {
	Reader      io.ReadCloser
	ContentType string
	Size        int64
	Filename    string
}

// Ping checks repository connectivity.
func (s *Service) Ping(ctx context.Context) error {
	return s.repo.Ping(ctx)
}

// PingBlob checks blob storage connectivity.
func (s *Service) PingBlob(ctx context.Context) error {
	return s.blob.Ping(ctx)
}

// LSPath lists entries at the given path.
func (s *Service) LSPath(ctx context.Context, p string) (CommandResult, error) {
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("ls: cannot access '%s': No such file or directory", p), nil
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("ls: %w", err)
	}
	if node == nil {
		return errResult("ls: cannot access '%s': No such file or directory", normalized), nil
	}

	if node.Kind == domain.KindDirectory {
		children, err := s.repo.ListChildren(ctx, normalized)
		if err != nil {
			return CommandResult{}, fmt.Errorf("ls: %w", err)
		}
		if len(children) == 0 {
			return CommandResult{Response: ""}, nil
		}
		sort.Slice(children, func(i, j int) bool { return children[i].Name < children[j].Name })
		var out strings.Builder
		for i, c := range children {
			if i > 0 {
				out.WriteString("\n")
			}
			out.WriteString(c.Name)
		}
		return CommandResult{Response: out.String()}, nil
	}

	return CommandResult{Response: node.Name}, nil
}

// ReadFile reads a range of lines from a text file.
func (s *Service) ReadFile(ctx context.Context, p string, from, to int) (CommandResult, error) {
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("read_file: %v", err), nil
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("read_file: %w", err)
	}
	if node == nil {
		return errResult("read_file: %s: No such file or directory", normalized), nil
	}
	if node.Kind == domain.KindDirectory {
		return errResult("read_file: %s: Is a directory", normalized), nil
	}
	if isBinaryNode(node) {
		return errResult("read_file: %s: Cannot display binary file content", normalized), nil
	}

	lines := splitLines(node.ContentText)
	total := len(lines)

	if from <= 0 && to <= 0 {
		from = 1
		to = 1000
	} else if from <= 0 {
		from = 1
	} else if to <= 0 {
		to = total
	}

	// Handle empty file.
	if total == 0 {
		return CommandResult{Response: ""}, nil
	}

	if from > to {
		return errResult("read_file: %s: invalid range %d-%d", normalized, from, to), nil
	}

	if from > total {
		return errResult("read_file: %s: line range %d-%d exceeds file length (%d lines)", normalized, from, to, total), nil
	}
	if to > total {
		to = total
	}

	if from > to {
		return errResult("read_file: %s: invalid range %d-%d", normalized, from, to), nil
	}

	result := lines[from-1 : to]
	truncated := to < total
	var out strings.Builder
	for _, l := range result {
		out.WriteString(l)
		out.WriteString("\n")
	}
	if truncated {
		out.WriteString(fmt.Sprintf("[output truncated after %d lines]\n", to-from+1))
	}

	return CommandResult{Response: out.String(), Truncated: truncated}, nil
}

// Touch creates an empty file or updates its timestamp.
func (s *Service) Touch(ctx context.Context, p string) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("touch: %v", err), nil
	}
	if path.IsRoot(normalized) {
		return errResult("touch: cannot touch root directory"), nil
	}

	existing, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("touch: %w", err)
	}

	if existing != nil {
		if err := s.repo.Update(ctx, existing); err != nil {
			return CommandResult{}, fmt.Errorf("touch: %w", err)
		}
		return CommandResult{Response: ""}, nil
	}

	parentPath := path.Parent(normalized)
	parent, err := s.repo.FindByPath(ctx, parentPath)
	if err != nil {
		return CommandResult{}, fmt.Errorf("touch: %w", err)
	}
	if parent == nil {
		return errResult("touch: cannot create '%s': No such file or directory", normalized), nil
	}
	if parent.Kind != domain.KindDirectory {
		return errResult("touch: cannot create '%s': Not a directory", normalized), nil
	}

	node := &repository.VFSNode{
		AbsolutePath: normalized,
		Kind:         domain.KindFile,
	}
	if err := s.repo.Create(ctx, node); err != nil {
		return CommandResult{}, fmt.Errorf("touch: %w", err)
	}
	return CommandResult{Response: ""}, nil
}

// Rm removes a file or directory.
func (s *Service) Rm(ctx context.Context, p string, recursive bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, true, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("rm: %v", err), nil
	}
	if path.IsRoot(normalized) {
		return errResult("rm: cannot remove root directory"), nil
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("rm: %w", err)
	}
	if node == nil {
		return errResult("rm: cannot remove '%s': No such file or directory", normalized), nil
	}

	if node.Kind == domain.KindDirectory && !recursive {
		hasChildren, err := s.repo.HasAnyDescendant(ctx, normalized)
		if err != nil {
			return CommandResult{}, fmt.Errorf("rm: %w", err)
		}
		if hasChildren {
			return errResult("rm: cannot remove '%s': Directory not empty", normalized), nil
		}
	}

	if err := s.repo.Delete(ctx, normalized); err != nil {
		return CommandResult{}, fmt.Errorf("rm: %w", err)
	}

	return CommandResult{Response: ""}, nil
}

// Cp copies a file or directory.
func (s *Service) Cp(ctx context.Context, src, dst string, recursive, overwrite bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, true, src, dst); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalizedSrc, err := path.Validate(src)
	if err != nil {
		return errResult("cp: invalid source: %v", err), nil
	}
	normalizedDst, err := path.Validate(dst)
	if err != nil {
		return errResult("cp: invalid destination: %v", err), nil
	}
	if path.IsRoot(normalizedSrc) {
		return errResult("cp: cannot copy root directory"), nil
	}

	// Begin transaction before any source/destination reads to prevent races.
	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		return CommandResult{}, fmt.Errorf("cp: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock source, destination, and destination parent scopes in deterministic order.
	dstParent := path.Parent(normalizedDst)
	scopes := sortScopes(normalizedSrc, normalizedDst, dstParent)
	for _, sc := range scopes {
		if sc != "/" {
			if err := tx.LockScope(ctx, sc); err != nil {
				return CommandResult{}, fmt.Errorf("cp: %w", err)
			}
		}
	}

	srcNode, err := tx.FindByPath(ctx, normalizedSrc)
	if err != nil {
		return CommandResult{}, fmt.Errorf("cp: %w", err)
	}
	if srcNode == nil {
		return errResult("cp: cannot stat '%s': No such file or directory", normalizedSrc), nil
	}

	if srcNode.Kind == domain.KindDirectory && !recursive {
		return errResult("cp: -r not specified; omitting directory '%s'", normalizedSrc), nil
	}

	existingDst, err := tx.FindByPath(ctx, normalizedDst)
	if err != nil {
		return CommandResult{}, fmt.Errorf("cp: %w", err)
	}

	if existingDst != nil {
		if !overwrite {
			return errResult("cp: cannot create '%s': File exists", normalizedDst), nil
		}
		if existingDst.Kind == domain.KindDirectory && srcNode.Kind == domain.KindFile {
			return errResult("cp: cannot overwrite directory '%s' with file", normalizedDst), nil
		}
		if srcNode.Kind == domain.KindDirectory && existingDst.Kind == domain.KindFile {
			return errResult("cp: cannot overwrite file '%s' with directory", normalizedDst), nil
		}
		if srcNode.Kind == domain.KindDirectory && existingDst.Kind == domain.KindDirectory {
			return errResult("cp: cannot overwrite directory '%s' with directory", normalizedDst), nil
		}
	}

	if dstParent != "/" {
		pn, err := tx.FindByPath(ctx, dstParent)
		if err != nil {
			return CommandResult{}, fmt.Errorf("cp: %w", err)
		}
		if pn == nil || pn.Kind != domain.KindDirectory {
			return errResult("cp: cannot create '%s': No such file or directory", normalizedDst), nil
		}
	}

	if srcNode.Kind == domain.KindFile {
		dstNode := &repository.VFSNode{
			AbsolutePath: normalizedDst,
			Kind:         domain.KindFile,
			ContentText:  srcNode.ContentText,
			BlobID:       srcNode.BlobID,
			SizeBytes:    srcNode.SizeBytes,
			MIMEType:     srcNode.MIMEType,
			Checksum:     srcNode.Checksum,
		}

		if overwrite && existingDst != nil {
			if err := tx.Delete(ctx, normalizedDst); err != nil {
				return CommandResult{}, fmt.Errorf("cp: %w", err)
			}
		}
		if err := tx.Create(ctx, dstNode); err != nil {
			return CommandResult{}, fmt.Errorf("cp: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return CommandResult{}, fmt.Errorf("cp: %w", err)
		}
		return CommandResult{Response: ""}, nil
	}

	// Directory copy: create dest dir, then copy all descendants atomically.
	descendants, err := tx.ListDescendants(ctx, normalizedSrc)
	if err != nil {
		return CommandResult{}, fmt.Errorf("cp: %w", err)
	}

	dstDir := &repository.VFSNode{
		AbsolutePath: normalizedDst,
		Kind:         domain.KindDirectory,
	}
	if err := tx.Create(ctx, dstDir); err != nil {
		return CommandResult{}, fmt.Errorf("cp: %w", err)
	}

	for _, d := range descendants {
		rel := strings.TrimPrefix(d.AbsolutePath, normalizedSrc)
		newPath := normalizedDst + rel
		newNode := &repository.VFSNode{
			AbsolutePath: newPath,
			Kind:         d.Kind,
			ContentText:  d.ContentText,
			BlobID:       d.BlobID,
			SizeBytes:    d.SizeBytes,
			MIMEType:     d.MIMEType,
			Checksum:     d.Checksum,
		}
		if err := tx.Create(ctx, newNode); err != nil {
			return CommandResult{}, fmt.Errorf("cp: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return CommandResult{}, fmt.Errorf("cp: %w", err)
	}

	return CommandResult{Response: ""}, nil
}

// Mv moves or renames a file or directory.
func (s *Service) Mv(ctx context.Context, src, dst string, overwrite bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, true, src, dst); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalizedSrc, err := path.Validate(src)
	if err != nil {
		return errResult("mv: invalid source: %v", err), nil
	}
	normalizedDst, err := path.Validate(dst)
	if err != nil {
		return errResult("mv: invalid destination: %v", err), nil
	}
	if path.IsRoot(normalizedSrc) {
		return errResult("mv: cannot move root directory"), nil
	}

	// Block moves into own descendants.
	if strings.HasPrefix(normalizedDst, normalizedSrc+"/") {
		return errResult("mv: cannot move '%s' into its own descendant '%s'", normalizedSrc, normalizedDst), nil
	}

	srcNode, err := s.repo.FindByPath(ctx, normalizedSrc)
	if err != nil {
		return CommandResult{}, fmt.Errorf("mv: %w", err)
	}
	if srcNode == nil {
		return errResult("mv: cannot stat '%s': No such file or directory", normalizedSrc), nil
	}

	if overwrite {
		existing, err := s.repo.FindByPath(ctx, normalizedDst)
		if err != nil {
			return CommandResult{}, fmt.Errorf("mv: %w", err)
		}
		if existing != nil {
			if existing.Kind == domain.KindDirectory && srcNode.Kind == domain.KindFile {
				return errResult("mv: cannot overwrite directory '%s' with file", normalizedDst), nil
			}
			if srcNode.Kind == domain.KindDirectory && existing.Kind == domain.KindFile {
				return errResult("mv: cannot overwrite file '%s' with directory", normalizedDst), nil
			}
			// Atomic overwrite: delete destination + move source in one transaction.
			tx, err := s.repo.BeginTx(ctx)
			if err != nil {
				return CommandResult{}, fmt.Errorf("mv: %w", err)
			}
			defer tx.Rollback(ctx)
			if err := tx.Delete(ctx, normalizedDst); err != nil {
				return CommandResult{}, fmt.Errorf("mv: %w", err)
			}
			if err := tx.MoveSubtree(ctx, normalizedSrc, normalizedDst); err != nil {
				return CommandResult{}, fmt.Errorf("mv: %w", err)
			}
			if err := tx.Commit(ctx); err != nil {
				return CommandResult{}, fmt.Errorf("mv: %w", err)
			}
			return CommandResult{Response: ""}, nil
		}
	}

	if err := s.repo.MoveSubtree(ctx, normalizedSrc, normalizedDst); err != nil {
		return CommandResult{}, fmt.Errorf("mv: %w", err)
	}

	return CommandResult{Response: ""}, nil
}

// Mkdir creates a directory.
func (s *Service) Mkdir(ctx context.Context, p string, parents bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("mkdir: %v", err), nil
	}
	if path.IsRoot(normalized) {
		return errResult("mkdir: cannot create directory '/': File exists"), nil
	}

	existing, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("mkdir: %w", err)
	}
	if existing != nil {
		if parents {
			return CommandResult{Response: ""}, nil
		}
		return errResult("mkdir: cannot create directory '%s': File exists", normalized), nil
	}

	if parents {
		// Create all missing parents.
		parts := splitPath(normalized)
		for i := 1; i <= len(parts); i++ {
			subPath := "/" + strings.Join(parts[:i], "/")
			en, err := s.repo.FindByPath(ctx, subPath)
			if err != nil {
				return CommandResult{}, fmt.Errorf("mkdir: %w", err)
			}
			if en != nil {
				if en.Kind != domain.KindDirectory {
					return errResult("mkdir: cannot create directory '%s': Not a directory", subPath), nil
				}
				continue
			}
			dirNode := &repository.VFSNode{
				AbsolutePath: subPath,
				Kind:         domain.KindDirectory,
			}
			if err := s.repo.Create(ctx, dirNode); err != nil {
				return CommandResult{}, fmt.Errorf("mkdir: %w", err)
			}
		}
		return CommandResult{Response: ""}, nil
	}

	parentPath := path.Parent(normalized)
	parent, err := s.repo.FindByPath(ctx, parentPath)
	if err != nil {
		return CommandResult{}, fmt.Errorf("mkdir: %w", err)
	}
	if parent == nil || parent.Kind != domain.KindDirectory {
		return errResult("mkdir: cannot create directory '%s': No such file or directory", normalized), nil
	}

	dirNode := &repository.VFSNode{
		AbsolutePath: normalized,
		Kind:         domain.KindDirectory,
	}
	if err := s.repo.Create(ctx, dirNode); err != nil {
		return CommandResult{}, fmt.Errorf("mkdir: %w", err)
	}

	return CommandResult{Response: ""}, nil
}

// Tree renders an ASCII tree.
func (s *Service) Tree(ctx context.Context, p string, maxDepth, maxNodes int) (CommandResult, error) {
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("tree: %v", err), nil
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("tree: %w", err)
	}
	if node == nil {
		return errResult("tree: '%s': No such file or directory", normalized), nil
	}

	if maxDepth <= 0 {
		maxDepth = 8
	}
	if maxNodes <= 0 {
		maxNodes = 2000
	}

	if node.Kind == domain.KindFile {
		return CommandResult{Response: node.Name + "\n"}, nil
	}

	descendants, hasMore, err := s.repo.ListDescendantsBounded(ctx, normalized, maxNodes)
	if err != nil {
		return CommandResult{}, fmt.Errorf("tree: %w", err)
	}

	sort.Slice(descendants, func(i, j int) bool {
		return descendants[i].AbsolutePath < descendants[j].AbsolutePath
	})

	var out strings.Builder
	out.WriteString(normalized)
	out.WriteString("\n")

	truncated := hasMore
	nodeCount := 1

	type entry struct {
		node  *repository.VFSNode
		depth int
		last  bool
	}
	var stack []entry

	children := filterImmediateChildren(descendants, normalized)
	sort.Slice(children, func(i, j int) bool { return children[i].AbsolutePath < children[j].AbsolutePath })
	for i := range children {
		stack = append(stack, entry{node: children[len(children)-1-i], depth: 1, last: i == len(children)-1})
	}

	for len(stack) > 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if e.depth > maxDepth {
			truncated = true
			continue
		}

		nodeCount++
		if nodeCount > maxNodes {
			truncated = true
			break
		}

		prefix := ""
		for d := 1; d < e.depth; d++ {
			prefix += "│   "
		}
		if e.last {
			prefix += "└── "
		} else {
			prefix += "├── "
		}

		displayName := e.node.Name
		if e.node.Kind == domain.KindDirectory {
			displayName += "/"
		}
		out.WriteString(prefix)
		out.WriteString(displayName)
		out.WriteString("\n")

		if e.node.Kind == domain.KindDirectory {
			subChildren := filterImmediateChildren(descendants, e.node.AbsolutePath)
			sort.Slice(subChildren, func(i, j int) bool {
				return subChildren[i].AbsolutePath < subChildren[j].AbsolutePath
			})
			for i := range subChildren {
				stack = append(stack, entry{
					node:  subChildren[len(subChildren)-1-i],
					depth: e.depth + 1,
					last:  i == len(subChildren)-1,
				})
			}
		}
	}

	if truncated {
		out.WriteString("[tree output truncated]\n")
	}

	return CommandResult{Response: out.String(), Truncated: truncated}, nil
}

func filterImmediateChildren(nodes []*repository.VFSNode, parentPath string) []*repository.VFSNode {
	var children []*repository.VFSNode
	prefix := parentPath
	if prefix != "/" {
		prefix += "/"
	}
	for _, n := range nodes {
		if !strings.HasPrefix(n.AbsolutePath, prefix) {
			continue
		}
		rest := strings.TrimPrefix(n.AbsolutePath, prefix)
		if strings.Contains(rest, "/") {
			continue
		}
		children = append(children, n)
	}
	return children
}

// EditFile edits a file with replace_range or append mode.
func (s *Service) EditFile(ctx context.Context, p, mode, oldText, newText string) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("edit_file: %v", err), nil
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("edit_file: %w", err)
	}
	if node == nil {
		return errResult("edit_file: %s: No such file or directory", normalized), nil
	}
	if node.Kind == domain.KindDirectory {
		return errResult("edit_file: %s: Is a directory", normalized), nil
	}
	if isBinaryNode(node) {
		return errResult("edit_file: %s: Cannot edit binary file", normalized), nil
	}
	if node.BlobID != nil {
		return errResult("edit_file: %s: Cannot edit blob-backed file; use write_file to replace", normalized), nil
	}

	switch mode {
	case "replace_range":
		return s.editReplaceRange(ctx, node, oldText, newText)
	case "append":
		return s.editAppend(ctx, node, newText)
	default:
		return errResult("edit_file: unknown mode '%s'", mode), nil
	}
}

func (s *Service) editReplaceRange(ctx context.Context, node *repository.VFSNode, oldText, newText string) (CommandResult, error) {
	if oldText == "" {
		return errResult("edit_file: old_text_value must not be empty"), nil
	}

	content := node.ContentText
	count := strings.Count(content, oldText)
	if count == 0 {
		return errResult("edit_file: pattern not found in '%s'", node.AbsolutePath), nil
	}
	if count > 1 {
		return errResult("edit_file: pattern is ambiguous (%d matches) in '%s'; no changes applied", count, node.AbsolutePath), nil
	}

	node.ContentText = strings.Replace(content, oldText, newText, 1)
	if err := s.repo.Update(ctx, node); err != nil {
		return CommandResult{}, fmt.Errorf("edit_file: %w", err)
	}
	return CommandResult{Response: ""}, nil
}

func (s *Service) editAppend(ctx context.Context, node *repository.VFSNode, newText string) (CommandResult, error) {
	node.ContentText += newText
	if err := s.repo.Update(ctx, node); err != nil {
		return CommandResult{}, fmt.Errorf("edit_file: %w", err)
	}
	return CommandResult{Response: ""}, nil
}

// GetFileBinary retrieves binary file content for streaming.
func (s *Service) GetFileBinary(ctx context.Context, p string) (*BinaryResult, error) {
	normalized, err := path.Validate(p)
	if err != nil {
		return nil, NewCommandError("get_file_binary: " + err.Error())
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return nil, fmt.Errorf("get_file_binary: %w", err)
	}
	if node == nil {
		return nil, NewCommandError(fmt.Sprintf("%s: No such file or directory", normalized))
	}
	if node.Kind == domain.KindDirectory {
		return nil, NewCommandError(fmt.Sprintf("%s: Is a directory", normalized))
	}

	if node.BlobID != nil {
		blobRec, err := s.repo.FindBlob(ctx, *node.BlobID)
		if err != nil {
			return nil, fmt.Errorf("get_file_binary: %w", err)
		}
		if blobRec == nil {
			// Blob record missing, fall through to text content
		} else {
			rc, err := s.blob.Open(ctx, blobRec.StorageKey)
			if err != nil {
				return nil, fmt.Errorf("get_file_binary: %w", err)
			}
			return &BinaryResult{
				Reader:      rc,
				ContentType: node.MIMEType,
				Size:        node.SizeBytes,
				Filename:    node.Name,
			}, nil
		}
	}

	// Fall back to text content as binary.
	content := node.ContentText
	return &BinaryResult{
		Reader:      io.NopCloser(strings.NewReader(content)),
		ContentType: "text/plain",
		Size:        int64(len(content)),
		Filename:    node.Name,
	}, nil
}

// WriteFile writes content to a file.
func (s *Service) WriteFile(ctx context.Context, p, contentText, contentBinary string, overwrite bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("write_file: %v", err), nil
	}
	if path.IsRoot(normalized) {
		return errResult("write_file: cannot write to root"), nil
	}
	if contentText == "" && contentBinary == "" {
		return errResult("write_file: at least one of content_text or content_binary is required"), nil
	}

	var decoded []byte
	var tempToken string
	if contentBinary != "" {
		decoded, err = base64.StdEncoding.DecodeString(contentBinary)
		if err != nil {
			return errResult("write_file: invalid base64 content_binary"), nil
		}
		tempToken, err = s.blob.TempUpload(ctx, bytes.NewReader(decoded), int64(len(decoded)))
		if err != nil {
			return CommandResult{}, fmt.Errorf("write_file: %w", err)
		}
		// Register before deferring rollback so cleanup runs after the transaction releases its locks.
		defer func() {
			if tempToken != "" {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				_ = s.blob.AbortTemp(cleanupCtx, tempToken)
			}
		}()
	}

	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		return CommandResult{}, fmt.Errorf("write_file: %w", err)
	}
	defer tx.Rollback(ctx)

	parentPath := path.Parent(normalized)
	if err := tx.LockScope(ctx, normalized); err != nil {
		return CommandResult{}, fmt.Errorf("write_file: %w", err)
	}

	parent, err := tx.FindByPath(ctx, parentPath)
	if err != nil {
		if errors.Is(err, repository.ErrManagedDenied) {
			return errResult("managed namespace access denied"), nil
		}
		return CommandResult{}, fmt.Errorf("write_file: %w", err)
	}
	if parent == nil || parent.AbsolutePath != parentPath || parent.Kind != domain.KindDirectory {
		return errResult("write_file: cannot create '%s': No such file or directory", normalized), nil
	}

	existing, err := tx.FindByPathForUpdate(ctx, normalized)
	if err != nil {
		if errors.Is(err, repository.ErrManagedDenied) {
			return errResult("managed namespace access denied"), nil
		}
		return CommandResult{}, fmt.Errorf("write_file: %w", err)
	}
	if existing != nil && existing.AbsolutePath != normalized {
		existing = nil
	}

	if existing != nil {
		if !overwrite {
			return errResult("write_file: cannot create '%s': File exists", normalized), nil
		}
		if existing.Kind == domain.KindDirectory {
			return errResult("write_file: '%s': Is a directory", normalized), nil
		}
	} else {
		parent, err = tx.FindByPathForShare(ctx, parentPath)
		if err != nil {
			if errors.Is(err, repository.ErrManagedDenied) {
				return errResult("managed namespace access denied"), nil
			}
			return CommandResult{}, fmt.Errorf("write_file: %w", err)
		}
		if parent == nil || parent.AbsolutePath != parentPath || parent.Kind != domain.KindDirectory {
			return errResult("write_file: cannot create '%s': No such file or directory", normalized), nil
		}
	}

	var blobID *string
	var sizeBytes int64
	var mimeType string
	if tempToken != "" {
		key, err := s.blob.CommitTemp(ctx, tempToken)
		if err != nil {
			return CommandResult{}, fmt.Errorf("write_file: %w", err)
		}
		tempToken = ""
		blobRec := &repository.BlobRecord{
			StorageKey: key,
			SizeBytes:  int64(len(decoded)),
			MIMEType:   "application/octet-stream",
		}
		if err := tx.CreateBlob(ctx, blobRec); err != nil {
			return CommandResult{}, fmt.Errorf("write_file: %w", err)
		}
		blobID = &blobRec.ID
		sizeBytes = int64(len(decoded))
		mimeType = "application/octet-stream"
	}

	textContent := contentText
	var nodeID string
	var kind string
	if existing != nil {
		existing.ContentText = textContent
		existing.BlobID = blobID
		existing.SizeBytes = sizeBytes
		existing.MIMEType = mimeType
		existing.Checksum = ""
		if err := tx.UpdateFileAtPath(ctx, existing, normalized); err != nil {
			if errors.Is(err, repository.ErrManagedDenied) {
				return errResult("managed namespace access denied"), nil
			}
			return CommandResult{}, fmt.Errorf("write_file: %w", err)
		}
		nodeID = existing.ID
		kind = MutationUpdated
	} else {
		size := int64(len(textContent))
		if sizeBytes > 0 {
			size = sizeBytes
		}
		mt := "text/plain"
		if mimeType != "" {
			mt = mimeType
		}
		parentID := parent.ID
		node := &repository.VFSNode{
			ParentID:     &parentID,
			AbsolutePath: normalized,
			Kind:         domain.KindFile,
			ContentText:  textContent,
			BlobID:       blobID,
			SizeBytes:    size,
			MIMEType:     mt,
		}
		if err := tx.CreateBounded(ctx, node); err != nil {
			if errors.Is(err, repository.ErrManagedDenied) {
				return errResult("managed namespace access denied"), nil
			}
			if errors.Is(err, repository.ErrFileExists) {
				return errResult("write_file: cannot create '%s': File exists", normalized), nil
			}
			return CommandResult{}, fmt.Errorf("write_file: %w", err)
		}
		nodeID = node.ID
		kind = MutationCreated
	}

	if err := tx.Commit(ctx); err != nil {
		return CommandResult{}, fmt.Errorf("write_file: %w", err)
	}
	if nodeID == "" {
		return CommandResult{}, fmt.Errorf("write_file: file identity missing")
	}
	return CommandResult{Response: "", Mutation: &Mutation{Kind: kind, Path: normalized, FileID: FileIDForNode(nodeID)}}, nil
}

// Glob finds files matching a glob pattern.
func (s *Service) Glob(ctx context.Context, pattern string, limit int) (CommandResult, error) {
	if pattern == "" {
		return errResult("glob: pattern must not be empty"), nil
	}

	if limit <= 0 {
		limit = 1000
	}

	// Determine root path from pattern.
	rootPath := findGlobRoot(pattern)
	normalized, err := path.Validate(rootPath)
	if err != nil {
		return errResult("glob: invalid pattern root: %v", err), nil
	}

	if limit <= 0 {
		limit = 1000
	}

	// Always scan up to the server cap (1000 nodes); the caller's limit
	// controls match count only.  Using the caller's limit as the DB scan
	// limit was wrong: a small limit (e.g. 2) could skip matching files
	// when the first N ltree-ordered descendants are non-matching nodes
	// (e.g. directories from earlier operations).
	const globScanCap = 1000
	descendants, _, err := s.repo.ListDescendantsBounded(ctx, normalized, globScanCap)
	if err != nil {
		return CommandResult{}, fmt.Errorf("glob: %w", err)
	}

	rootNode, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("glob: %w", err)
	}
	if rootNode != nil {
		descendants = append([]*repository.VFSNode{rootNode}, descendants...)
	}

	sort.Slice(descendants, func(i, j int) bool {
		return descendants[i].AbsolutePath < descendants[j].AbsolutePath
	})

	var matches []string
	for _, d := range descendants {
		if matchGlob(pattern, d.AbsolutePath) {
			matches = append(matches, d.AbsolutePath)
			if len(matches) >= limit {
				break
			}
		}
	}

	var out strings.Builder
	for i, m := range matches {
		if i > 0 {
			out.WriteString("\n")
		}
		out.WriteString(m)
	}
	if len(matches) >= limit {
		out.WriteString("\n[output truncated after ")
		out.WriteString(fmt.Sprintf("%d", limit))
		out.WriteString(" matches]")
	}

	return CommandResult{Response: out.String()}, nil
}

// Grep searches for a pattern in text files under a path.
func (s *Service) Grep(ctx context.Context, pattern, p string, useRegex, ignoreCase bool, includeGlob string, limit int) (CommandResult, error) {
	if pattern == "" {
		return errResult("grep: pattern must not be empty"), nil
	}

	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("grep: %v", err), nil
	}

	if limit <= 0 {
		limit = 200
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("grep: %w", err)
	}
	if node == nil {
		return errResult("grep: %s: No such file or directory", normalized), nil
	}

	var descendants []*repository.VFSNode
	if node.Kind == domain.KindFile {
		descendants = []*repository.VFSNode{node}
	} else {
		// Use the server cap as a scan limit, not the caller's match limit.
		// A small caller limit (e.g. 5 matches) would otherwise scan too few
		// nodes and miss matches when early ltree-ordered descendants are
		// non-matching files or directories.
		const grepScanCap = 200
		scanLimit := grepScanCap
		var hasMore bool
		descendants, hasMore, err = s.repo.ListDescendantsBounded(ctx, normalized, scanLimit)
		if err != nil {
			return CommandResult{}, fmt.Errorf("grep: %w", err)
		}
		_ = hasMore // truncation is handled by the per-match limit below
	}

	var re *regexp.Regexp
	if useRegex {
		flags := ""
		if ignoreCase {
			flags = "(?i)"
		}
		re, err = regexp.Compile(flags + pattern)
		if err != nil {
			return errResult("grep: invalid regex pattern: %v", err), nil
		}
	}

	searchPattern := pattern
	if ignoreCase && !useRegex {
		searchPattern = strings.ToLower(pattern)
	}

	sort.Slice(descendants, func(i, j int) bool {
		return descendants[i].AbsolutePath < descendants[j].AbsolutePath
	})

	var out strings.Builder
	matchCount := 0
	truncated := false

	for _, d := range descendants {
		if d.Kind != domain.KindFile {
			continue
		}
		if isBinaryNode(d) {
			continue
		}
		if includeGlob != "" {
			if !matchGlob(includeGlob, d.AbsolutePath) {
				continue
			}
		}

		lines := splitLines(d.ContentText)
		for lineNum, line := range lines {
			matched := false
			if useRegex {
				matched = re.MatchString(line)
			} else if ignoreCase {
				matched = strings.Contains(strings.ToLower(line), searchPattern)
			} else {
				matched = strings.Contains(line, pattern)
			}

			if matched {
				if matchCount >= limit {
					truncated = true
					break
				}
				if matchCount > 0 {
					out.WriteString("\n")
				}
				out.WriteString(fmt.Sprintf("%s:%d: %s", d.AbsolutePath, lineNum+1, line))
				matchCount++
			}
		}
		if truncated {
			break
		}
	}

	if truncated {
		out.WriteString(fmt.Sprintf("\n[output truncated after %d matches]", limit))
	}

	return CommandResult{Response: out.String(), Truncated: truncated}, nil
}

// GetFileMetadata returns file metadata.
func (s *Service) GetFileMetadata(ctx context.Context, p string) (CommandResult, error) {
	normalized, err := path.Validate(p)
	if err != nil {
		return errResult("stat: %v", err), nil
	}

	node, err := s.repo.FindByPath(ctx, normalized)
	if err != nil {
		return CommandResult{}, fmt.Errorf("stat: %w", err)
	}
	if node == nil {
		return errResult("stat: cannot stat '%s': No such file or directory", normalized), nil
	}

	kind := "file"
	if node.Kind == domain.KindDirectory {
		kind = "directory"
	}
	size := node.SizeBytes
	if node.Kind == domain.KindFile {
		size = int64(len(node.ContentText))
		if node.SizeBytes > 0 {
			size = node.SizeBytes
		}
	}

	response := fmt.Sprintf("  File: %s\n  Size: %d\t Type: %s\n  MIME: %s",
		normalized, size, kind, node.MIMEType)
	if node.BlobID != nil {
		response += fmt.Sprintf("\n  Blob: yes")
	}
	response += fmt.Sprintf("\n  Created: %s\n  Modified: %s",
		node.CreatedAt.Format("2006-01-02 15:04:05"),
		node.UpdatedAt.Format("2006-01-02 15:04:05"))

	return CommandResult{Response: response}, nil
}

// ── helpers ───────────────────────────────────────────────────────────────

func errResult(format string, args ...any) CommandResult {
	return CommandResult{Response: strings.TrimSpace(fmt.Sprintf(format, args...))}
}

// sortScopes returns a deterministic lock ordering for the given paths.
func sortScopes(paths ...string) []string {
	seen := map[string]bool{}
	var result []string
	for _, p := range paths {
		if p == "" || p == "/" || seen[p] {
			continue
		}
		seen[p] = true
		result = append(result, p)
	}
	sort.Strings(result)
	return result
}

// ancestorScopes returns the full ancestor scope for a path, including the
// path itself and its direct parent. This matches createLocked's internal
// lock order (path + all ancestors) to prevent lock-ordering deadlocks.
func ancestorScopes(p, parent string) []string {
	out := []string{p, parent}
	for cur := path.Parent(parent); cur != "/"; cur = path.Parent(cur) {
		out = append(out, cur)
	}
	return out
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func splitPath(p string) []string {
	if p == "/" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(p, "/"), "/")
}

func isBinaryNode(node *repository.VFSNode) bool {
	if node == nil {
		return false
	}
	if node.BlobID != nil && node.ContentText == "" {
		return true
	}
	return false
}

func findGlobRoot(pattern string) string {
	// Find the longest prefix that doesn't contain *, ?, or **
	parts := strings.Split(pattern, "/")
	var rootParts []string
	for _, part := range parts {
		if strings.ContainsAny(part, "*?") || part == "**" {
			break
		}
		rootParts = append(rootParts, part)
	}
	if len(rootParts) == 0 || (len(rootParts) == 1 && rootParts[0] == "") {
		return "/"
	}
	return strings.Join(rootParts, "/")
}

func matchGlob(pattern, target string) bool {
	// If pattern is relative (no leading /), match against the file name only.
	if !strings.HasPrefix(pattern, "/") {
		base := path.Base(target)
		return matchSingle(pattern, base)
	}

	patternParts := strings.Split(pattern, "/")
	targetParts := strings.Split(target, "/")

	// Handle leading slash.
	if len(patternParts) > 0 && patternParts[0] == "" {
		patternParts = patternParts[1:]
	}
	if len(targetParts) > 0 && targetParts[0] == "" {
		targetParts = targetParts[1:]
	}

	return matchGlobParts(patternParts, targetParts)
}

func matchGlobParts(pattern, target []string) bool {
	pi, ti := 0, 0
	for pi < len(pattern) && ti < len(target) {
		switch {
		case pattern[pi] == "**":
			pi++
			if pi >= len(pattern) {
				return true
			}
			// Try matching the rest at every position.
			for ; ti < len(target); ti++ {
				if matchGlobParts(pattern[pi:], target[ti:]) {
					return true
				}
			}
			return false
		case matchSingle(pattern[pi], target[ti]):
			pi++
			ti++
		default:
			return false
		}
	}

	if pi < len(pattern) {
		// If remaining pattern parts are all **, it's a match.
		for _, p := range pattern[pi:] {
			if p != "**" {
				return false
			}
		}
		return true
	}
	return ti >= len(target)
}

func matchSingle(pattern, name string) bool {
	// Convert glob segment to a regexp.
	pat := "^"
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '*':
			pat += ".*"
		case '?':
			pat += "."
		default:
			pat += regexp.QuoteMeta(string(c))
		}
	}
	pat += "$"
	matched, err := regexp.MatchString(pat, name)
	if err != nil {
		return false
	}
	return matched
}

// MatchPath checks if path matches a glob-style pattern (used by internal tests).
// Exported for broad use; imported by tests via _test package.
func MatchPath(pattern, target string) bool {
	return matchGlob(pattern, target)
}

// ── convert_file command ────────────────────────────────────────────────────

// ConvertFileParams holds the parameters for the convert_file command.
type ConvertFileParams struct {
	Source       string
	Destination  string
	TemplatePath string
	Overwrite    bool
	// Media-specific allowlisted params.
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

// ConvertFile converts a source file to a target format.
func (s *Service) ConvertFile(ctx context.Context, params ConvertFileParams) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, params.Source, params.Destination, params.TemplatePath); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	conv := s.converterClient()
	if conv == nil {
		return errResult("convert_file: converter not configured"), nil
	}

	// Validate paths.
	if params.Source == "" || params.Destination == "" {
		return errResult("convert_file: source and destination are required"), nil
	}
	normalizedSrc, err := path.Validate(params.Source)
	if err != nil {
		return errResult("convert_file: %v", err), nil
	}
	normalizedDst, err := path.Validate(params.Destination)
	if err != nil {
		return errResult("convert_file: %v", err), nil
	}
	var normalizedTpl string
	if params.TemplatePath != "" {
		normalizedTpl, err = path.Validate(params.TemplatePath)
		if err != nil {
			return errResult("convert_file: %v", err), nil
		}
	}

	// Resolve source.
	srcNode, err := s.repo.FindByPath(ctx, normalizedSrc)
	if err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	if srcNode == nil {
		return errResult("convert_file: %s: No such file or directory", normalizedSrc), nil
	}
	if srcNode.Kind == domain.KindDirectory {
		return errResult("convert_file: %s: Is a directory", normalizedSrc), nil
	}

	// Read source data.
	srcData, err := s.readNodeData(ctx, srcNode)
	if err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}

	// Determine source and target formats from extensions (after node lookup).
	srcFmt := extToFormat(normalizedSrc)
	if srcFmt == "" {
		return errResult("convert_file: cannot determine source format from extension"), nil
	}
	tgtFmt := extToFormat(normalizedDst)
	if tgtFmt == "" {
		return errResult("convert_file: cannot determine target format from extension"), nil
	}

	// Pre-conversion destination checks (non-authoritative — revalidated after
	// conversion inside a transaction with locks).
	dstPre, err := s.repo.FindByPath(ctx, normalizedDst)
	if err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	dstExistsBeforeConversion := dstPre != nil
	if dstPre != nil {
		if dstPre.Kind == domain.KindDirectory {
			return errResult("convert_file: cannot overwrite directory '%s' with file", normalizedDst), nil
		}
		if !params.Overwrite {
			return errResult("convert_file: cannot create '%s': File exists", normalizedDst), nil
		}
	}

	// Validate parent directory of destination.
	dstParent := path.Parent(normalizedDst)
	if dstParent != "/" {
		pn, err := s.repo.FindByPath(ctx, dstParent)
		if err != nil {
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
		if pn == nil || pn.Kind != domain.KindDirectory {
			return errResult("convert_file: cannot create '%s': No such file or directory", normalizedDst), nil
		}
	}

	// Determine if this is a document or media conversion.
	isDoc := isDocumentSourceFormat(srcFmt) && isDocumentTargetFormat(tgtFmt)
	isMedia := isMediaFormat(srcFmt) && isMediaFormat(tgtFmt)

	// Explicitly reject pdf input before the generic unsupported check.
	if srcFmt == "pdf" {
		return errResult("convert_file: PDF input is not supported"), nil
	}
	if !isDoc && !isMedia {
		return errResult("convert_file: unsupported conversion from '%s' to '%s'", srcFmt, tgtFmt), nil
	}

	var resultData []byte
	var resultMIME string

	if isDoc {
		// Validate document pair.
		if err := validateDocumentPairService(srcFmt, tgtFmt); err != nil {
			return errResult("%v", err), nil
		}

		// Read optional template.
		var tplData []byte
		var tplFmt string
		if normalizedTpl != "" {
			tplNode, err := s.repo.FindByPath(ctx, normalizedTpl)
			if err != nil {
				return CommandResult{}, fmt.Errorf("convert_file: %w", err)
			}
			if tplNode == nil {
				return errResult("convert_file: template %s: No such file or directory", normalizedTpl), nil
			}
			if tplNode.Kind == domain.KindDirectory {
				return errResult("convert_file: template %s: Is a directory", normalizedTpl), nil
			}
			tplData, err = s.readNodeData(ctx, tplNode)
			if err != nil {
				return CommandResult{}, fmt.Errorf("convert_file: %w", err)
			}
			tplFmt = extToFormat(normalizedTpl)
		}

		docReq := converter.DocumentRequest{
			SourceData:     srcData,
			SourceFormat:   srcFmt,
			TargetFormat:   tgtFmt,
			TemplateData:   tplData,
			TemplateFormat: tplFmt,
		}
		resp, err := conv.ConvertDocument(ctx, docReq)
		if err != nil {
			var valErr *converter.ValidationError
			if errors.As(err, &valErr) {
				return errResult("convert_file: %v", valErr), nil
			}
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
		resultData = resp.Data
		resultMIME = resp.ContentType
	} else {
		// Media conversion.
		medReq := converter.MediaRequest{
			SourceData:   srcData,
			SourceFormat: srcFmt,
			TargetFormat: tgtFmt,
			VideoCodec:   params.VideoCodec,
			AudioCodec:   params.AudioCodec,
			VideoBitrate: params.VideoBitrate,
			AudioBitrate: params.AudioBitrate,
			Width:        params.Width,
			Height:       params.Height,
			FrameRate:    params.FrameRate,
			SampleRate:   params.SampleRate,
			Channels:     params.Channels,
			Preset:       params.Preset,
			CRF:          params.CRF,
			StartTime:    params.StartTime,
			Duration:     params.Duration,
		}
		resp, err := conv.ConvertMedia(ctx, medReq)
		if err != nil {
			var valErr *converter.ValidationError
			if errors.As(err, &valErr) {
				return errResult("convert_file: %v", valErr), nil
			}
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
		resultData = resp.Data
		resultMIME = resp.ContentType
	}

	// ── Transactional persistence with post-conversion revalidation ───────
	// After a potentially long-running conversion, we:
	// 1. Start a transaction
	// 2. Lock destination and parent paths
	// 3. Re-fetch destination by path
	// 4. Validate the re-fetched state matches expectations (overwrite vs create)
	// 5. Persist through the transaction
	// This prevents writing output through a stale node ID when the destination
	// was moved, deleted, or replaced during conversion.

	if isDoc && isTextOutputFormat(tgtFmt) {
		return s.persistTextOutputTx(ctx, normalizedDst, resultData, resultMIME, params.Overwrite, dstExistsBeforeConversion)
	}
	return s.persistBinaryOutputTx(ctx, normalizedDst, resultData, resultMIME, params.Overwrite, dstExistsBeforeConversion)
}

// persistTextOutputTx stores textual conversion output inside a transaction
// that revalidates destination state after conversion.
func (s *Service) persistTextOutputTx(ctx context.Context, p string, data []byte, mime string, overwrite bool, existedBeforeConversion bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	if p == "/" {
		return errResult("convert_file: cannot overwrite root"), nil
	}

	content := string(data)
	size := int64(len(data))
	mt := mime
	if mt == "" {
		mt = "text/plain"
	}

	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock destination path and parent path.
	dstParent := path.Parent(p)
	scopes := ancestorScopes(p, dstParent)
	for _, lp := range sortScopes(scopes...) {
		if err := tx.LockScope(ctx, lp); err != nil {
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
	}

	// Re-fetch destination by path to get current (post-conversion) state.
	currentDst, err := tx.FindByPath(ctx, p)
	if err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}

	if overwrite {
		if currentDst == nil {
			// Destination was deleted during conversion. Create new node.
			node := &repository.VFSNode{
				AbsolutePath: p,
				Kind:         domain.KindFile,
				ContentText:  content,
				SizeBytes:    size,
				MIMEType:     mt,
			}
			if err := tx.Create(ctx, node); err != nil {
				if strings.Contains(err.Error(), "duplicate") {
					return errResult("convert_file: cannot create '%s': File exists", p), nil
				}
				return CommandResult{}, fmt.Errorf("convert_file: %w", err)
			}
		} else {
			if currentDst.Kind == domain.KindDirectory {
				return errResult("convert_file: cannot overwrite directory '%s' with file", p), nil
			}
			currentDst.ContentText = content
			currentDst.SizeBytes = size
			currentDst.MIMEType = mt
			currentDst.BlobID = nil
			if err := tx.Update(ctx, currentDst); err != nil {
				return CommandResult{}, fmt.Errorf("convert_file: %w", err)
			}
		}
	} else {
		// Creating new file.
		if currentDst != nil {
			// Destination was created during conversion.
			return errResult("convert_file: cannot create '%s': File exists", p), nil
		}
		if !existedBeforeConversion {
			// Pre-flight already verified none existed. If one appeared, fail.
		}
		node := &repository.VFSNode{
			AbsolutePath: p,
			Kind:         domain.KindFile,
			ContentText:  content,
			SizeBytes:    size,
			MIMEType:     mt,
		}
		if err := tx.Create(ctx, node); err != nil {
			if strings.Contains(err.Error(), "duplicate") {
				return errResult("convert_file: cannot create '%s': File exists", p), nil
			}
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	return CommandResult{Response: ""}, nil
}

// persistBinaryOutputTx stores binary conversion output via blob storage,
// then persists the VFS node inside a transaction that revalidates destination
// state after conversion.
func (s *Service) persistBinaryOutputTx(ctx context.Context, p string, data []byte, mime string, overwrite bool, existedBeforeConversion bool) (CommandResult, error) {
	if err := s.checkLegacy(ctx, false, p); err != nil {
		return errResult("managed namespace access denied"), nil
	}
	if p == "/" {
		return errResult("convert_file: cannot overwrite root"), nil
	}

	// Upload blob outside the transaction (blob storage is independent).
	key, err := s.blob.Put(ctx, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	blobKey := key

	blobRec := &repository.BlobRecord{
		StorageKey: key,
		SizeBytes:  int64(len(data)),
		MIMEType:   mime,
	}
	if err := s.repo.CreateBlob(ctx, blobRec); err != nil {
		_ = s.blob.Delete(ctx, blobKey)
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	blobID := blobRec.ID

	mt := mime
	if mt == "" {
		mt = "application/octet-stream"
	}

	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		_ = s.blob.Delete(ctx, blobKey)
		_ = s.repo.DeleteBlob(ctx, blobID)
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock destination path and parent path.
	dstParent := path.Parent(p)
	scopes := ancestorScopes(p, dstParent)
	for _, lp := range sortScopes(scopes...) {
		if err := tx.LockScope(ctx, lp); err != nil {
			_ = s.blob.Delete(ctx, blobKey)
			_ = s.repo.DeleteBlob(ctx, blobID)
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
	}

	// Re-fetch destination by path to get current (post-conversion) state.
	currentDst, err := tx.FindByPath(ctx, p)
	if err != nil {
		_ = s.blob.Delete(ctx, blobKey)
		_ = s.repo.DeleteBlob(ctx, blobID)
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}

	if overwrite {
		if currentDst == nil {
			// Destination was deleted during conversion. Create new node.
			node := &repository.VFSNode{
				AbsolutePath: p,
				Kind:         domain.KindFile,
				BlobID:       &blobID,
				SizeBytes:    int64(len(data)),
				MIMEType:     mt,
			}
			if err := tx.Create(ctx, node); err != nil {
				_ = s.blob.Delete(ctx, blobKey)
				_ = s.repo.DeleteBlob(ctx, blobID)
				if strings.Contains(err.Error(), "duplicate") {
					return errResult("convert_file: cannot create '%s': File exists", p), nil
				}
				return CommandResult{}, fmt.Errorf("convert_file: %w", err)
			}
		} else {
			if currentDst.Kind == domain.KindDirectory {
				_ = s.blob.Delete(ctx, blobKey)
				_ = s.repo.DeleteBlob(ctx, blobID)
				return errResult("convert_file: cannot overwrite directory '%s' with file", p), nil
			}
			currentDst.ContentText = ""
			currentDst.BlobID = &blobID
			currentDst.SizeBytes = int64(len(data))
			currentDst.MIMEType = mt
			if err := tx.Update(ctx, currentDst); err != nil {
				_ = s.blob.Delete(ctx, blobKey)
				_ = s.repo.DeleteBlob(ctx, blobID)
				return CommandResult{}, fmt.Errorf("convert_file: %w", err)
			}
		}
	} else {
		// Creating new file.
		if currentDst != nil {
			_ = s.blob.Delete(ctx, blobKey)
			_ = s.repo.DeleteBlob(ctx, blobID)
			return errResult("convert_file: cannot create '%s': File exists", p), nil
		}
		node := &repository.VFSNode{
			AbsolutePath: p,
			Kind:         domain.KindFile,
			BlobID:       &blobID,
			SizeBytes:    int64(len(data)),
			MIMEType:     mt,
		}
		if err := tx.Create(ctx, node); err != nil {
			_ = s.blob.Delete(ctx, blobKey)
			_ = s.repo.DeleteBlob(ctx, blobID)
			if strings.Contains(err.Error(), "duplicate") {
				return errResult("convert_file: cannot create '%s': File exists", p), nil
			}
			return CommandResult{}, fmt.Errorf("convert_file: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		_ = s.blob.Delete(ctx, blobKey)
		_ = s.repo.DeleteBlob(ctx, blobID)
		return CommandResult{}, fmt.Errorf("convert_file: %w", err)
	}
	return CommandResult{Response: ""}, nil
}

func (s *Service) readNodeData(ctx context.Context, node *repository.VFSNode) ([]byte, error) {
	if node.BlobID != nil {
		blobRec, err := s.repo.FindBlob(ctx, *node.BlobID)
		if err != nil {
			return nil, fmt.Errorf("find blob: %w", err)
		}
		if blobRec == nil {
			return []byte(node.ContentText), nil
		}
		rc, err := s.blob.Open(ctx, blobRec.StorageKey)
		if err != nil {
			return nil, fmt.Errorf("open blob: %w", err)
		}
		defer rc.Close()
		return io.ReadAll(io.LimitReader(rc, maxSourceBlobBytes))
	}
	return []byte(node.ContentText), nil
}

func extToFormat(p string) string {
	ext := strings.TrimPrefix(filepath.Ext(p), ".")
	if ext == "" {
		return ""
	}
	return strings.ToLower(ext)
}

func isDocumentSourceFormat(f string) bool {
	return docSourceFormats[f]
}
func isDocumentTargetFormat(f string) bool {
	return docTargetFormats[f]
}
func isMediaFormat(f string) bool {
	return mediaFormatSet[f]
}
func isTextOutputFormat(f string) bool {
	return textOutputSet[f]
}

func validateDocumentPairService(srcFmt, tgtFmt string) error {
	if !docSourceFormats[srcFmt] {
		return fmt.Errorf("convert_file: unsupported source format '%s'", srcFmt)
	}
	if !docTargetFormats[tgtFmt] {
		return fmt.Errorf("convert_file: unsupported target format '%s'", tgtFmt)
	}
	if srcFmt == "pdf" {
		return fmt.Errorf("convert_file: PDF input is not supported")
	}
	return nil
}

// Duplicate format tables (local to service to avoid cross-package coupling).
// maxSourceBlobBytes caps source blob reads at 600 MiB to match
// MaxZipTotalSizeBytes and keep archive paths coherent.
const maxSourceBlobBytes = 600 << 20

var docSourceFormats = map[string]bool{
	"md": true, "markdown": true, "docx": true, "odt": true,
	"txt": true, "rtf": true, "html": true, "htm": true,
	"csv": true, "tsv": true, "xlsx": true,
}

var docTargetFormats = map[string]bool{
	"md": true, "markdown": true, "docx": true, "odt": true,
	"txt": true, "rtf": true, "html": true, "htm": true, "pdf": true,
}

var textOutputSet = map[string]bool{
	"md": true, "markdown": true, "txt": true,
	"html": true, "htm": true, "csv": true, "tsv": true,
}

var mediaFormatSet = map[string]bool{
	"mp4": true, "webm": true, "mkv": true, "mov": true, "avi": true,
	"mp3": true, "wav": true, "flac": true, "ogg": true, "aac": true,
	"wma": true, "m4a": true, "opus": true,
	"gif": true, "png": true, "jpg": true, "jpeg": true, "webp": true,
	"bmp": true, "tiff": true, "svg": true,
}
