// Package service implements the business logic layer
// Package service 实现业务逻辑层
// This file retains package-level channel and message type definitions
// 本文件保留包级别的通道和消息类型定义
package service

import (
	"strings"

	"github.com/haierkeys/fast-note-sync-service/pkg/keyedmutex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
)

// NoteMigrateChannel migration task channel
// NoteMigrateChannel 迁移任务通道
var NoteMigrateChannel = make(chan NoteMigrateMsg, 1000)

// NoteMigrateMsg note migration message
// NoteMigrateMsg 笔记迁移消息
type NoteMigrateMsg struct {
	OldNoteID int64 // Old note ID // 旧笔记 ID
	NewNoteID int64 // New note ID // 新笔记 ID
	UID       int64 // User ID // 用户 ID
}

// NoteHistoryMsg note history record delayed processing message
// NoteHistoryMsg 笔记历史记录延时处理消息
type NoteHistoryMsg struct {
	NoteID int64 // Note ID // 笔记 ID
	UID    int64 // User ID // 用户 ID
}

// NoteHistoryChannel delayed task channel, background task will listen to this channel
// NoteHistoryChannel 延时任务通道，后台 task 会监听此通道
var NoteHistoryChannel = make(chan NoteHistoryMsg, 1000)

// NoteHistoryDelayPush pushes note to the delayed processing queue without blocking note writes.
// NoteHistoryDelayPush 非阻塞将笔记推送至延时处理队列，避免通道满时拖垮所有笔记写入。
func NoteHistoryDelayPush(noteID int64, uid int64) {
	select {
	case NoteHistoryChannel <- NoteHistoryMsg{NoteID: noteID, UID: uid}:
	default:
		zap.L().Warn("NoteHistoryChannel is full, dropping delayed history task",
			zap.Int64("noteID", noteID),
			zap.Int64("uid", uid),
			zap.Int("capacity", cap(NoteHistoryChannel)),
		)
	}
}

// normalizePathAndHash normalizes a resource path via util.NormalizePath and recomputes
// pathHash when the path changed during normalization or pathHash is empty.
// normalizePathAndHash 统一规范化路径并在路径发生变化或哈希为空时重算 PathHash。
func normalizePathAndHash(rawPath, rawHash string) (string, string) {
	if rawPath == "" {
		return rawPath, rawHash
	}
	norm := util.NormalizePath(rawPath)
	if norm == "" {
		return "", ""
	}
	if norm != rawPath || rawHash == "" {
		return norm, util.EncodeHash32(norm)
	}
	return norm, rawHash
}

// lockTwoKeys acquires two keyedmutex locks in deterministic lexicographical order
// to avoid deadlocks on concurrent bidirectional renames (A->B and B->A).
// lockTwoKeys 按字典序锁定两个 key，避免并发双向重命名（A->B 与 B->A）死锁。
func lockTwoKeys(kmu *keyedmutex.KeyedMutex, k1, k2 string) func() {
	if k1 == k2 {
		return kmu.Lock(k1)
	}
	if k1 > k2 {
		k1, k2 = k2, k1
	}
	u1 := kmu.Lock(k1)
	u2 := kmu.Lock(k2)
	return func() {
		u2()
		u1()
	}
}

// staleReviveToleranceMs is the clock-skew tolerance (5 minutes) applied on legacy
// (non-vNext) tombstone checks so a slow-clock device recreating/editing a note right
// after deletion is not silently wiped, while stale re-reports are still rejected (PR #480).
// staleReviveToleranceMs 为旧同步路径墓碑校验的时钟漂移容差（5 分钟，单位毫秒）。
const staleReviveToleranceMs = 5 * 60 * 1000

// isStaleOverTombstone reports whether a legacy client upload (mtime, ctime) fails to prove
// it is newer than a soft-delete tombstone timestamp (minus 5-minute clock-skew tolerance,
// all in milliseconds). Abnormal double-zero timestamps (mtime <= 0 && ctime <= 0) are
// explicitly treated as stale so corrupt/missing metadata cannot resurrect tombstones.
// Strictly used on legacy paths; vNext Commit uses exact "deleted:<ts>" baseHash checks.
// isStaleOverTombstone 判断旧路径客户端上传时间（mtime、ctime）是否均无法证明晚于软删墓碑时刻
// （含 5 分钟时钟漂移容差，毫秒）；双 0 异常时间戳显式判为陈旧拒绝复活。
func isStaleOverTombstone(mtime, ctime, deletedUpdatedTimestamp int64) bool {
	if deletedUpdatedTimestamp <= 0 {
		return false
	}
	cutoff := deletedUpdatedTimestamp - staleReviveToleranceMs
	fresh := func(ts int64) bool { return ts > 0 && ts >= cutoff }
	return !fresh(mtime) && !fresh(ctime)
}

// A single leading slash denotes the vault root in legacy client requests.
// Check raw segments before normalization can collapse a parent reference.
// Filesystem operations still require strict relative paths.
func validVaultPath(p string) bool {
	return util.ValidatePath(strings.TrimPrefix(p, "/"))
}
