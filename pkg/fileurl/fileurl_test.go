package fileurl

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memMultipartFile struct {
	*bytes.Reader
}

func (m *memMultipartFile) Close() error { return nil }

func TestFileUrlConversions(t *testing.T) {
	assert.Equal(t, ".png", GetFileExt("image.png"))
	assert.Equal(t, "image.png", GetFileName("image.png"))
	assert.Equal(t, "file.tar.gz", GetFileName("file.tar.gz"))

	// Check random name override for "image.png"
	randName := GetFileNameOrRandom("image.png")
	assert.NotEqual(t, "image.png", randName)
	assert.Contains(t, randName, "image.png")

	// Check non-image.png unchanged
	assert.Equal(t, "test.txt", GetFileNameOrRandom("test.txt"))
}

func TestPathSuffixCheckAdd(t *testing.T) {
	assert.Equal(t, "/abc/", PathSuffixCheckAdd("/abc", "/"))
	assert.Equal(t, "/abc/", PathSuffixCheckAdd("/abc/", "/"))
}

func TestUrlEscape(t *testing.T) {
	assert.Equal(t, "path/to/my%20file.txt", UrlEscape("path/to/my file.txt"))
	assert.Equal(t, "my%20file.txt", UrlEscape("my file.txt"))
}

func TestIsAbsPath(t *testing.T) {
	// These only apply strictly dynamically across platform, but we can test typical UNIX style if we assume it runs on Linux/Mac
	assert.True(t, IsAbsPath("/abs/path"))
	assert.False(t, IsAbsPath("rel/path"))
}

func TestIsFileSizeAllowed(t *testing.T) {
	small := &memMultipartFile{bytes.NewReader(make([]byte, 512*1024))} // 0.5 MB
	assert.True(t, IsFileSizeAllowed(ImageType, small, 1))

	exact := &memMultipartFile{bytes.NewReader(make([]byte, 1024*1024))} // 1 MB
	assert.True(t, IsFileSizeAllowed(ImageType, exact, 1))

	tooBig := &memMultipartFile{bytes.NewReader(make([]byte, 1024*1024+1))} // 1 MB + 1 byte
	assert.False(t, IsFileSizeAllowed(ImageType, tooBig, 1))
}

func TestGetAbsPath_WithRelativeRoot(t *testing.T) {
	origWD, err := os.Getwd()
	require.NoError(t, err)

	tmpDir := t.TempDir()
	require.NoError(t, os.Chdir(tmpDir))
	t.Cleanup(func() {
		_ = os.Chdir(origWD)
	})

	subDir := filepath.Join(tmpDir, "relroot", "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	filePath := filepath.Join(subDir, "note.md")
	require.NoError(t, os.WriteFile(filePath, []byte("ok"), 0o644))

	got, err := GetAbsPath("sub/note.md", "relroot")
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean(filePath), filepath.Clean(got))

	_, err = GetAbsPath("sub/missing.md", "relroot")
	assert.Error(t, err)
}
