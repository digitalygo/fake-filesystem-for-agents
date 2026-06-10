// Package service provides the virtual filesystem command orchestration.
package service

import "testing"

func TestSplitPath_Root(t *testing.T) {
	// Cover the root-path branch that is never reached through the public API.
	if got := splitPath("/"); got != nil {
		t.Errorf("splitPath(\"/\") = %v, want nil", got)
	}
}
