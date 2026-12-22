package websocket_router

import (
	"errors"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/keyedmutex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
)

func (h *WSHandler) resourceFailure(c *pkgapp.WebsocketClient, p *dto.NoteModifyOrCreateRequest, action string, err error) {
	var failure *code.Code
	switch {
	case errors.Is(err, domain.ErrOperationReused):
		failure = code.ErrorInvalidParams.WithDetails("OP_ID_REUSED")
	case errors.Is(err, domain.ErrPrecondition):
		failure = code.ErrorSyncConflict.WithDetails("REVISION_CHANGED")
		if action == NoteCommitAck {
			failure = code.ErrorNoteConflict.WithDetails("REVISION_CHANGED")
		}
	case errors.As(err, &failure):
	default:
		h.logError(c, action, err)
		failure = code.ErrorDBQuery
	}
	c.ToResponse(failure.WithVault(p.Vault).WithContext(p.Context).WithPath(p.Path).WithClientOpID(p.ClientOpID), action)
}

func (h *WSHandler) bindResource(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage, action string) *dto.NoteModifyOrCreateRequest {
	var p dto.NoteModifyOrCreateRequest
	if valid, _ := c.BindAndValidWithAction(msg.Type, msg.Data, &p); !valid {
		h.resourceFailure(c, &p, action, code.ErrorInvalidParams)
		return nil
	}
	if cfg := h.App.Config(); cfg == nil || !cfg.Server.RequireResourceCommit {
		h.resourceFailure(c, &p, action, code.ErrorInvalidParams.WithDetails("RESOURCE_COMMIT_DISABLED"))
		return nil
	}
	if p.PathHash == "" {
		p.PathHash = util.EncodeHash32(p.Path)
	}
	return &p
}

func runCommit(c *pkgapp.WebsocketClient, svc any, p *dto.NoteModifyOrCreateRequest, temp string) (domain.CommittedResource, error) {
	s, ok := svc.(service.ResourceCommitService)
	if !ok {
		return domain.CommittedResource{}, code.ErrorDBQuery
	}
	return s.CommitResource(c.Context(), c.User.UID, p, temp)
}

func (h *SettingWSHandler) SettingCommit(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	p := h.bindResource(c, msg, SettingCommitAck)
	if p == nil {
		return
	}
	svc := h.App.GetSettingService(c.ClientType(), c.ClientName(), c.ClientVersion())
	res, err := runCommit(c, svc, p, "")
	if err != nil {
		h.resourceFailure(c, p, SettingCommitAck, err)
		return
	}
	c.FlushSyncJournal(p.Vault)
	c.ToResponse(code.Success.WithData(dto.SettingModifyAckMessage{LastTime: res.LastTime, Path: p.Path, PathHash: p.PathHash, ClientOpID: p.ClientOpID}).WithVault(p.Vault).WithContext(p.Context), SettingCommitAck)
	if res.Replay {
		return
	}
	c.BroadcastCommitted(code.Success.WithData(dto.SettingSyncModifyMessage{Vault: p.Vault, Path: p.Path, PathHash: p.PathHash, Content: p.Content, ContentHash: p.ContentHash, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedTimestamp: res.LastTime}).WithVault(p.Vault), true, SettingSyncModify)
}

func (h *FolderWSHandler) FolderCommit(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	p := h.bindResource(c, msg, FolderCommitAck)
	if p == nil {
		return
	}
	svc := h.App.GetFolderService(c.ClientType(), c.ClientName(), c.ClientVersion())
	res, err := runCommit(c, svc, p, "")
	if err != nil {
		h.resourceFailure(c, p, FolderCommitAck, err)
		return
	}
	c.FlushSyncJournal(p.Vault)
	c.ToResponse(code.Success.WithData(dto.FolderModifyAckMessage{LastTime: res.LastTime, Path: p.Path, PathHash: p.PathHash, ClientOpID: p.ClientOpID}).WithVault(p.Vault).WithContext(p.Context), FolderCommitAck)
	if res.Replay {
		return
	}
	c.BroadcastCommitted(code.Success.WithData(dto.FolderSyncModifyMessage{Path: p.Path, PathHash: p.PathHash, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedTimestamp: res.LastTime}).WithVault(p.Vault), true, FolderSyncModify)
}

// Session ownership is established before releasing the path reservation.
var strictUploadStarts = keyedmutex.New()

func (h *FileWSHandler) FileCommit(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	p := h.bindResource(c, msg, FileCommitAck)
	if p == nil {
		return
	}
	defer strictUploadStarts.Lock(c.UserID() + "\x00" + p.Vault + "\x00" + p.PathHash)()
	h.finishFileCommit(c, p, "")
}

func (h *FileWSHandler) finishFileCommit(c *pkgapp.WebsocketClient, p *dto.NoteModifyOrCreateRequest, temp string) {
	size, _, err := service.ParseAttachmentManifest(p.Content)
	chunk := getChunkSizeFromConfig(h.App.Config())
	if err != nil || chunk <= 0 || (size > 0 && (size-1)/chunk >= int64(^uint32(0))) {
		h.resourceFailure(c, p, FileCommitAck, code.ErrorInvalidParams)
		return
	}
	svc := h.App.GetFileService(c.ClientType(), c.ClientName(), c.ClientVersion())
	res, err := runCommit(c, svc, p, temp)
	if temp == "" && errors.Is(err, domain.ErrUploadRequired) {
		session, err := h.handleFileUploadSessionCreate(c, p.Vault, p.Path, p.PathHash, p.ContentHash, size, p.Ctime, p.Mtime, p.Context, p.ClientOpID, p)
		if err != nil {
			h.resourceFailure(c, p, FileCommitAck, err)
			return
		}
		c.ToResponse(code.Success.WithData(dto.FileSyncUploadMessage{Path: p.Path, PathHash: p.PathHash, SessionID: session.ID, ChunkSize: session.ChunkSize}).WithVault(p.Vault).WithContext(p.Context), FileUpload)
		return
	}
	if err != nil {
		h.resourceFailure(c, p, FileCommitAck, err)
		return
	}
	c.FlushSyncJournal(p.Vault)
	c.ToResponse(code.Success.WithData(dto.FileUploadAckMessage{LastTime: res.LastTime, Path: p.Path, PathHash: p.PathHash, ClientOpID: p.ClientOpID}).WithVault(p.Vault).WithContext(p.Context), FileCommitAck)
	if res.Replay {
		return
	}
	c.BroadcastCommitted(code.Success.WithData(dto.FileSyncModifyMessage{Path: p.Path, PathHash: p.PathHash, ContentHash: p.ContentHash, Size: size, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedTimestamp: res.LastTime}).WithVault(p.Vault), true, FileSyncUpdate)
}
