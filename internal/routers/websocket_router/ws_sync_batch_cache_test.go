package websocket_router

import (
	"sync"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/dto"
)

// TestSyncBatchEntry_MarkBatchReceived_DedupsRetransmit verifies the P1 idempotency fix:
// the same BatchIndex arriving twice (client retransmit after a lost ack) must be reported
// as a duplicate on the second call, so callers skip append/count and only resend the ack.
func TestSyncBatchEntry_MarkBatchReceived_DedupsRetransmit(t *testing.T) {
	e := &syncBatchEntry{}

	if e.markBatchReceived(0) {
		t.Fatal("first receipt of batchIndex 0 must not be reported as duplicate")
	}
	if !e.markBatchReceived(0) {
		t.Fatal("second receipt of batchIndex 0 (retransmit) must be reported as duplicate")
	}
	if e.markBatchReceived(1) {
		t.Fatal("first receipt of a different batchIndex must not be reported as duplicate")
	}
	if !e.markBatchReceived(1) {
		t.Fatal("retransmit of batchIndex 1 must be reported as duplicate")
	}
}

// TestSyncBatchEntry_MarkBatchReceived_ConcurrentSafe exercises markBatchReceived under
// the same mutex-holding discipline the call sites use, verifying it does not race or panic.
func TestSyncBatchEntry_MarkBatchReceived_ConcurrentSafe(t *testing.T) {
	e := &syncBatchEntry{}
	var wg sync.WaitGroup
	dupCount := make([]int, 20)

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			// Each goroutine sends the same batchIndex twice, mimicking a retransmit race.
			for j := 0; j < 2; j++ {
				e.mu.Lock()
				if e.markBatchReceived(idx) {
					dupCount[idx]++
				}
				e.mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	for idx, dups := range dupCount {
		if dups != 1 {
			t.Fatalf("batchIndex %d: expected exactly 1 duplicate detection out of 2 sends, got %d", idx, dups)
		}
	}
}

// TestSyncBatchGetOrCreate_InitializesReceivedIndexes verifies entries created via
// syncBatchGetOrCreate have a non-nil ReceivedIndexes map ready to use.
func TestSyncBatchGetOrCreate_InitializesReceivedIndexes(t *testing.T) {
	ctx := "test-ctx-" + t.Name()
	defer syncBatchDelete(1, ctx, "note")

	entry, created := syncBatchGetOrCreate(1, ctx, "note", 3)
	if !created {
		t.Fatal("expected created=true for a brand new context+type entry")
	}
	if entry.ReceivedIndexes == nil {
		t.Fatal("expected ReceivedIndexes to be initialized")
	}
	if entry.markBatchReceived(0) {
		t.Fatal("first receipt should not be a duplicate")
	}
	if !entry.markBatchReceived(0) {
		t.Fatal("second receipt should be a duplicate")
	}
}

// TestSyncBatchGetOrCreate_CreatedFlag_S3Regression covers the observability signal added in
// S3 (design §3.3 point 2): a second call for the same context+type must report created=false
// (existing entry reused), and after the entry is deleted (mimicking doSync's syncBatchDelete
// once a batch round completes), a later call for the same context+type must report
// created=true again — this is exactly the "late retransmit rebuilds an orphan entry" case the
// Debug log at the S3 call sites is meant to surface.
func TestSyncBatchGetOrCreate_CreatedFlag_S3Regression(t *testing.T) {
	ctx := "test-ctx-" + t.Name()
	defer syncBatchDelete(1, ctx, "note")

	_, created := syncBatchGetOrCreate(1, ctx, "note", 3)
	if !created {
		t.Fatal("first call: expected created=true")
	}

	_, created = syncBatchGetOrCreate(1, ctx, "note", 3)
	if created {
		t.Fatal("second call for the same context+type: expected created=false (entry reused)")
	}

	syncBatchDelete(1, ctx, "note")

	_, created = syncBatchGetOrCreate(1, ctx, "note", 3)
	if !created {
		t.Fatal("call after delete (simulating a late retransmit after doSync collected): expected created=true (orphan rebuild)")
	}
}

// syncBatchGetOrCreate 获取或创建指定 uid+context+type 的缓存条目，created 表示本次调用是否新建了条目。
func syncBatchGetOrCreate(uid int64, context, typeName string, totalBatches int) (entry *syncBatchEntry, created bool) {
	return scopedSyncBatch(uid, context, typeName, totalBatches, syncBatchScope{})
}

// syncBatchDelete 清理指定 uid+context+type 的缓存条目
// Delete the batch cache entry for the given uid + context + type
func syncBatchDelete(uid int64, context, typeName string) {
	syncBatchCacheMap.Delete(syncBatchKey(uid, context, typeName))
}

func TestSettingBatchScopeAndTypedPayload(t *testing.T) {
	h := newTestWSHarness(t, 709, "p:ws c:* f:*", "", false, 2)
	const ctx = "setting-round"
	key := syncBatchKey(709, ctx, "setting")
	defer syncBatchDelete(709, ctx, "setting")
	scope := syncBatchScope{vault: "v", lastTime: 3, cover: true}
	entry, created, ok := beginSyncBatch(h.ServerConn, ctx, "setting", scope, 1, 2)
	if !created || !ok {
		t.Fatal("initial batch rejected")
	}
	for _, bad := range []syncBatchScope{{vault: "v", lastTime: 3}, {vault: "v", lastTime: 4, cover: true}, {vault: "other", lastTime: 3, cover: true}} {
		if _, _, ok := beginSyncBatch(h.ServerConn, ctx, "setting", bad, 0, 2); ok {
			t.Fatal("mixed settings accepted")
		}
	}
	for _, invalid := range [][2]int{{-1, 2}, {2, 2}, {0, 3}} {
		if _, _, ok := beginSyncBatch(h.ServerConn, ctx, "setting", scope, invalid[0], invalid[1]); ok {
			t.Fatal("invalid index or total accepted")
		}
	}
	for _, item := range []string{"a", "duplicate"} {
		if collectBatch(entry, key, 1, []string{item}, []int{2}, []int{3}) != nil {
			t.Fatal("premature handoff")
		}
	}
	b := collectBatch(entry, key, 0, []string{"b"}, []int{4}, []int{5})
	if b == nil || len(b.items) != 2 || b.items[0] != "a" || b.items[1] != "b" ||
		len(b.deleted) != 2 || b.deleted[0] != 2 || b.deleted[1] != 4 || len(b.missing) != 2 || b.missing[0] != 3 || b.missing[1] != 5 {
		t.Fatalf("incorrect batch: %+v", b)
	}
	if collectBatch(entry, key, 0, []string{"again"}, []int(nil), nil) != nil {
		t.Fatal("duplicate completion")
	}
}

func BenchmarkSyncBatchCollection(b *testing.B) {
	const total = 20
	items := make([]dto.NoteSyncCheckRequest, 200)
	b.ReportAllocs()
	for b.Loop() {
		for i := 0; i < total; i++ {
			e, _ := scopedSyncBatch(1122, "bench", "note", total, syncBatchScope{vault: "v"})
			batch := collectBatch[dto.NoteSyncCheckRequest, dto.NoteSyncDelNote](e, syncBatchKey(1122, "bench", "note"), i, items, nil, nil)
			if i == total-1 && (batch == nil || len(batch.items) != len(items)*total) {
				b.Fatal("lost batch items")
			}
		}
	}
}
