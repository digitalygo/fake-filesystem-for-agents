package managed

import (
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Principal comes only from infrastructure configuration, never JSON tool input.
type Principal struct {
	TokenSHA256  string   `json:"token_sha256"`
	Namespace    string   `json:"namespace"`
	Workspaces   []string `json:"workspaces"`
	Capabilities []string `json:"capabilities"`
}

func (p Principal) has(capability string) bool {
	for _, c := range p.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}
func (p Principal) allowed(s Scope) bool {
	if p.Namespace != s.Namespace {
		return false
	}
	for _, w := range p.Workspaces {
		if w == "*" || w == s.WorkspaceID {
			return true
		}
	}
	return false
}
func (p Principal) authorize(s Scope, c string) error {
	if !p.allowed(s) || !p.has(c) {
		return fail("forbidden_scope", "service capability does not permit this action")
	}
	return nil
}
func (p Principal) mutation(s Scope, m Mutation, kind string) error {
	if !p.allowed(s) {
		return fail("forbidden_scope", "workspace is not authorized")
	}
	if kind == "raw" {
		if m.Operation == "update" {
			return fail("immutable", "RAW content cannot be changed")
		}
		return p.authorize(s, "lifecycle")
	}
	if err := p.authorize(s, "artifact_write"); err != nil {
		return err
	}
	if m.Operation == "delete" {
		return p.authorize(s, "outbox")
	}
	return nil
}
func (p Principal) lease(s Scope, a Acquire) error {
	switch a.Priority {
	case "outbox":
		return p.authorize(s, "outbox")
	case "lifecycle":
		return p.authorize(s, "lifecycle")
	case "retrieval":
		return p.authorize(s, "artifact_write")
	}
	return fail("forbidden_scope", "priority is not authorized")
}

// ParsePrincipals accepts only hashes of already provisioned service tokens.
// It neither creates credentials nor broadens infrastructure access implicitly.
func ParsePrincipals(value string) ([]Principal, error) {
	if value == "" {
		return nil, nil
	}
	var ps []Principal
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&ps); err != nil {
		return nil, fmt.Errorf("invalid managed credentials JSON")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("invalid managed credentials JSON")
	}
	seen := map[string]bool{}
	for _, p := range ps {
		b, err := hex.DecodeString(p.TokenSHA256)
		if err != nil || len(b) != 32 || p.TokenSHA256 != strings.ToLower(p.TokenSHA256) || seen[p.TokenSHA256] || !identifier(p.Namespace) || len(p.Workspaces) == 0 || len(p.Capabilities) == 0 {
			return nil, fmt.Errorf("invalid managed principal")
		}
		seen[p.TokenSHA256] = true
		for _, w := range p.Workspaces {
			if w != "*" && !identifier(w) {
				return nil, fmt.Errorf("invalid managed workspace")
			}
		}
		for _, c := range p.Capabilities {
			if c != "read" && c != "artifact_write" && c != "lifecycle" && c != "outbox" {
				return nil, fmt.Errorf("unknown managed capability")
			}
		}
	}
	return ps, nil
}
func authenticate(r *http.Request, principals []Principal) (Principal, bool) {
	value := r.Header.Get("Authorization")
	if !strings.HasPrefix(value, "Bearer ") || strings.TrimSpace(strings.TrimPrefix(value, "Bearer ")) == "" {
		return Principal{}, false
	}
	tokenHash := digest(strings.TrimPrefix(value, "Bearer "))
	for _, p := range principals {
		if subtle.ConstantTimeCompare([]byte(tokenHash), []byte(p.TokenSHA256)) == 1 {
			return p, true
		}
	}
	return Principal{}, false
}
