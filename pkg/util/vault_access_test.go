package util

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVerifyVaultAccess(t *testing.T) {
	assert.True(t, VerifyVaultAccess("", "any-vault"))
	assert.True(t, VerifyVaultAccess("vault-a, vault-b", "vault-a"))
	assert.True(t, VerifyVaultAccess("vault-a, vault-b", "  vault-b  "))
	assert.False(t, VerifyVaultAccess("vault-a, vault-b", "   "))
	assert.False(t, VerifyVaultAccess("vault-a, vault-b", ""))
	assert.False(t, VerifyVaultAccess("vault-a, vault-b", "vault-c"))
}

func TestZipWithPassword(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "note.md"), []byte("hello zip"), 0o644))
	zipPath := filepath.Join(dstDir, "backup.zip")

	err := ZipWithPassword(srcDir, zipPath, "secret123")
	require.NoError(t, err)

	info, err := os.Stat(zipPath)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(0))

	// Invalid source must return an error
	err = ZipWithPassword(filepath.Join(srcDir, "missing"), filepath.Join(dstDir, "bad.zip"), "")
	assert.Error(t, err)
}
