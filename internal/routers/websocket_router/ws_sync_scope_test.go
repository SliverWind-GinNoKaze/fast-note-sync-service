package websocket_router

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/stretchr/testify/require"
)

// Exercise the public handler, not just the shared helper. SettingSync used
// to skip the checks applied by the other three resource types.
func TestSettingBatchScope(t *testing.T) {
	const uid int64 = 8601
	h := newTestWSHarness(t, uid, "p:ws c:* f:config_rw", "", false, 2)
	handler := NewSettingWSHandler(newTestAppWithServices(&app.Services{}))
	ctx := t.Name()
	defer syncBatchDelete(uid, ctx, "setting")
	send := func(req dto.SettingSyncRequest, accepted bool) {
		t.Helper()
		raw, err := json.Marshal(req)
		require.NoError(t, err)
		handler.SettingSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: SettingReceiveSync, Data: raw})
		frame := h.Capture.nextFrame(t, 2*time.Second)
		require.NotNil(t, frame.Res)
		require.Equal(t, req.Vault, frame.Res.Vault)
		require.Equal(t, ctx, frame.Res.Context)
		require.Equal(t, accepted, frame.Res.Status)
		if accepted {
			require.Equal(t, SettingSyncBatchAck, frame.Action)
		}
	}

	first := dto.SettingSyncRequest{Context: ctx, Vault: "one", LastTime: 123, TotalBatches: 4, BatchIndex: 2}
	send(first, true)
	send(first, true) // duplicate
	second := first
	second.BatchIndex = 0
	for _, change := range []func(*dto.SettingSyncRequest){
		func(r *dto.SettingSyncRequest) { r.Vault = "two" },
		func(r *dto.SettingSyncRequest) { r.LastTime++ },
		func(r *dto.SettingSyncRequest) { r.Cover = true },
		func(r *dto.SettingSyncRequest) { r.TotalBatches++ },
		func(r *dto.SettingSyncRequest) { r.BatchIndex = -1 },
		func(r *dto.SettingSyncRequest) { r.BatchIndex = r.TotalBatches },
	} {
		bad := second
		change(&bad)
		send(bad, false)
	}
	send(second, true)
	entry, loaded := syncBatchCacheMap.Load(syncBatchKey(uid, ctx, "setting"))
	require.True(t, loaded)
	batch := entry.(*syncBatchEntry)
	batch.mu.Lock()
	defer batch.mu.Unlock()
	require.Equal(t, 2, batch.ReceivedCount)
	require.Len(t, batch.ReceivedIndexes, 2)
}

func TestDownloadVaultScope(t *testing.T) {
	const uid int64 = 8602
	for _, kind := range []string{"note", "setting", "folder", "file"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Name()
			a := &syncDownloadEntry{Context: ctx, Vault: "one", TypeName: kind}
			b := &syncDownloadEntry{Context: ctx, Vault: "two", TypeName: kind}
			syncDownloadStore(uid, ctx, kind, a)
			defer syncDownloadDelete(uid, ctx, kind, a.Vault)
			syncDownloadStore(uid, ctx, kind, b)
			defer syncDownloadDelete(uid, ctx, kind, b.Vault)
			got, ok := syncDownloadGet(uid, ctx, kind, a.Vault)
			require.True(t, ok)
			require.Same(t, a, got)
			_, ok = syncDownloadGet(uid, ctx, kind, "missing")
			require.False(t, ok)
			syncDownloadDelete(uid, ctx, kind, a.Vault)
			got, ok = syncDownloadGet(uid, ctx, kind, b.Vault)
			require.True(t, ok)
			require.Same(t, b, got)
		})
	}
}

// A worker can finish a previously acquired batch after TTL eviction.
func TestBatchReplacement(t *testing.T) {
	const uid int64 = 8603
	ctx := t.Name()
	old, _ := syncBatchGetOrCreate(uid, ctx, "note", 2)
	old.collectBatch(uid, ctx, "note", 0, nil, nil, nil)
	syncBatchDelete(uid, ctx, "note")
	next, _ := syncBatchGetOrCreate(uid, ctx, "note", 2)
	defer syncBatchDelete(uid, ctx, "note")
	ready, _, _, _ := old.collectBatch(uid, ctx, "note", 1, nil, nil, nil)
	require.False(t, ready)
	got, created := syncBatchGetOrCreate(uid, ctx, "note", 2)
	require.False(t, created)
	require.Same(t, next, got)
}
