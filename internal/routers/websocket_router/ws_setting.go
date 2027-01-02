package websocket_router

import (
	"errors"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/synccursor"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	pkgjson "github.com/haierkeys/fast-note-sync-service/pkg/json"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
)

func settingSyncHashMatches(serverHash, serverContent, clientHash string) bool {
	if serverHash == clientHash {
		return true
	}
	if clientHash == "" {
		return false
	}
	return clientHash == util.EncodeHash32(serverContent) ||
		clientHash == util.EncodeHash32Bytes([]byte(serverContent))
}

// SettingWSHandler WebSocket setting handler
// SettingWSHandler WebSocket 配置处理器
// Uses App Container to inject dependencies
// 使用 App Container 注入依赖
type SettingWSHandler struct {
	*WSHandler
}

// NewSettingWSHandler creates SettingWSHandler instance
// NewSettingWSHandler 创建 SettingWSHandler 实例
func NewSettingWSHandler(a *app.App) *SettingWSHandler {
	return &SettingWSHandler{
		WSHandler: NewWSHandler(a),
	}
}

// SettingModify rejects legacy unconditional WS setting writes in favor of SettingCommit.
func (h *SettingWSHandler) SettingModify(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, SettingReceiveModify, msg, "COMMIT_REQUIRED")
}

// SettingModifyCheck formerly wrote mtimes even for read-only tokens.
func (h *SettingWSHandler) SettingModifyCheck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, SettingReceiveCheck, msg, "COMMIT_REQUIRED")
}

// SettingDelete rejects legacy unconditional WS setting deletes in favor of SettingCommitDelete.
func (h *SettingWSHandler) SettingDelete(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, SettingReceiveDelete, msg, "COMMIT_REQUIRED")
}

// SettingSync handles read-only setting synchronization messages.
// Accepts omitted direction or direction="pull"; rejects delSettings or non-pull direction with STRICT_SYNC_READ_ONLY.
func (h *SettingWSHandler) SettingSync(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.SettingSyncRequest{}
	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.setting.SettingSync.BindAndValid", msg)
		return
	}
	if len(params.DelSettings) > 0 {
		c.ToResponse(code.ErrorInvalidParams.WithDetails("STRICT_SYNC_READ_ONLY").WithContext(params.Context).WithVault(params.Vault), msg.Type)
		return
	}
	if !c.UseProtobuf() && len(msg.Data) > 0 {
		var dirMeta struct {
			Direction string `json:"direction"`
		}
		if err := pkgjson.Unmarshal(msg.Data, &dirMeta); err != nil || (dirMeta.Direction != "" && dirMeta.Direction != syncPull) {
			c.ToResponse(code.ErrorInvalidParams.WithDetails("STRICT_SYNC_READ_ONLY").WithContext(params.Context).WithVault(params.Vault), msg.Type)
			return
		}
	}

	if !receiveSyncBatch(h.WSHandler, c, params.Context, "setting", SettingSyncBatchAck,
		syncBatchScope{vault: params.Vault, lastTime: params.LastTime, cover: params.Cover}, params.BatchIndex, params.TotalBatches,
		&params.Settings, &params.DelSettings, &params.MissingSettings) {
		return
	}
	h.doSettingSync(c, params)
}

