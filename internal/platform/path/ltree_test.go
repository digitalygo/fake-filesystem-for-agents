package path_test

import (
	"strings"
	"testing"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/platform/path"
)

func TestRootLabel(t *testing.T) {
	t.Parallel()
	if got := path.RootLabel(); got != "root" {
		t.Errorf("RootLabel() = %q, want %q", got, "root")
	}
}

func TestEncodeSegment_ASCII(t *testing.T) {
	t.Parallel()
	got, err := path.EncodeSegment("home")
	if err != nil {
		t.Fatalf("EncodeSegment('home') failed: %v", err)
	}
	want := "s_686f6d65"
	if got != want {
		t.Errorf("EncodeSegment('home') = %q, want %q", got, want)
	}
}

func TestEncodeSegment_Unicode(t *testing.T) {
	t.Parallel()
	got, err := path.EncodeSegment("caffè")
	if err != nil {
		t.Fatalf("EncodeSegment('caffè') failed: %v", err)
	}
	want := "s_63616666c3a8"
	if got != want {
		t.Errorf("EncodeSegment('caffè') = %q, want %q", got, want)
	}
}

func TestEncodeSegment_Empty(t *testing.T) {
	t.Parallel()
	_, err := path.EncodeSegment("")
	if err == nil {
		t.Error("EncodeSegment('') should fail")
	}
}

func TestEncodeSegment_Overflow(t *testing.T) {
	t.Parallel()
	seg := strings.Repeat("x", 128)
	_, err := path.EncodeSegment(seg)
	if err == nil {
		t.Error("EncodeSegment(128-byte segment) should fail with overflow")
	}
}

func TestEncodeSegment_MaxOK(t *testing.T) {
	t.Parallel()
	seg := strings.Repeat("x", 127)
	got, err := path.EncodeSegment(seg)
	if err != nil {
		t.Fatalf("EncodeSegment(127-byte segment) should succeed: %v", err)
	}
	if !strings.HasPrefix(got, "s_") {
		t.Errorf("EncodeSegment output should start with s_, got %q", got)
	}
}

func TestDecodeSegment_ASCII(t *testing.T) {
	t.Parallel()
	got, err := path.DecodeSegment("s_686f6d65")
	if err != nil {
		t.Fatalf("DecodeSegment('s_686f6d65') failed: %v", err)
	}
	if got != "home" {
		t.Errorf("DecodeSegment('s_686f6d65') = %q, want %q", got, "home")
	}
}

func TestDecodeSegment_Unicode(t *testing.T) {
	t.Parallel()
	got, err := path.DecodeSegment("s_63616666c3a8")
	if err != nil {
		t.Fatalf("DecodeSegment('s_63616666c3a8') failed: %v", err)
	}
	if got != "caffè" {
		t.Errorf("DecodeSegment('s_63616666c3a8') = %q, want %q", got, "caffè")
	}
}

func TestDecodeSegment_MissingPrefix(t *testing.T) {
	t.Parallel()
	_, err := path.DecodeSegment("686f6d65")
	if err == nil {
		t.Error("DecodeSegment without s_ prefix should fail")
	}
}

func TestDecodeSegment_EmptyHex(t *testing.T) {
	t.Parallel()
	_, err := path.DecodeSegment("s_")
	if err == nil {
		t.Error("DecodeSegment('s_') with empty hex should fail")
	}
}

func TestDecodeSegment_OddHex(t *testing.T) {
	t.Parallel()
	_, err := path.DecodeSegment("s_686")
	if err == nil {
		t.Error("DecodeSegment('s_686') with odd-length hex should fail")
	}
}

func TestDecodeSegment_InvalidHex(t *testing.T) {
	t.Parallel()
	_, err := path.DecodeSegment("s_xyzz")
	if err == nil {
		t.Error("DecodeSegment('s_xyzz') with invalid hex should fail")
	}
}

func TestEncodeDecode_RoundTrip(t *testing.T) {
	t.Parallel()
	tests := []string{
		"home",
		"user",
		"caffè",
		"日本語",
		"file.txt",
		"a",
		"hello_world-123",
	}
	for _, seg := range tests {
		encoded, err := path.EncodeSegment(seg)
		if err != nil {
			t.Errorf("EncodeSegment(%q) failed: %v", seg, err)
			continue
		}
		decoded, err := path.DecodeSegment(encoded)
		if err != nil {
			t.Errorf("DecodeSegment(%q) failed: %v", encoded, err)
			continue
		}
		if decoded != seg {
			t.Errorf("round-trip failed: %q -> %q -> %q", seg, encoded, decoded)
		}
	}
}

func TestToLTREE_Root(t *testing.T) {
	t.Parallel()
	got, err := path.ToLTREE("/")
	if err != nil {
		t.Fatalf("ToLTREE('/') failed: %v", err)
	}
	if got != "root" {
		t.Errorf("ToLTREE('/') = %q, want %q", got, "root")
	}
}

