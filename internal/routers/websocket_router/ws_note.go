package websocket_router

import (
	"context"
	"errors"
	"fmt"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/synccursor"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/convert"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"

	"go.uber.org/zap"
)

// NoteWSHandler WebSocket note handler
// NoteWSHandler WebSocket 笔记处理器
// Uses App Container to inject dependencies
// 使用 App Container 注入依赖
type NoteWSHandler struct {
	*WSHandler
}

// NewNoteWSHandler creates NoteWSHandler instance
// NewNoteWSHandler 创建 NoteWSHandler 实例
func NewNoteWSHandler(a *app.App) *NoteWSHandler {
	return &NoteWSHandler{
		WSHandler: NewWSHandler(a),
	}
}

// NoteModify rejects legacy unconditional WS note writes in favor of NoteCommit.
func (h *NoteWSHandler) NoteModify(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, NoteReceiveModify, msg, "NOTE_COMMIT_REQUIRED")
}

// NoteModifyCheck formerly wrote mtimes even for read-only tokens.
func (h *NoteWSHandler) NoteModifyCheck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, NoteReceiveCheck, msg, "COMMIT_REQUIRED")
}

// NoteDelete rejects legacy unconditional WS note deletes in favor of NoteCommitDelete.
func (h *NoteWSHandler) NoteDelete(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, NoteReceiveDelete, msg, "COMMIT_REQUIRED")
}

// NoteRename rejects legacy unconditional WS note renames in favor of NoteCommitRename.
func (h *NoteWSHandler) NoteRename(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, NoteReceiveRename, msg, "COMMIT_REQUIRED")
}

func (h *NoteWSHandler) NoteRePush(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.NoteGetRequest{}
	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.note.NoteReceiveMissing.BindAndValid", msg)
		return
	}
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "NoteRePush", params.Path, params.Vault)

	uid := c.User.UID
	note, err := h.App.GetNoteService(c.ClientType(), c.ClientName(), c.ClientVersion()).Get(c.Context(), uid, params)
	if err != nil {
		h.App.Logger().Debug("websocket_router.note.NoteRePush.Get: record not found or error, proceeding to send delete",
			zap.String(logger.FieldTraceID, c.TraceID),
			zap.Error(err))
	}

	if note != nil && note.Action != "delete" {
		c.ToResponse(code.Success.WithData(
			dto.NoteSyncModifyMessage{
				Path:             note.Path,
				PathHash:         note.PathHash,
				Content:          note.Content,
				ContentHash:      note.ContentHash,
				Ctime:            note.Ctime,
				Mtime:            note.Mtime,
				UpdatedTimestamp: note.UpdatedTimestamp,
				Revision:         computeTextRevision(note.UpdatedTimestamp, note.Mtime, note.Content),
			},
		).WithVault(params.Vault), NoteSyncModify)
	} else {
		// If note not found, send delete message to client to clean up local unauthorized creation
		// 如果未找到笔记，则向客户端发送删除消息，以清理本地未授权的创建
		c.ToResponse(code.Success.WithData(
			dto.NoteSyncDeleteMessage{
				Path:     params.Path,
				PathHash: params.PathHash,
			},
		).WithVault(params.Vault), NoteSyncDelete)
	}
}

func (h *NoteWSHandler) NoteSync(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.NoteSyncRequest{}

	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.note.NoteSync.BindAndValid", msg)
		return
	}
	if params.Direction != syncPull {
		c.ToResponse(code.ErrorInvalidParams.WithDetails("STRICT_SYNC_READ_ONLY").WithContext(params.Context).WithVault(params.Vault), msg.Type)
		return
	}

	if !receiveSyncBatch(h.WSHandler, c, params.Context, "note", NoteSyncBatchAck,
		syncBatchScope{vault: params.Vault, lastTime: params.LastTime, direction: params.Direction}, params.BatchIndex, params.TotalBatches,
		&params.Notes, &params.DelNotes, &params.MissingNotes) {
		return
	}
	h.doNoteSync(c, params)
}

