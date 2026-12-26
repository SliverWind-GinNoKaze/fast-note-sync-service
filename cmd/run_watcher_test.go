package cmd

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestConfigFileWatcher_ClosesImmediatelyWithFiveSecondInterval(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("server:\n  http-port: \":9000\"\n"), 0644))

	w := startConfigFileWatcher(cfgPath, 5*time.Second, func() {}, func() *zap.Logger {
		return zap.NewNop()
	})

	// Let the watcher enter its 5-second ticker select loop.
	time.Sleep(25 * time.Millisecond)

	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.Close()
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	assert.Less(t, elapsed, 200*time.Millisecond, "config watcher Close must cancel immediately instead of waiting for 5s poll interval")
}

func TestConfigFileWatcher_DetectsModificationAndIgnoresIdenticalRewrite(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	initial := []byte("user:\n  register-is-enable: true\n")
	require.NoError(t, os.WriteFile(cfgPath, initial, 0644))

	changed := make(chan struct{}, 4)
	w := startConfigFileWatcher(cfgPath, 20*time.Millisecond, func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}, func() *zap.Logger {
		return zap.NewNop()
	})
	defer w.Close()

	// Identical content rewrite should not trigger a spurious reload.
	require.NoError(t, os.WriteFile(cfgPath, initial, 0644))
	select {
	case <-changed:
		t.Fatal("unexpected change notification for identical content rewrite")
	case <-time.After(70 * time.Millisecond):
	}

	// Direct write modification should trigger promptly.
	modified := []byte("user:\n  register-is-enable: false\n")
	require.NoError(t, os.WriteFile(cfgPath, modified, 0644))
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for config modification event")
	}

	// Atomic temp+rename replacement with new content should also trigger.
	tmpPath := filepath.Join(dir, "config.yaml.tmp")
	require.NoError(t, os.WriteFile(tmpPath, []byte("user:\n  register-is-enable: true\n  admin-uid: 1\n"), 0644))
	require.NoError(t, os.Rename(tmpPath, cfgPath))
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for atomic-rename config modification event")
	}

	start := time.Now()
	w.Close()
	assert.Less(t, time.Since(start), 200*time.Millisecond)
}
