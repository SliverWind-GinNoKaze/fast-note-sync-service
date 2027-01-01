package websocket_router

import (
	"slices"
	"sync"
	"time"

	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"
	"go.uber.org/zap"
)

const (
	syncPull = "pull"
	syncPush = "push"
)

// Round IDs are client-generated. Two devices on one account can choose
// the same ID. Use the connection lifetime channel, without retaining its socket.
type syncCacheKey struct {
	uid           int64
	context, kind string
	done          <-chan struct{}
}

func roundKey(c *pkgapp.WebsocketClient, ctx, kind string) syncCacheKey {
	return syncCacheKey{c.User.UID, ctx, kind, connDoneChan(c)}
}

func connectionClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

type syncBatchScope struct {
	vault, direction string
	lastTime         int64
	cover            bool
	retryACK         bool
}

// A batch arriving out of order must not turn a pull into a write.
func beginSyncBatch(c *pkgapp.WebsocketClient, msgCtx, kind string, scope syncBatchScope, index, total int) (*syncBatchEntry, bool, bool) {
	reject := func(reason *code.Code) (*syncBatchEntry, bool, bool) {
		c.ToResponse(reason.WithVault(scope.vault).WithContext(msgCtx))
		return nil, false, false
	}
	switch scope.direction {
	case "", syncPull:
	case syncPush:
		permission := "note_w"
		if kind == "file" {
			permission = "file_w"
		}
		if !pkgapp.VerifyPermissions(c.GetScope(), "ws", c.ClientType(), permission) {
			return reject(code.ErrorAuthTokenScopeRestricted)
		}
	default:
		return reject(code.ErrorInvalidParams.WithDetails("Invalid sync direction"))
	}
	key := roundKey(c, msgCtx, kind)
	if total < 0 || index < 0 || index >= max(total, 1) {
		return reject(code.ErrorInvalidParams.WithDetails("Invalid sync batch index"))
	}
	if total <= 1 {
		if msgCtx != "" {
			if _, pending := syncBatchCacheMap.Load(key); pending {
				return reject(code.ErrorInvalidParams.WithDetails("Inconsistent sync batch parameters"))
			}
		}
		return nil, false, true
	}
	scope.retryACK = c.ProtoVersion >= 2 && msgCtx != "" && key.done != nil
	entry, created := scopedSyncBatch(key, total, scope)
	if entry.scope != scope || entry.TotalBatches != total {
		return reject(code.ErrorInvalidParams.WithDetails("Inconsistent sync batch parameters"))
	}
	return entry, created, true
}

type syncBatchEntry struct {
	key     syncCacheKey
	payload any            // *syncBatch[[]T,[]D], fixed by the resource kind in the cache key
	scope   syncBatchScope // Fixed at LoadOrStore, including when batches arrive out of order.
	mu      sync.Mutex     // 保护并发 append 与完成态切换（Guards concurrent appends & completion state）

	TotalBatches    int              // 期望总批次数（Expected total batches）
	ReceivedIndexes map[int]struct{} // 已收到的 BatchIndex 集合，用于去重重复上传（Received BatchIndex set, dedups retransmitted batches）
	completed       bool             // 标记是否已集齐并移交 do*Sync，防止并发重复触发

	UpdatedAt time.Time // 最近一次更新时间，用于 TTL 清理（Last update time for TTL cleanup; guarded by mu）
}

// markBatchReceived 检查给定 BatchIndex 是否已经收到过；若是首次收到则记录并返回 false，
// 若是重复收到（客户端因未收到 ack 而重传）则返回 true，调用方应跳过 append/计数、只重发 ack。
// 调用前必须持有 entry.mu。
// markBatchReceived checks whether batchIndex has already been received; on first receipt
// it records it and returns false, on a duplicate (client retransmitted after missing the
// ack) it returns true and the caller should skip append/count and just resend the ack.
// Caller must hold entry.mu.
func (e *syncBatchEntry) markBatchReceived(batchIndex int) (isDuplicate bool) {
	if e.ReceivedIndexes == nil {
		e.ReceivedIndexes = make(map[int]struct{})
	}
	if _, ok := e.ReceivedIndexes[batchIndex]; ok {
		return true
	}
	e.ReceivedIndexes[batchIndex] = struct{}{}
	return false
}

type syncBatch[T, D any] struct {
	items            []T
	deleted, missing []D
}

