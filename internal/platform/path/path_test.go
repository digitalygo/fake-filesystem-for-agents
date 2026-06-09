package path_test

import (
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
)

func TestValidate_RootPath(t *testing.T) {
	t.Parallel()
	p, err := path.Validate("/")
	if err != nil {
		t.Fatalf("Validate('/') failed: %v", err)
	}
	if p != "/" {
		t.Errorf("expected '/', got %q", p)
	}
}

func TestValidate_SimpleAbsolutePath(t *testing.T) {
	t.Parallel()
	p, err := path.Validate("/home/user")
	if err != nil {
		t.Fatalf("Validate('/home/user') failed: %v", err)
	}
	if p != "/home/user" {
		t.Errorf("expected '/home/user', got %q", p)
	}
}

func TestValidate_RejectsEmpty(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("")
	if err == nil {
		t.Error("Validate('') should fail")
	}
}

func TestValidate_RejectsRelative(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("home/user")
	if err == nil {
		t.Error("Validate('home/user') should reject relative path")
	}
}

func TestValidate_RejectsMidDotDot(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("/home/../etc")
	if err == nil {
		t.Error("Validate('/home/../etc') should reject .. segments")
	}
}

func TestValidate_RejectsMidDotSlash(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("/home/./user")
	if err == nil {
		t.Error("Validate('/home/./user') should reject ./ segments")
	}
}

func TestValidate_RejectsTrailingDot(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("/home/.")
	if err == nil {
		t.Error("Validate('/home/.') should reject trailing .")
	}
}

func TestValidate_RejectsTrailingDotDot(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("/home/..")
	if err == nil {
		t.Error("Validate('/home/..') should reject trailing ..")
	}
}

func TestValidate_RejectsRootDot(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("/.")
	if err == nil {
		t.Error("Validate('/.') should reject root dot")
	}
}

func TestValidate_RejectsRootDotDot(t *testing.T) {
	t.Parallel()
	_, err := path.Validate("/..")
	if err == nil {
		t.Error("Validate('/..') should reject root dot-dot")
	}
}

func TestValidate_AllowsTripleDot(t *testing.T) {
	t.Parallel()
	p, err := path.Validate("/...")
	if err != nil {
		t.Fatalf("Validate('/...') should allow '...' filename: %v", err)
	}
	if p != "/..." {
		t.Errorf("expected '/...', got %q", p)
	}
}

func TestValidate_AllowsTrailingDotInName(t *testing.T) {
	t.Parallel()
	p, err := path.Validate("/file.txt.")
	if err != nil {
		t.Fatalf("Validate('/file.txt.') should allow trailing dot in filename: %v", err)
	}
	if p != "/file.txt." {
		t.Errorf("expected '/file.txt.', got %q", p)
	}
}

func TestValidate_CollapsesSlashes(t *testing.T) {
	t.Parallel()
	p, err := path.Validate("/home//user")
	if err != nil {
		t.Fatalf("Validate('/home//user') failed: %v", err)
	}
	if p != "/home/user" {
		t.Errorf("expected '/home/user', got %q", p)
	}
}

func TestValidate_StripsTrailingSlash(t *testing.T) {
	t.Parallel()
	p, err := path.Validate("/home/user/")
	if err != nil {
		t.Fatalf("Validate('/home/user/') failed: %v", err)
	}
	if p != "/home/user" {
		t.Errorf("expected '/home/user', got %q", p)
	}
}

func TestCanonical_RepeatedSlashes(t *testing.T) {
	t.Parallel()
	got := path.Canonical("/a//b///c")
	if got != "/a/b/c" {
		t.Errorf("Canonical('/a//b///c') = %q, want '/a/b/c'", got)
	}
}

func TestCanonical_PreservesRoot(t *testing.T) {
	t.Parallel()
	got := path.Canonical("///")
	if got != "/" {
		t.Errorf("Canonical('///') = %q, want '/'", got)
	}
}

func TestIsRoot(t *testing.T) {
	t.Parallel()
	if !path.IsRoot("/") {
		t.Error("IsRoot('/') should be true")
	}
	if path.IsRoot("/home") {
		t.Error("IsRoot('/home') should be false")
	}
}

func TestParent_RootChild(t *testing.T) {
	t.Parallel()
	got := path.Parent("/home")
	if got != "/" {
		t.Errorf("Parent('/home') = %q, want '/'", got)
	}
}

func TestParent_NestedPath(t *testing.T) {
	t.Parallel()
	got := path.Parent("/home/user/docs")
	if got != "/home/user" {
		t.Errorf("Parent('/home/user/docs') = %q, want '/home/user'", got)
	}
}

func TestParent_Root(t *testing.T) {
	t.Parallel()
	got := path.Parent("/")
	if got != "/" {
		t.Errorf("Parent('/') = %q, want '/'", got)
	}
}

func TestBase_SimplePath(t *testing.T) {
	t.Parallel()
	got := path.Base("/home/user/file.txt")
	if got != "file.txt" {
		t.Errorf("Base('/home/user/file.txt') = %q, want 'file.txt'", got)
	}
}

func TestBase_SingleSegment(t *testing.T) {
	t.Parallel()
	got := path.Base("/home")
	if got != "home" {
		t.Errorf("Base('/home') = %q, want 'home'", got)
	}
}

func TestBase_Root(t *testing.T) {
	t.Parallel()
	got := path.Base("/")
	if got != "" {
		t.Errorf("Base('/') = %q, want ''", got)
	}
}