func TestToLTREE_SimplePath(t *testing.T) {
	t.Parallel()
	got, err := path.ToLTREE("/home")
	if err != nil {
		t.Fatalf("ToLTREE('/home') failed: %v", err)
	}
	want := "root.s_686f6d65"
	if got != want {
		t.Errorf("ToLTREE('/home') = %q, want %q", got, want)
	}
}

func TestToLTREE_NestedPath(t *testing.T) {
	t.Parallel()
	got, err := path.ToLTREE("/home/user/docs")
	if err != nil {
		t.Fatalf("ToLTREE('/home/user/docs') failed: %v", err)
	}
	want := "root.s_686f6d65.s_75736572.s_646f6373"
	if got != want {
		t.Errorf("ToLTREE('/home/user/docs') = %q, want %q", got, want)
	}
}

func TestToLTREE_UnicodePath(t *testing.T) {
	t.Parallel()
	got, err := path.ToLTREE("/caffè/日本語")
	if err != nil {
		t.Fatalf("ToLTREE('/caffè/日本語') failed: %v", err)
	}
	want := "root.s_63616666c3a8.s_e697a5e69cace8aa9e"
	if got != want {
		t.Errorf("ToLTREE('/caffè/日本語') = %q, want %q", got, want)
	}
}

func TestToLTREE_RejectsDot(t *testing.T) {
	t.Parallel()
	_, err := path.ToLTREE("/home/../etc")
	if err == nil {
		t.Error("ToLTREE('/home/../etc') should fail")
	}
}

func TestFromLTREE_Root(t *testing.T) {
	t.Parallel()
	got, err := path.FromLTREE("root")
	if err != nil {
		t.Fatalf("FromLTREE('root') failed: %v", err)
	}
	if got != "/" {
		t.Errorf("FromLTREE('root') = %q, want %q", got, "/")
	}
}

func TestFromLTREE_SimplePath(t *testing.T) {
	t.Parallel()
	got, err := path.FromLTREE("root.s_686f6d65")
	if err != nil {
		t.Fatalf("FromLTREE('root.s_686f6d65') failed: %v", err)
	}
	if got != "/home" {
		t.Errorf("FromLTREE('root.s_686f6d65') = %q, want %q", got, "/home")
	}
}

func TestFromLTREE_NestedPath(t *testing.T) {
	t.Parallel()
	got, err := path.FromLTREE("root.s_686f6d65.s_75736572.s_646f6373")
	if err != nil {
		t.Fatalf("FromLTREE nested failed: %v", err)
	}
	if got != "/home/user/docs" {
		t.Errorf("FromLTREE nested = %q, want %q", got, "/home/user/docs")
	}
}

func TestFromLTREE_Empty(t *testing.T) {
	t.Parallel()
	_, err := path.FromLTREE("")
	if err == nil {
		t.Error("FromLTREE('') should fail")
	}
}

func TestFromLTREE_WrongRoot(t *testing.T) {
	t.Parallel()
	_, err := path.FromLTREE("other.s_686f6d65")
	if err == nil {
		t.Error("FromLTREE with wrong root label should fail")
	}
}

func TestFromLTREE_EmptySegment(t *testing.T) {
	t.Parallel()
	_, err := path.FromLTREE("root..s_686f6d65")
	if err == nil {
		t.Error("FromLTREE with empty segment should fail")
	}
}

func TestToLTREE_FromLTREE_RoundTrip(t *testing.T) {
	t.Parallel()
	tests := []string{
		"/",
		"/home",
		"/home/user",
		"/home/user/docs",
		"/caffè/日本語",
		"/a/b/c/d/e",
		"/file.txt",
		"/hello_world-123",
	}
	for _, p := range tests {
		lt, err := path.ToLTREE(p)
		if err != nil {
			t.Errorf("ToLTREE(%q) failed: %v", p, err)
			continue
		}
		back, err := path.FromLTREE(lt)
		if err != nil {
			t.Errorf("FromLTREE(%q) failed: %v", lt, err)
			continue
		}
		if back != p {
			t.Errorf("round-trip failed: %q -> %q -> %q", p, lt, back)
		}
	}
}

func TestToLTREE_FromLTREE_RoundTrip_WithNormalization(t *testing.T) {
	t.Parallel()
	lt, err := path.ToLTREE("/home//user/")
	if err != nil {
		t.Fatalf("ToLTREE('/home//user/') failed: %v", err)
	}
	back, err := path.FromLTREE(lt)
	if err != nil {
		t.Fatalf("FromLTREE failed: %v", err)
	}
	if back != "/home/user" {
		t.Errorf("round-trip normalized = %q, want '/home/user'", back)
	}
}

func TestToLTREE_OverflowSegment(t *testing.T) {
	t.Parallel()
	seg := strings.Repeat("x", 128)
	_, err := path.ToLTREE("/" + seg)
	if err == nil {
		t.Error("ToLTREE with 128-byte segment should fail")
	}
}

func TestFromLTREE_InvalidSegmentHex(t *testing.T) {
	t.Parallel()
	_, err := path.FromLTREE("root.s_xyzw")
	if err == nil {
		t.Error("FromLTREE with invalid hex segment should fail")
	}
}
