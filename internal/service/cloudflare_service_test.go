package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func buildTestTarGz(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range entries {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}))
		_, err := tw.Write(content)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gw.Close())
	return buf.Bytes()
}

func TestCloudflareService_NilLoggerSafe(t *testing.T) {
	svc := NewCloudflareService(nil)
	require.NotNil(t, svc)
	assert.Equal(t, "", svc.TunnelURL())
	assert.NoError(t, svc.Stop(context.Background()))
}

func TestCloudflareService_DuplicateStartRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script test")
	}

	dir := t.TempDir()
	binName := fmt.Sprintf("cloudflared-%s-%s", runtime.GOOS, runtime.GOARCH)
	binPath := filepath.Join(dir, binName)
	require.NoError(t, os.WriteFile(binPath, []byte("#!/bin/sh\nsleep 10\n"), 0o755))

	svc := NewCloudflareService(zap.NewNop()).(*cloudflareService)
	svc.storageDir = dir

	require.True(t, svc.IsBinaryExist())

	require.NoError(t, svc.Start(context.Background(), "fake-token", false))
	// Second concurrent Start must be rejected to avoid leaking child processes
	err := svc.Start(context.Background(), "fake-token", false)
	assert.Error(t, err)

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, svc.Stop(stopCtx))
}

func TestCloudflareService_DownloadBinary_AtomicAndCleanupOnError(t *testing.T) {
	t.Run("successful atomic download sets executable permission and leaves no temp files", func(t *testing.T) {
		payload := []byte("#!/bin/sh\necho ok\n")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		dir := t.TempDir()
		svc := NewCloudflareService(zap.NewNop()).(*cloudflareService)
		svc.storageDir = dir
		svc.downloadURLOverride = srv.URL + "/cloudflared"
		svc.httpClient = srv.Client()

		binPath, err := svc.DownloadBinary()
		require.NoError(t, err)

		got, err := os.ReadFile(binPath)
		require.NoError(t, err)
		assert.Equal(t, payload, got)

		if runtime.GOOS != "windows" {
			info, err := os.Stat(binPath)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
		}

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "no temporary files should remain after atomic rename")
	})

	t.Run("empty or failed download leaves no target binary or temp files", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			// Empty body -> must fail completeness check
		}))
		defer srv.Close()

		dir := t.TempDir()
		svc := NewCloudflareService(zap.NewNop()).(*cloudflareService)
		svc.storageDir = dir
		svc.downloadURLOverride = srv.URL + "/cloudflared"
		svc.httpClient = srv.Client()

		_, err := svc.DownloadBinary()
		assert.Error(t, err)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries, "failed download must not leave target or temporary files")
	})
}

func TestCloudflareService_ExtractTarGz_AtomicAndCleanupOnError(t *testing.T) {
	t.Run("valid tar.gz extracts atomically with 0755", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "cloudflared")
		data := buildTestTarGz(t, map[string][]byte{
			"README.txt":        []byte("readme"),
			"bin/cloudflared":   []byte("ELF-BINARY-CONTENT"),
		})

		require.NoError(t, extractTarGz(bytes.NewReader(data), dest))
		got, err := os.ReadFile(dest)
		require.NoError(t, err)
		assert.Equal(t, "ELF-BINARY-CONTENT", string(got))

		if runtime.GOOS != "windows" {
			info, err := os.Stat(dest)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
		}

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})

	t.Run("missing binary or corrupt archive cleans up temp files", func(t *testing.T) {
		dir := t.TempDir()
		dest := filepath.Join(dir, "cloudflared")

		data := buildTestTarGz(t, map[string][]byte{"other": []byte("nope")})
		err := extractTarGz(bytes.NewReader(data), dest)
		assert.Error(t, err)
		assert.NoFileExists(t, dest)

		err = extractTarGz(strings.NewReader("not-a-gzip-stream"), dest)
		assert.Error(t, err)
		assert.NoFileExists(t, dest)

		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
}