func (h *SettingWSHandler) doSettingSync(c *pkgapp.WebsocketClient, params *dto.SettingSyncRequest) {
	ctx := c.Context()

	// Normalize all incoming paths (#451)
	for i := range params.Settings {
		params.Settings[i].Path, params.Settings[i].PathHash = normalizePathAndHash(params.Settings[i].Path, params.Settings[i].PathHash)
	}
	for i := range params.DelSettings {
		params.DelSettings[i].Path, params.DelSettings[i].PathHash = normalizePathAndHash(params.DelSettings[i].Path, params.DelSettings[i].PathHash)
	}
	for i := range params.MissingSettings {
		params.MissingSettings[i].Path, params.MissingSettings[i].PathHash = normalizePathAndHash(params.MissingSettings[i].Path, params.MissingSettings[i].PathHash)
	}

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "SettingSync", "", params.Vault)

	if _, err := h.App.VaultService.GetByName(ctx, c.User.UID, params.Vault); err != nil {
		h.respondErrorWithMeta(c, code.ErrorVaultNotFound, err, "Sync.ResolveVault", SettingReceiveSync, params.Vault, params.Context, "")
		return
	}

	settingSvc := h.App.GetSettingService(c.ClientType(), c.ClientName(), c.ClientVersion())

	// Record sync start time before querying to avoid missing writes that occur during query processing.
	syncStartTime := synccursor.BeforeRead(c.User.UID)

	list, err := settingSvc.Sync(ctx, c.User.UID, params)
	if err != nil {
		h.respondErrorWithMeta(c, code.ErrorSettingListFailed, err, "websocket_router.setting.SettingSync.Sync", SettingReceiveSync, params.Vault, params.Context, "")
		return
	}

	cSettings := make(map[string]dto.SettingSyncCheckRequest, len(params.Settings))
	cSettingsKeys := make(map[string]struct{}, len(params.Settings))
	for _, s := range params.Settings {
		cSettings[s.PathHash] = s
		cSettingsKeys[s.PathHash] = struct{}{}
	}

	var messageQueue []dto.WSQueuedMessage

	var lastTime int64
	var needUploadCount int64
	var needModifyCount int64
	var needSyncMtimeCount int64
	var needDeleteCount int64

	cDelSettingsKeys := make(map[string]struct{}, len(params.DelSettings))
	for _, delSetting := range params.DelSettings {
		cDelSettingsKeys[delSetting.PathHash] = struct{}{}
		delete(cSettingsKeys, delSetting.PathHash)
	}

	hasWritePermission := pkgapp.VerifyPermissions(c.GetScope(), "ws", c.ClientType(), "config_w")

	// Handle settings missing on client (only for incremental sync)
	if params.LastTime > 0 && len(params.MissingSettings) > 0 {
		for _, missingSetting := range params.MissingSettings {
			if _, excluded := cDelSettingsKeys[missingSetting.PathHash]; excluded {
				continue
			}
			getParams := &dto.SettingGetRequest{
				Vault:    params.Vault,
				PathHash: missingSetting.PathHash,
			}
			setting, err := settingSvc.Get(ctx, c.User.UID, getParams)
			if err != nil {
				if errors.Is(err, code.ErrorSettingNotFound) {
					continue
				}
				h.respondErrorWithMeta(c, code.ErrorSettingGetFailed, err, "SettingSync.GetMissing", SettingReceiveSync, params.Vault, params.Context, missingSetting.Path)
				return
			}

			if setting != nil && setting.Action != "delete" {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  SettingSyncModify,
					Data: dto.SettingSyncModifyMessage{
						Vault:            params.Vault,
						Path:             setting.Path,
						PathHash:         setting.PathHash,
						Content:          setting.Content,
						ContentHash:      setting.ContentHash,
						Ctime:            setting.Ctime,
						Mtime:            setting.Mtime,
						UpdatedTimestamp: setting.UpdatedTimestamp,
						Revision:         computeTextRevision(setting.UpdatedTimestamp, setting.Mtime, setting.Content),
					},
				})
				needModifyCount++
				cDelSettingsKeys[setting.PathHash] = struct{}{}
			}
		}
	}

	for _, s := range list {
		if _, ok := cDelSettingsKeys[s.PathHash]; ok {
			continue
		}

		if s.Action == "delete" {
			_, clientHas := cSettings[s.PathHash]
			if clientHas {
				delete(cSettingsKeys, s.PathHash)
			}
			// Full sync (LastTime == 0): only emit SettingSyncDelete for settings actually present on the client (#471)
			if params.LastTime == 0 && !clientHas {
				continue
			}
			messageQueue = append(messageQueue, dto.WSQueuedMessage{
				Context: params.Context,
				Action:  SettingSyncDelete,
				Data: dto.SettingSyncDeleteMessage{
					Path:             s.Path,
					PathHash:         s.PathHash,
					Ctime:            s.Ctime,
					Mtime:            s.Mtime,
					UpdatedTimestamp: s.UpdatedTimestamp,
					Revision:         computeTombstoneRevision(s.UpdatedTimestamp),
				},
			})
			needDeleteCount++
		} else {
			if cSetting, ok := cSettings[s.PathHash]; ok {
				delete(cSettingsKeys, s.PathHash)
				sameContent := settingSyncHashMatches(s.ContentHash, s.Content, cSetting.ContentHash)
				if sameContent && s.Mtime == cSetting.Mtime {
					continue
				}
				// 强制覆盖连接端
				if params.Cover {
					messageQueue = append(messageQueue, dto.WSQueuedMessage{
						Context: params.Context,
						Action:  SettingSyncModify,
						Data: dto.SettingSyncModifyMessage{
							Vault:            params.Vault,
							Path:             s.Path,
							PathHash:         s.PathHash,
							Content:          s.Content,
							ContentHash:      s.ContentHash,
							Ctime:            s.Ctime,
							Mtime:            s.Mtime,
							UpdatedTimestamp: s.UpdatedTimestamp,
							Revision:         computeTextRevision(s.UpdatedTimestamp, s.Mtime, s.Content),
						},
					})
					needModifyCount++
					continue
				}
				if !sameContent {
					if s.Mtime >= cSetting.Mtime {
						messageQueue = append(messageQueue, dto.WSQueuedMessage{
							Context: params.Context,
							Action:  SettingSyncModify,
							Data: dto.SettingSyncModifyMessage{
								Vault:            params.Vault,
								Path:             s.Path,
								PathHash:         s.PathHash,
								Content:          s.Content,
								ContentHash:      s.ContentHash,
								Ctime:            s.Ctime,
								Mtime:            s.Mtime,
								UpdatedTimestamp: s.UpdatedTimestamp,
								Revision:         computeTextRevision(s.UpdatedTimestamp, s.Mtime, s.Content),
							},
						})
						needModifyCount++
					} else {
						if hasWritePermission {
							messageQueue = append(messageQueue, dto.WSQueuedMessage{
								Context: params.Context,
								Action:  SettingSyncNeedUpload,
								Data: dto.SettingSyncNeedUploadMessage{
									Path: s.Path,
								},
							})
							needUploadCount++
						} else {
							h.App.Logger().Warn("websocket_router.setting.SettingSync: permission denied for upload",
								zap.String(logger.FieldTraceID, c.TraceID),
								zap.Int64(logger.FieldUID, c.User.UID),
								zap.String(logger.FieldPath, s.Path))
						}
					}
				} else {
					messageQueue = append(messageQueue, dto.WSQueuedMessage{
						Context: params.Context,
						Action:  SettingSyncMtime,
						Data: dto.SettingSyncMtimeMessage{
							Path:             s.Path,
							Ctime:            s.Ctime,
							Mtime:            s.Mtime,
							UpdatedTimestamp: s.UpdatedTimestamp,
							Revision:         computeTextRevision(s.UpdatedTimestamp, s.Mtime, s.Content),
						},
					})
					needSyncMtimeCount++
				}
			} else {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  SettingSyncModify,
					Data: dto.SettingSyncModifyMessage{
						Vault:            params.Vault,
						Path:             s.Path,
						PathHash:         s.PathHash,
						Content:          s.Content,
						ContentHash:      s.ContentHash,
						Ctime:            s.Ctime,
						Mtime:            s.Mtime,
						UpdatedTimestamp: s.UpdatedTimestamp,
						Revision:         computeTextRevision(s.UpdatedTimestamp, s.Mtime, s.Content),
					},
				})
				needModifyCount++
			}
		}
	}

	// Use syncStartTime (recorded before query) as lastTime to prevent writes that occurred
	// during query processing from being permanently missed on the next incremental sync.
	lastTime = syncStartTime
	for pathHash := range cSettingsKeys {
		s := cSettings[pathHash]
		if hasWritePermission {
			messageQueue = append(messageQueue, dto.WSQueuedMessage{
				Context: params.Context,
				Action:  SettingSyncNeedUpload,
				Data:    dto.SettingSyncNeedUploadMessage{Path: s.Path},
			})
			needUploadCount++
		} else {
			h.App.Logger().Warn("websocket_router.setting.SettingSync: permission denied for upload",
				zap.String(logger.FieldTraceID, c.TraceID),
				zap.Int64(logger.FieldUID, c.User.UID),
				zap.String(logger.FieldPath, s.Path))
		}
	}

	h.prepareSyncPages(c, "setting", params.Context, params.Vault, messageQueue, nil)

	// Send SettingSyncEnd message
	c.ToResponse(code.Success.WithData(
		dto.SettingSyncEndMessage{
			LastTime:           lastTime,
			NeedUploadCount:    needUploadCount,
			NeedModifyCount:    needModifyCount,
			NeedSyncMtimeCount: needSyncMtimeCount,
			NeedDeleteCount:    needDeleteCount,
		},
	).WithVault(params.Vault).WithContext(params.Context), SettingSyncEnd)
}

