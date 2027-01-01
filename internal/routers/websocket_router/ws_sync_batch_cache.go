package websocket_router

import (
	"fmt"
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

type syncBatchScope struct {
	vault, direction string
	lastTime         int64
	cover            bool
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
	if total <= 1 {
		return nil, false, true
	}
	if index < 0 || index >= total {
		return reject(code.ErrorInvalidParams.WithDetails("Invalid sync batch index"))
	}
	entry, created := scopedSyncBatch(c.User.UID, msgCtx, kind, total, scope)
	if entry.scope != scope || entry.TotalBatches != total {
		return reject(code.ErrorInvalidParams.WithDetails("Inconsistent sync batch parameters"))
	}
	return entry, created, true
}

// syncBatchEntry 单个类型的分批缓存条目
// key 格式："{uid}_{context}_{type}"，例如 "1_uuid-xxx_note"、"1_uuid-xxx_file"
// 这样不同用户之间、以及 NoteSync / FileSync / SettingSync / FolderSync 即使共用同一 context 也不会互相污染
// Single-type batch cache entry. Key format: "{uid}_{context}_{type}" for UID and cross-type isolation.
type syncBatchEntry struct {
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
func collectBatch[T, D any](e *syncBatchEntry, key string, index int, items []T, deleted, missing []D) *syncBatch[T, D] {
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
	syncBatchCacheMap.CompareAndDelete(key, e)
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
	batch := collectBatch(entry, syncBatchKey(c.User.UID, msgCtx, kind), index, *items, *deleted, *missing)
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
		if now.Sub(entry.UpdatedAt) > syncBatchCacheTTL {
			syncBatchCacheMap.CompareAndDelete(k, entry)
		}
		entry.mu.Unlock()
		return true
	})
}

// syncBatchKey 构造缓存 key（Build cache key from uid + context + type name）
func syncBatchKey(uid int64, context, typeName string) string {
	return fmt.Sprintf("%d_%s_%s", uid, context, typeName)
}

func scopedSyncBatch(uid int64, context, typeName string, totalBatches int, scope syncBatchScope) (entry *syncBatchEntry, created bool) {
	key := syncBatchKey(uid, context, typeName)
	if existing, ok := syncBatchCacheMap.Load(key); ok {
		return existing.(*syncBatchEntry), false
	}
	val, loaded := syncBatchCacheMap.LoadOrStore(key, &syncBatchEntry{
		scope: scope,

		TotalBatches:    totalBatches,
		ReceivedIndexes: make(map[int]struct{}),
		UpdatedAt:       time.Now(),
	})
	return val.(*syncBatchEntry), !loaded
}
