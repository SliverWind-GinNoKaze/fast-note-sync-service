package util

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizePath(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: ""},
		{name: "dot", input: ".", want: ""},
		{name: "dot slash", input: "./", want: ""},
		{name: "root slash", input: "/", want: ""},
		{name: "multiple slashes", input: "///", want: ""},
		{name: "backslashes", input: `folder\sub\note.md`, want: "folder/sub/note.md"},
		{name: "leading and trailing slashes", input: "/folder/sub/note.md/", want: "folder/sub/note.md"},
		{name: "leading and trailing backslashes", input: `\folder\sub\`, want: "folder/sub"},
		{name: "redundant dots and slashes", input: "folder//./sub/note.md", want: "folder/sub/note.md"},
		{name: "percent and plus preserved", input: "docs/100%完成+C++.md", want: "docs/100%完成+C++.md"},
		{name: "double dots in filename", input: "notes/a..b.md", want: "notes/a..b.md"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizePath(tt.input))
		})
	}
}

func TestValidatePath(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		// Valid paths
		{name: "simple file", input: "note.md", want: true},
		{name: "nested path", input: "folder/sub/note.md", want: true},
		{name: "windows separator relative", input: `folder\sub\note.md`, want: true},
		{name: "literal percent", input: "100%完成.md", want: true},
		{name: "literal percent in folder", input: "reports/50%_done/100%完成.md", want: true},
		{name: "literal plus", input: "C++笔记/a+b.md", want: true},
		{name: "double dots inside filename", input: "a..b.md", want: true},
		{name: "double dots in folder name", input: "my..folder/a..b..c.md", want: true},
		{name: "leading dot file", input: ".obsidian/config.json", want: true},
		{name: "relative dot prefix", input: "./note.md", want: true},

		// Invalid paths
		{name: "empty", input: "", want: false},
		{name: "dot only", input: ".", want: false},
		{name: "parent traversal", input: "../secret.md", want: false},
		{name: "nested parent traversal", input: "folder/../../secret.md", want: false},
		{name: "mid parent traversal", input: "folder/../secret.md", want: false},
		{name: "trailing parent traversal", input: "folder/..", want: false},
		{name: "backslash parent traversal", input: `..\secret.md`, want: false},
		{name: "posix absolute path", input: "/etc/passwd", want: false},
		{name: "backslash absolute path", input: `\etc\passwd`, want: false},
		{name: "unc path", input: `\\server\share\file.md`, want: false},
		{name: "windows drive upper", input: `C:\Windows\win.ini`, want: false},
		{name: "windows drive lower slash", input: "c:/secret.md", want: false},
		{name: "windows drive bare", input: "D:", want: false},
		{name: "raw null byte", input: "note\x00.md", want: false},
		{name: "encoded null byte lower", input: "note%00.md", want: false},
		{name: "encoded null byte in subdir", input: "dir/file%00name.md", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ValidatePath(tt.input), "path=%q", tt.input)
		})
	}
}

func TestValidateSafeRelPath(t *testing.T) {
	valid := []string{
		"note.md",
		"folder/note.md",
		"folder/foo..bar.md",
		".obsidian/app.json",
		"100%完成.md",
		"a/b/c.png",
	}
	for _, p := range valid {
		assert.True(t, ValidateSafeRelPath(p), "expected valid path: %q", p)
	}

	invalid := []string{
		"",
		".",
		"..",
		"../secret.txt",
		"../../../../../../root/.ssh/authorized_keys",
		"a/../../b",
		"/etc/ld.so.preload",
		`..\..`,
		`a\b.md`,
		"note\x00.md",
		"C:\\Windows\\System32\\cmd.exe",
		"C:note.md",
	}
	for _, p := range invalid {
		assert.False(t, ValidateSafeRelPath(p), "expected invalid path: %q", p)
	}
}

func TestValidateEncodedPath(t *testing.T) {
	assert.True(t, ValidatePath("folder/foo..bar.md"))
	assert.True(t, ValidatePath("100%完成.md"))
	assert.True(t, ValidatePath(".obsidian/app.json"))

	assert.False(t, ValidatePath("%2e%2e/etc/passwd"))
	assert.False(t, ValidatePath("%2e%2e%2fetc%2fpasswd"))
	assert.False(t, ValidatePath("../../etc/passwd"))
	assert.False(t, ValidatePath("/etc/passwd"))
}

func TestValidateVaultName(t *testing.T) {
	assert.True(t, ValidateVaultName("my-vault"))
	assert.True(t, ValidateVaultName("工作笔记 2026"))

	assert.False(t, ValidateVaultName(""))
	assert.False(t, ValidateVaultName("   "))
	assert.False(t, ValidateVaultName("."))
	assert.False(t, ValidateVaultName(".."))
	assert.False(t, ValidateVaultName("../escape"))
	assert.False(t, ValidateVaultName("a/b"))
	assert.False(t, ValidateVaultName(`a\b`))
	assert.False(t, ValidateVaultName("vault\x00"))
}

func TestSafeJoin(t *testing.T) {
	baseDir := t.TempDir()

	joined, err := SafeJoin(baseDir, "sub/note.md")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(baseDir, "sub", "note.md"), joined)

	for _, evil := range []string{
		"../../../../../../root/.ssh/authorized_keys",
		"/etc/ld.so.preload",
		`..\..\evil.txt`,
		"a/../../b",
		".",
	} {
		_, err := SafeJoin(baseDir, evil)
		assert.Error(t, err, "expected SafeJoin error for %q", evil)
	}

	// Symlink escape check: symlink inside baseDir pointing outside baseDir
	// 符号链接逃逸检查：baseDir 内的符号链接指向 baseDir 外部
	outsideDir := t.TempDir()
	symlinkPath := filepath.Join(baseDir, "escape_link")
	if err := os.Symlink(outsideDir, symlinkPath); err == nil {
		_, err = SafeJoin(baseDir, "escape_link/pwned.txt")
		assert.Error(t, err, "expected symlink escape to be rejected")
	}
}

func TestSanitizeFilenameComponent(t *testing.T) {
	assert.Equal(t, "my_vault", SanitizeFilenameComponent("my/vault"))
	assert.Equal(t, "etc_passwd", SanitizeFilenameComponent("../../etc/passwd"))
	assert.Equal(t, "unnamed", SanitizeFilenameComponent("..."))
	assert.Equal(t, "unnamed", SanitizeFilenameComponent(""))
}
