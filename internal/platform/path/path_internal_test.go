// Package path provides absolute-path validation and ltree encoding.
package path

import "testing"

func TestBase_RootPath(t *testing.T) {
	// Cover the root-path branch that is never reached through the service API.
	if got := Base("/"); got != "" {
		t.Errorf("Base(%q) = %q, want %q", "/", got, "")
	}
}

func TestBase_NoSlash(t *testing.T) {
	if got := Base("foo"); got != "foo" {
		t.Errorf("Base(%q) = %q, want %q", "foo", got, "foo")
	}
}
