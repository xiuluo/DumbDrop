package sanitize

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFilenameUnicodeAndSafety(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"NAS-运维冷启动手册.md", "NAS-运维冷启动手册.md"},
		{"2026年Q4财务报表 (最终版).xlsx", "2026年Q4财务报表 (最终版).xlsx"},
		{"日本語テスト.pdf", "日本語テスト.pdf"},
		{"  ..leading-dots..txt  ", "leading-dots.txt"},
		{"CON.txt", "_CON.txt"},
		{"bad:name*with?chars.md", "bad_name_with_chars.md"},
		{"   ", "unnamed_file"},
	}
	for _, tc := range cases {
		got := Filename(tc.in)
		if got != tc.want {
			t.Errorf("Filename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFilenameLongChineseTruncation(t *testing.T) {
	longName := strings.Repeat("运维手册", 30) + ".md" // 360+ UTF-8 bytes
	got := Filename(longName)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated filename is invalid UTF-8: %q", got)
	}
	if len(got) > maxFilenameBytes {
		t.Fatalf("len=%d exceeds max %d", len(got), maxFilenameBytes)
	}
	if !strings.HasSuffix(got, ".md") {
		t.Fatalf("extension lost: %q", got)
	}
}

func TestRelPathTraversalRejected(t *testing.T) {
	if _, err := RelPath("../etc/passwd"); err == nil {
		t.Fatal("expected error for traversal path")
	}
	if _, err := RelPath("a/../../b"); err == nil {
		t.Fatal("expected error for nested traversal")
	}
	got, err := RelPath("项目文档/NAS-运维冷启动手册.md")
	if err != nil || got != "项目文档/NAS-运维冷启动手册.md" {
		t.Fatalf("RelPath Chinese nested = (%q, %v)", got, err)
	}
}

func TestContentDispositionRFC5987(t *testing.T) {
	cd := ContentDisposition("NAS-运维冷启动手册.md")
	if !strings.Contains(cd, `filename*=UTF-8''NAS-%E8%BF%90%E7%BB%B4`) {
		t.Fatalf("unexpected Content-Disposition: %s", cd)
	}
}
