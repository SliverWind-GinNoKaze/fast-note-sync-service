package websocket_router

import (
	"sync"
	"testing"
	"time"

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
	defer syncBatchCacheMap.Delete(syncCacheKey{1, ctx, "note", nil})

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

// Entries without a connection have no stable identity across rounds.
func TestSyncBatchGetOrCreate_CreatedFlag_S3Regression(t *testing.T) {
	ctx := "test-ctx-" + t.Name()
	defer syncBatchCacheMap.Delete(syncCacheKey{1, ctx, "note", nil})

	_, created := syncBatchGetOrCreate(1, ctx, "note", 3)
	if !created {
		t.Fatal("first call: expected created=true")
	}

	_, created = syncBatchGetOrCreate(1, ctx, "note", 3)
	if created {
		t.Fatal("second call for the same context+type: expected created=false (entry reused)")
	}

	syncBatchCacheMap.Delete(syncCacheKey{1, ctx, "note", nil})

	_, created = syncBatchGetOrCreate(1, ctx, "note", 3)
	if !created {
		t.Fatal("call after eviction: expected created=true")
	}
}

// syncBatchGetOrCreate 获取或创建指定 uid+context+type 的缓存条目，created 表示本次调用是否新建了条目。
func syncBatchGetOrCreate(uid int64, context, typeName string, totalBatches int) (entry *syncBatchEntry, created bool) {
	return scopedSyncBatch(syncCacheKey{uid, context, typeName, nil}, totalBatches, syncBatchScope{})
}

func TestSettingBatchScopeAndTypedPayload(t *testing.T) {
	h := newTestWSHarness(t, 709, "p:ws c:* f:*", "", false, 2)
	const ctx = "setting-round"
	defer syncBatchCacheMap.Delete(syncCacheKey{709, ctx, "setting", connDoneChan(h.ServerConn)})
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
	for _, invalid := range [][2]int{{-1, 2}, {2, 2}, {0, 3}, {0, 1}, {0, 0}, {0, -1}} {
		if _, _, ok := beginSyncBatch(h.ServerConn, ctx, "setting", scope, invalid[0], invalid[1]); ok {
			t.Fatal("invalid index or total accepted")
		}
	}
	for _, item := range []string{"a", "duplicate"} {
		if collectBatch(entry, 1, []string{item}, []int{2}, []int{3}) != nil {
			t.Fatal("premature handoff")
		}
	}
	b := collectBatch(entry, 0, []string{"b"}, []int{4}, []int{5})
	if b == nil || len(b.items) != 2 || b.items[0] != "a" || b.items[1] != "b" ||
		len(b.deleted) != 2 || b.deleted[0] != 2 || b.deleted[1] != 4 || len(b.missing) != 2 || b.missing[0] != 3 || b.missing[1] != 5 {
		t.Fatalf("incorrect batch: %+v", b)
	}
	for i := range 2 {
		retry, created, ok := beginSyncBatch(h.ServerConn, ctx, "setting", scope, i, 2)
		if !ok || created || retry != entry || collectBatch(retry, i, []string{"again"}, []int(nil), nil) != nil {
			t.Fatal("late retransmission triggered a second handoff")
		}
	}
	entry.mu.Lock()
	if entry.payload != nil || entry.ReceivedIndexes != nil {
		t.Error("completed marker retained batch data")
	}
	entry.UpdatedAt = time.Now().Add(-syncDownloadCompletedTTL - time.Second)
	entry.mu.Unlock()
	cleanupExpiredBatchEntries(time.Now())
	if _, found := syncBatchCacheMap.Load(entry.key); found {
		t.Fatal("expired completion marker retained")
	}
}

func BenchmarkSyncBatchCollection(b *testing.B) {
	const total = 20
	items := make([]dto.NoteSyncCheckRequest, 200)
	b.ReportAllocs()
	for b.Loop() {
		for i := 0; i < total; i++ {
			e, _ := scopedSyncBatch(syncCacheKey{1122, "bench", "note", nil}, total, syncBatchScope{vault: "v"})
			batch := collectBatch[dto.NoteSyncCheckRequest, dto.NoteSyncDelNote](e, i, items, nil, nil)
			if i == total-1 && (batch == nil || len(batch.items) != len(items)*total) {
				b.Fatal("lost batch items")
			}
		}
	}
}

// Re-read the map on every arrival, including retransmissions that start
// after another goroutine has handed the complete batch to the diff engine.
func TestConcurrentSameAccountBatchesPerConnection(t *testing.T) {
	const peers, total, copies = 8, 8, 4
	const ctx = "shared-concurrent-context"
	scope := syncBatchScope{vault: "shared"}
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan int, peers*total*copies)
	for id := range peers {
		c := newTestWSHarness(t, 811, "p:ws c:* f:*", "", false, 2).ServerConn
		defer syncBatchCacheMap.Delete(roundKey(c, ctx, "setting"))
		for part := range total {
			for range copies {
				wg.Go(func() {
					<-start
					e, _, ok := beginSyncBatch(c, ctx, "setting", scope, part, total)
					if !ok || e == nil {
						t.Errorf("peer %d batch %d rejected", id, part)
						return
					}
					b := collectBatch(e, part, []int{id*total + part}, []int(nil), nil)
					if b == nil {
						return
					}
					results <- id
					seen := map[int]bool{}
					for _, item := range b.items {
						if item/total != id || seen[item] {
							t.Errorf("peer %d received foreign or duplicate item %d", id, item)
						}
						seen[item] = true
					}
					if len(seen) != total {
						t.Errorf("peer %d lost items: %v", id, seen)
					}
				})
			}
		}
	}
	wg.Go(func() {
		<-start
		for range 20 {
			cleanupExpiredBatchEntries(time.Now())
		}
	})
	close(start)
	wg.Wait()
	close(results)
	var counts [peers]int
	for id := range results {
		counts[id]++
	}
	for id, n := range counts {
		if n != 1 {
			t.Errorf("peer %d completed %d times", id, n)
		}
	}
}
