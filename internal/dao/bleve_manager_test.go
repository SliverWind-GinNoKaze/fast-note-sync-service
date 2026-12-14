package dao

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestBleveManager_GetIndex_CorruptedIndexRebuildsWithoutDeadlock verifies the P0 fix:
// when an existing Bleve index directory has valid meta.json (matching config) but
// corrupted Bleve files so bleve.Open fails, GetIndex must rebuild in-place without
// recursively re-locking m.mu (which previously caused a permanent self-deadlock).
func TestBleveManager_GetIndex_CorruptedIndexRebuildsWithoutDeadlock(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "fast-note-sync-bleve-corrupt-test-*")
	require.NoError(t, err)
	origWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	defer func() {
		_ = os.Chdir(origWd)
		_ = os.RemoveAll(tempDir)
	}()

	enabled := true
	storeRaw := true
	mgr := NewBleveManager(&enabled, &storeRaw, zap.NewNop())
	defer func() { _ = mgr.CloseAll() }()

	if !mgr.IsEnabled() {
		t.Skip("Bleve FTS disabled on 32-bit platform")
	}

	const uid, vaultID int64 = 1, 10
	idxPath := mgr.GetIndexPath(uid, vaultID)

	// Create a corrupted directory with valid meta.json so rebuildNeeded stays false
	// and GetIndex hits the bleve.Open(path) failure path.
	require.NoError(t, os.MkdirAll(idxPath, 0755))
	metaBytes, err := json.Marshal(BleveMeta{FtsBleveStoreRaw: storeRaw, Version: 1})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(idxPath, "meta.json"), metaBytes, 0644))
	require.NoError(t, os.WriteFile(filepath.Join(idxPath, "index_meta.json"), []byte("NOT-VALID-JSON{{{"), 0644))

	done := make(chan error, 1)
	go func() {
		idx, getErr := mgr.GetIndex(uid, vaultID)
		if getErr != nil {
			done <- getErr
			return
		}
		if idx == nil {
			done <- assert.AnError
			return
		}
		// Verify rebuilt index is operational
		if err := idx.Index("1", BleveNoteDoc{ID: "1", Path: "hello.md", Content: "world"}); err != nil {
			done <- err
			return
		}
		count, err := idx.DocCount()
		if err != nil {
			done <- err
			return
		}
		if count != 1 {
			done <- assert.AnError
			return
		}
		done <- nil
	}()

	select {
	case err := <-done:
		require.NoError(t, err, "GetIndex should recover corrupted index cleanly")
	case <-time.After(5 * time.Second):
		t.Fatal("GetIndex deadlocked when rebuilding corrupted Bleve index")
	}
}

// TestBleveManager_Shutdown_SafeAgainstConcurrentAndPostShutdownOps verifies that
// EnqueueUpsert, EnqueueDelete, and FlushSync never panic ("send on closed channel")
// or deadlock when invoked concurrently with or after Shutdown().
func TestBleveManager_Shutdown_SafeAgainstConcurrentAndPostShutdownOps(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "fast-note-sync-bleve-shutdown-test-*")
	require.NoError(t, err)
	origWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	defer func() {
		_ = os.Chdir(origWd)
		_ = os.RemoveAll(tempDir)
	}()

	enabled := true
	storeRaw := true
	mgr := NewBleveManager(&enabled, &storeRaw, zap.NewNop())

	if !mgr.IsEnabled() {
		t.Skip("Bleve FTS disabled on 32-bit platform")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				mgr.EnqueueUpsert(1, 1, BleveNoteDoc{
					ID:      "doc",
					Path:    "a.md",
					Content: "hello",
				})
				mgr.EnqueueDelete(1, 1, "doc")
				if j%5 == 0 {
					mgr.FlushSync()
				}
			}
		}(i)
	}

	// Trigger Shutdown concurrently with active producers and FlushSync callers
	time.Sleep(5 * time.Millisecond)
	mgr.Shutdown()
	wg.Wait()

	// Post-shutdown calls must be complete no-ops without panic or blocking
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.EnqueueUpsert(1, 1, BleveNoteDoc{ID: "after", Path: "b.md", Content: "after"})
		mgr.EnqueueDelete(1, 1, "after")
		mgr.FlushSync()
		mgr.Shutdown()
		_ = mgr.CloseAll()
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("post-shutdown BleveManager calls blocked/deadlocked")
	}
}
