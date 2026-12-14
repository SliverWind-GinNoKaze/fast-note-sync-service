package util

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