// doNoteSync runs the read-only pull differential sync logic for notes.
func (h *NoteWSHandler) doNoteSync(c *pkgapp.WebsocketClient, params *dto.NoteSyncRequest) {
	ctx := c.Context()

	// Normalize all incoming paths (#451)
	for i := range params.Notes {
		params.Notes[i].Path, params.Notes[i].PathHash = normalizePathAndHash(params.Notes[i].Path, params.Notes[i].PathHash)
	}
	for i := range params.DelNotes {
		params.DelNotes[i].Path, params.DelNotes[i].PathHash = normalizePathAndHash(params.DelNotes[i].Path, params.DelNotes[i].PathHash)
	}
	for i := range params.MissingNotes {
		params.MissingNotes[i].Path, params.MissingNotes[i].PathHash = normalizePathAndHash(params.MissingNotes[i].Path, params.MissingNotes[i].PathHash)
	}

	noteSvc := h.App.GetNoteService(c.ClientType(), c.ClientName(), c.ClientVersion())

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "NoteSync", "", params.Vault)

	vault, err := h.App.VaultService.GetByName(ctx, c.User.UID, params.Vault)
	if err != nil {
		h.respondErrorWithMeta(c, code.ErrorNoteListFailed, err, "NoteSync.resolveVault", NoteReceiveSync, params.Vault, params.Context, "")
		return
	}

	// Record sync start time before querying to avoid missing writes that occur during query processing.
	// 查询前记录同步开始时间，防止查询处理期间的写入被遗漏（经典增量同步快照时间戳方案）。
	syncStartTime := synccursor.BeforeRead(c.User.UID)

	list, err := noteSvc.ListByLastTime(ctx, c.User.UID, params)
	if err != nil {
		h.respondErrorWithMeta(c, code.ErrorNoteListFailed, err, "websocket_router.note.NoteSync.ListByLastTime", NoteReceiveSync, params.Vault, params.Context, "")
		return
	}

	// The plugin always sends NoteSync, including for an empty inventory.
	// Record one accepted request per round, independent of batch count.
	if vault != nil && h.App.SyncLogService != nil {
		h.App.SyncLogService.Log(c.User.UID, vault.ID, domain.SyncLogType(syncPull),
			domain.SyncLogActionSyncStart, "", "", "", c.ClientType(), c.ClientName(), c.ClientVersion(), 0)
	}

	cNotes := make(map[string]dto.NoteSyncCheckRequest, len(params.Notes))
	for _, note := range params.Notes {
		cNotes[note.PathHash] = note
	}

	// Create message queue for collecting all messages to be sent
	// 创建消息队列，用于收集所有待发送的消息
	var messageQueue []dto.WSQueuedMessage

	var needModifyCount int64
	var needSyncMtimeCount int64

	cDelNotesKeys := make(map[string]struct{}, len(params.DelNotes))
	for _, note := range params.DelNotes {
		cDelNotesKeys[note.PathHash] = struct{}{}
	}

	hasWritePermission := pkgapp.VerifyPermissions(c.GetScope(), "ws", c.ClientType(), "note_w")

	// Handle notes missing on client (only for incremental sync)
	// 处理客户端缺失的笔记（仅限增量同步）
	if params.LastTime > 0 && len(params.MissingNotes) > 0 {
		for _, missingNote := range params.MissingNotes {
			if _, excluded := cDelNotesKeys[missingNote.PathHash]; excluded {
				continue
			}
			getParams := &dto.NoteGetRequest{
				Vault:    params.Vault,
				Path:     missingNote.Path,
				PathHash: missingNote.PathHash,
			}
			note, err := noteSvc.Get(ctx, c.User.UID, getParams)
			if err != nil {
				if errors.Is(err, code.ErrorNoteNotFound) {
					continue
				}
				h.respondErrorWithMeta(c, code.ErrorNoteGetFailed, err, "NoteSync.GetMissing", NoteReceiveSync, params.Vault, params.Context, missingNote.Path)
				return
			}
			if note != nil && note.Action != "delete" {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  NoteSyncModify,
					Data: dto.NoteSyncModifyMessage{
						Path:             note.Path,
						PathHash:         note.PathHash,
						Content:          note.Content,
						ContentHash:      note.ContentHash,
						Ctime:            note.Ctime,
						Mtime:            note.Mtime,
						UpdatedTimestamp: note.UpdatedTimestamp,
						Revision:         computeTextRevision(note.UpdatedTimestamp, note.Mtime, note.Content),
					},
				})
				needModifyCount++
				cDelNotesKeys[note.PathHash] = struct{}{}
			}
		}
	}

	strategy := c.OfflineSyncStrategy()
	queueNoteModify := func(note *dto.NoteDTO) {
		messageQueue = append(messageQueue, dto.WSQueuedMessage{
			Context: params.Context,
			Action:  NoteSyncModify,
			NoteID:  note.ID,
			Data: dto.NoteSyncModifyMessage{
				Path:             note.Path,
				PathHash:         note.PathHash,
				ContentHash:      note.ContentHash,
				Ctime:            note.Ctime,
				Mtime:            note.Mtime,
				UpdatedTimestamp: note.UpdatedTimestamp,
			},
		})
		needModifyCount++
	}

	for _, note := range list {
		if _, ok := cDelNotesKeys[note.PathHash]; ok {
			continue
		}
		if note.Action == "delete" {
			continue
		}

		if cNote, ok := cNotes[note.PathHash]; ok {
			if note.ContentHash == cNote.ContentHash && note.Mtime == cNote.Mtime {
				continue
			} else if note.ContentHash != cNote.ContentHash {
				if mirrorPull(params.Context) {
					queueNoteModify(note)
					continue
				}
				if cNote.Mtime < note.Mtime {
					switch strategy {
					case "ignoreTimeMerge", "manualMerge":
						if hasWritePermission {
							continue
						}
						h.App.Logger().Warn("websocket_router.note.NoteSync: permission denied for merge push, falling back to server version",
							zap.String(logger.FieldTraceID, c.TraceID),
							zap.Int64(logger.FieldUID, c.User.UID),
							zap.String(logger.FieldPath, note.Path))
						queueNoteModify(note)
					case "newTimeMerge", "":
						queueNoteModify(note)
					default:
						// Safe fallback for unrecognized offlineSyncStrategy (#440)
						h.App.Logger().Warn("websocket_router.note.NoteSync: unrecognized offlineSyncStrategy, falling back to newTimeMerge",
							zap.String(logger.FieldTraceID, c.TraceID),
							zap.String("offlineSyncStrategy", strategy),
							zap.String(logger.FieldPath, note.Path))
						queueNoteModify(note)
					}
				}
			} else {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  NoteSyncMtime,
					Data: dto.NoteSyncMtimeMessage{
						Path:             note.Path,
						Ctime:            note.Ctime,
						Mtime:            note.Mtime,
						UpdatedTimestamp: note.UpdatedTimestamp,
						Revision:         computeNoteDTORevision(h.App, c.User.UID, note),
					},
				})
				needSyncMtimeCount++
			}
		} else {
			queueNoteModify(note)
		}
	}

	c.IsFirstSync = true

	downloadUID := c.User.UID
	h.prepareSyncPages(c, "note", params.Context, params.Vault, messageQueue, func(ctx context.Context, noteID int64) (string, error) {
		n, err := noteSvc.GetByID(ctx, downloadUID, noteID)
		if err != nil {
			return "", err
		}
		if n == nil {
			return "", fmt.Errorf("note %d not found", noteID)
		}
		return n.Content, nil
	})

	// Send NoteSyncEnd message, containing all counts
	// 发送 NoteSyncEnd 消息，包含所有统计计数
	c.ToResponse(code.Success.WithData(
		dto.NoteSyncEndMessage{
			LastTime:           syncStartTime,
			NeedModifyCount:    needModifyCount,
			NeedSyncMtimeCount: needSyncMtimeCount,
		},
	).WithVault(params.Vault).WithContext(params.Context), NoteSyncEnd)
}