// Each decoded request owns its slices. Keep their headers until the final
// batch, then copy each row once in arrival order outside the entry lock.
func collectBatch[T, D any](e *syncBatchEntry, index int, items []T, deleted, missing []D) *syncBatch[T, D] {
	e.mu.Lock()
	if e.completed || e.markBatchReceived(index) {
		e.mu.Unlock()
		return nil
	}
	if e.payload == nil {
		e.payload = &syncBatch[[]T, []D]{}
	}
	parts := e.payload.(*syncBatch[[]T, []D])
	if len(items) > 0 {
		parts.items = append(parts.items, items)
	}
	if len(deleted) > 0 {
		parts.deleted = append(parts.deleted, deleted)
	}
	if len(missing) > 0 {
		parts.missing = append(parts.missing, missing)
	}
	e.UpdatedAt = time.Now()
	if len(e.ReceivedIndexes) < e.TotalBatches {
		e.mu.Unlock()
		return nil
	}
	e.completed = true
	e.payload = nil
	e.ReceivedIndexes = nil
	// Late retransmissions on the same socket get another ACK, never a
	// second diff. Contextless legacy requests cannot identify a new round.
	if !e.scope.retryACK {
		syncBatchCacheMap.CompareAndDelete(e.key, e)
	}
	e.mu.Unlock()
	return &syncBatch[T, D]{
		items:   slices.Concat(parts.items...),
		deleted: slices.Concat(parts.deleted...),
		missing: slices.Concat(parts.missing...),
	}
}

func receiveSyncBatch[T, D any](h *WSHandler, c *pkgapp.WebsocketClient, msgCtx, kind string, ack WebSocketSendAction,
	scope syncBatchScope, index, total int, items *[]T, deleted, missing *[]D) bool {
	entry, created, ok := beginSyncBatch(c, msgCtx, kind, scope, index, total)
	if !ok || entry == nil {
		return ok
	}
	if created {
		h.App.Logger().Debug("created new sync batch cache entry",
			zap.String(logger.FieldTraceID, c.TraceID), zap.String("kind", kind), zap.String("context", msgCtx),
			zap.Int("batchIndex", index), zap.Int("totalBatches", total))
	}
	batch := collectBatch(entry, index, *items, *deleted, *missing)
	// The sliding window needs an ACK even for duplicates and the final batch.
	c.ToResponse(code.Success.WithData(map[string]any{"context": msgCtx, "batchIndex": index}).
		WithVault(scope.vault).WithContext(msgCtx), ack)
	if batch == nil {
		return false
	}
	*items, *deleted, *missing = batch.items, batch.deleted, batch.missing
	return true
}

// syncBatchCacheMap 全局分批缓存 Map（Global batch cache map）
var syncBatchCacheMap sync.Map

const syncBatchCacheTTL = 5 * time.Minute

func init() {
	// 后台协程定时清理过期缓存，防止客户端异常离线导致内存泄漏
	// Background goroutine periodically cleans expired entries to prevent memory leaks on client disconnect
	go func() {
		for {
			time.Sleep(1 * time.Minute)
			cleanupExpiredBatchEntries(time.Now())
		}
	}()
}

// cleanupExpiredBatchEntries sweeps syncBatchCacheMap safely under each entry's mutex.
func cleanupExpiredBatchEntries(now time.Time) {
	syncBatchCacheMap.Range(func(k, v interface{}) bool {
		entry := v.(*syncBatchEntry)
		entry.mu.Lock()
		ttl := syncBatchCacheTTL
		if entry.completed {
			ttl = syncDownloadCompletedTTL
		}
		if connectionClosed(entry.key.done) || now.Sub(entry.UpdatedAt) > ttl {
			syncBatchCacheMap.CompareAndDelete(k, entry)
		}
		entry.mu.Unlock()
		return true
	})
}

func scopedSyncBatch(key syncCacheKey, totalBatches int, scope syncBatchScope) (*syncBatchEntry, bool) {
	if v, found := syncBatchCacheMap.Load(key); found {
		return v.(*syncBatchEntry), false
	}
	val, loaded := syncBatchCacheMap.LoadOrStore(key, &syncBatchEntry{
		key: key, scope: scope, TotalBatches: totalBatches,
		ReceivedIndexes: make(map[int]struct{}), UpdatedAt: time.Now(),
	})
	return val.(*syncBatchEntry), !loaded
}