// SettingSyncPageAck handles WebSocket messages for client page ACK
// SettingSyncPageAck 处理客户端发来的分页下载 ACK 消息
func (h *SettingWSHandler) SettingSyncPageAck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.receiveSyncPageAck(c, msg, "setting", SettingSyncEnd, dto.SettingSyncEndMessage{})
}

// SettingClear rejects legacy unconditional WS setting clear requests in favor of conditional commits.
func (h *SettingWSHandler) SettingClear(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, SettingReceiveClear, msg, "COMMIT_REQUIRED")
}

// SettingRePush handles setting missing pull request
// SettingRePush 处理配置缺失请求拉取
func (h *SettingWSHandler) SettingRePush(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.SettingGetRequest{}
	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.setting.SettingRePush.BindAndValid", msg)
		return
	}
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "SettingRePush", params.Path, params.Vault)

	ctx := c.Context()

	setting, err := h.App.GetSettingService(c.ClientType(), c.ClientName(), c.ClientVersion()).Get(ctx, c.User.UID, params)
	if err != nil {
		h.App.Logger().Debug("websocket_router.setting.SettingRePush.Get: record not found or error, proceeding to send delete",
			zap.String(logger.FieldTraceID, c.TraceID),
			zap.Error(err))
	}

	if setting != nil && setting.Action != "delete" {
		c.ToResponse(code.Success.WithData(
			dto.SettingSyncModifyMessage{
				Vault:            params.Vault,
				Path:             setting.Path,
				PathHash:         setting.PathHash,
				Content:          setting.Content,
				ContentHash:      setting.ContentHash,
				Ctime:            setting.Ctime,
				Mtime:            setting.Mtime,
				UpdatedTimestamp: setting.UpdatedTimestamp,
				Revision:         computeTextRevision(setting.UpdatedTimestamp, setting.Mtime, setting.Content),
			},
		).WithVault(params.Vault), SettingSyncModify)
	} else {
		// If setting not found, send delete message to client to clean up local unauthorized creation
		c.ToResponse(code.Success.WithData(
			dto.SettingSyncDeleteMessage{
				Path:     params.Path,
				PathHash: params.PathHash,
			},
		).WithVault(params.Vault), string(SettingSyncDelete))
	}
}