// NoteSyncPageAck handles WebSocket messages for client page ACK
// NoteSyncPageAck 处理客户端发来的分页下载 ACK 消息
func (h *NoteWSHandler) NoteSyncPageAck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.receiveSyncPageAck(c, msg, "note", NoteSyncEnd, dto.NoteSyncEndMessage{})
}

// UserInfo verifies and retrieves user info
// 函数名: UserInfo
// Function name: UserInfo
// usage: Retrieves user info from service layer and converts to UserSelectEntity structure needed by WebSocket (for WebSocket user verification).
// 函数使用说明: 从 service 层获取用户信息并转换成 WebSocket 需要的 UserSelectEntity 结构体（用于 WebSocket 用户验证）。
func (h *NoteWSHandler) UserInfo(c *pkgapp.WebsocketClient, uid int64) (*pkgapp.UserSelectEntity, error) {
	// Use WebSocket connection's long-lived context
	// 使用 WebSocket 连接的长生命周期 context
	ctx := c.Context()
	user, err := h.App.UserService.GetInfo(ctx, uid)

	var userEntity *pkgapp.UserSelectEntity
	if user != nil {
		userEntity = convert.StructAssign(user, &pkgapp.UserSelectEntity{}).(*pkgapp.UserSelectEntity)
	}

	return userEntity, err
}
