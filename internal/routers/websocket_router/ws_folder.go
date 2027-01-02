package websocket_router

import (
	"errors"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/synccursor"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
)

type FolderWSHandler struct {
	*WSHandler
}

func NewFolderWSHandler(a *app.App) *FolderWSHandler {
	return &FolderWSHandler{WSHandler: NewWSHandler(a)}
}

// FolderSync handles read-only pull folder synchronization.
func (h *FolderWSHandler) FolderSync(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.FolderSyncRequest{}
	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.folder.FolderSync.BindAndValid", msg)
		return
	}
	if params.Direction != syncPull {
		c.ToResponse(code.ErrorInvalidParams.WithDetails("STRICT_SYNC_READ_ONLY").WithContext(params.Context).WithVault(params.Vault), msg.Type)
		return
	}

	if !receiveSyncBatch(h.WSHandler, c, params.Context, "folder", FolderSyncBatchAck,
		syncBatchScope{vault: params.Vault, lastTime: params.LastTime, direction: params.Direction}, params.BatchIndex, params.TotalBatches,
		&params.Folders, &params.DelFolders, &params.MissingFolders) {
		return
	}
	h.doFolderSync(c, params)
}

// doFolderSync runs the read-only pull folder differential sync logic.
func (h *FolderWSHandler) doFolderSync(c *pkgapp.WebsocketClient, params *dto.FolderSyncRequest) {
	ctx := c.Context()
	uid := c.User.UID

	// Normalize all incoming paths (#451)
	for i := range params.Folders {
		params.Folders[i].Path, params.Folders[i].PathHash = normalizePathAndHash(params.Folders[i].Path, params.Folders[i].PathHash)
	}
	for i := range params.DelFolders {
		params.DelFolders[i].Path, params.DelFolders[i].PathHash = normalizePathAndHash(params.DelFolders[i].Path, params.DelFolders[i].PathHash)
	}
	for i := range params.MissingFolders {
		params.MissingFolders[i].Path, params.MissingFolders[i].PathHash = normalizePathAndHash(params.MissingFolders[i].Path, params.MissingFolders[i].PathHash)
	}

	folderSvc := h.App.GetFolderService(c.ClientType(), c.ClientName(), c.ClientVersion())

	cFolders := make(map[string]dto.FolderSyncCheckRequest, len(params.Folders))
	for _, f := range params.Folders {
		cFolders[f.PathHash] = f
	}

	var messageQueue []dto.WSQueuedMessage
	var needModifyCount int64
	cDelFoldersKeys := make(map[string]struct{}, len(params.DelFolders))
	for _, folder := range params.DelFolders {
		cDelFoldersKeys[folder.PathHash] = struct{}{}
	}

	// Handle missing folders on client
	if params.LastTime > 0 && len(params.MissingFolders) > 0 {
		for _, missingFolder := range params.MissingFolders {
			if _, excluded := cDelFoldersKeys[missingFolder.PathHash]; excluded {
				continue
			}
			folder, err := folderSvc.Get(ctx, uid, &dto.FolderGetRequest{
				Vault:    params.Vault,
				Path:     missingFolder.Path,
				PathHash: missingFolder.PathHash,
			})
			if err != nil {
				if errors.Is(err, code.ErrorFolderNotFound) {
					continue
				}
				h.respondErrorWithMeta(c, code.ErrorFolderGetFailed, err, "FolderSync.GetMissing", FolderReceiveSync, params.Vault, params.Context, missingFolder.Path)
				return
			}
			if folder != nil && folder.Action != "delete" {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  FolderSyncModify,
					Data: dto.FolderSyncModifyMessage{
						Path:             folder.Path,
						PathHash:         folder.PathHash,
						Ctime:            folder.Ctime,
						Mtime:            folder.Mtime,
						UpdatedTimestamp: folder.UpdatedTimestamp,
						Revision:         computeTextRevision(folder.UpdatedTimestamp, folder.Mtime, ""),
					},
				})
				needModifyCount++
				cDelFoldersKeys[folder.PathHash] = struct{}{}
			}
		}
	}

	// Record sync start time before querying to avoid missing writes that occur during query processing.
	syncStartTime := synccursor.BeforeRead(c.User.UID)

	list, err := folderSvc.ListByUpdatedTimestamp(ctx, uid, params.Vault, params.LastTime)
	if err != nil {
		h.respondErrorWithMeta(c, code.ErrorFolderListFailed, err, "websocket_router.folder.FolderSync.ListByUpdatedTimestamp", FolderReceiveSync, params.Vault, params.Context, "")
		return
	}

	for _, folder := range list {
		if _, ok := cDelFoldersKeys[folder.PathHash]; ok {
			continue
		}
		if folder.Action == "delete" {
			continue
		}
		if _, exists := cFolders[folder.PathHash]; !exists {
			messageQueue = append(messageQueue, dto.WSQueuedMessage{
				Context: params.Context,
				Action:  FolderSyncModify,
				Data: dto.FolderSyncModifyMessage{
					Path:             folder.Path,
					PathHash:         folder.PathHash,
					Ctime:            folder.Ctime,
					Mtime:            folder.Mtime,
					UpdatedTimestamp: folder.UpdatedTimestamp,
					Revision:         computeTextRevision(folder.UpdatedTimestamp, folder.Mtime, ""),
				},
			})
			needModifyCount++
		}
	}

	h.prepareSyncPages(c, "folder", params.Context, params.Vault, messageQueue, nil)

	// Send FolderSyncEnd message
	c.ToResponse(code.Success.WithData(dto.FolderSyncEndMessage{
		LastTime:        syncStartTime,
		NeedModifyCount: needModifyCount,
	}).WithVault(params.Vault).WithContext(params.Context), FolderSyncEnd)
}

// FolderSyncPageAck handles WebSocket messages for client page ACK
// FolderSyncPageAck 处理客户端发来的分页下载 ACK 消息
func (h *FolderWSHandler) FolderSyncPageAck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.receiveSyncPageAck(c, msg, "folder", FolderSyncEnd, dto.FolderSyncEndMessage{})
}

// FolderModify rejects legacy unconditional WS folder writes in favor of FolderCommit.
func (h *FolderWSHandler) FolderModify(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, FolderReceiveModify, msg, "COMMIT_REQUIRED")
}

// FolderDelete rejects legacy unconditional WS folder deletes in favor of FolderCommitDelete.
func (h *FolderWSHandler) FolderDelete(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, FolderReceiveDelete, msg, "COMMIT_REQUIRED")
}

// FolderRename rejects legacy unconditional WS folder renames in favor of FolderCommitRename.
func (h *FolderWSHandler) FolderRename(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, FolderReceiveRename, msg, "COMMIT_REQUIRED")
}
