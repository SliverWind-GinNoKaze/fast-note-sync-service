package websocket_router

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/synccursor"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/keyedmutex"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"
	"github.com/haierkeys/fast-note-sync-service/pkg/safego"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

// FileWSHandler WebSocket file handler
// FileWSHandler WebSocket 文件处理器
// Uses App Container to inject dependencies
// 使用 App Container 注入依赖
type FileWSHandler struct {
	*WSHandler
}

// NewFileWSHandler creates FileWSHandler instance
// NewFileWSHandler 创建 FileWSHandler 实例
func NewFileWSHandler(a *app.App) *FileWSHandler {
	return &FileWSHandler{
		WSHandler: NewWSHandler(a),
	}
}

type FileUploadBinaryChunkSession struct {
	commit          *dto.NoteModifyOrCreateRequest
	owner           *pkgapp.WebsocketClient
	confirmedPrefix int64
	ID              string              // Session ID // 会话 ID
	Vault           string              // Vault Name // 仓库名称
	Path            string              // File Path // 文件路径
	PathHash        string              // File Path Hash // 文件路径哈希值
	ContentHash     string              // File Content Hash // 文件内容哈希值
	Ctime           int64               // Creation time // 创建时间
	Mtime           int64               // Modification time // 修改时间
	Size            int64               // File size // 文件大小
	TotalChunks     int64               // Total chunks // 总分块数
	UploadedChunks  int64               // Uploaded chunks // 已上传分块数
	UploadedBytes   int64               // Uploaded bytes // 已上传字节数
	ChunkSize       int64               // Chunk size // 分块大小
	SavePath        string              // Temp save path // 临时保存路径
	FileHandle      *os.File            // File handle // 文件句柄
	mu              sync.Mutex          // Mutex to protect concurrent operations // 互斥锁，保护并发操作
	CreatedAt       time.Time           // Created time // 创建时间
	CancelFunc      context.CancelFunc  // Cancel function for timeout control // 取消函数，用于超时控制
	inflightChunks  map[uint32]struct{} // Chunks currently being written // 正在写入中的分块索引集合
	uploadedChunks  map[uint32]struct{} // Record of uploaded chunk indices for idempotency // 已上传分块索引记录，用于幂等
	completing      bool                // Whether upload completion is currently executing // 是否已有协程进入完成阶段
	isCompleted     bool                // Whether upload is completely finished // 上传是否已彻底完成
	Context         string              // Context // 上下文
	ClientOpID      string              // Client operation ID from FileCommit echoed in final ACK // 来自 FileCommit 的客户端操作 ID，在最终 ACK 中原样回显
}

func (s *FileUploadBinaryChunkSession) Cleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Cancel timeout timer
	// 取消超时定时器
	if s.CancelFunc != nil {
		s.CancelFunc()
		s.CancelFunc = nil
	}
	s.owner = nil

	if s.FileHandle != nil {
		if err := s.FileHandle.Close(); err != nil {
			zap.L().Warn("cleanup: failed to close file handle",
				zap.String(logger.FieldSessionID, s.ID),
				zap.String(logger.FieldPath, s.Path),
				zap.String(logger.FieldMethod, "FileUploadBinaryChunkSession.Cleanup"),
				zap.Error(err),
			)
		}
		s.FileHandle = nil
	}
	// Completion owns the temporary file until the move or error cleanup finishes.
	// 文件交给完成协程后，仅由完成协程移动或在失败时清理。
	if s.completing && !s.isCompleted {
		return
	}
	// Check if SavePath exists before attempting to remove it
	if s.SavePath != "" {
		if _, err := os.Stat(s.SavePath); err == nil {
			if err := os.Remove(s.SavePath); err != nil {
				zap.L().Warn("cleanup: failed to remove temp file",
					zap.String(logger.FieldSessionID, s.ID),
					zap.String(logger.FieldPath, s.SavePath),
					zap.String(logger.FieldMethod, "FileUploadBinaryChunkSession.Cleanup"),
					zap.Error(err),
				)
			}
		}
		s.SavePath = ""
	}
}

// abortCompletion is called only by the goroutine that claimed completion. A timeout
// may already have detached the session, so clean up through this reference.
// 完成协程独占调用。超时清理可能已移除会话，直接通过原引用回收文件。
func (s *FileUploadBinaryChunkSession) abortCompletion(c *pkgapp.WebsocketClient) {
	c.Server.RemoveSession(c.UserID(), s.ID)
	s.mu.Lock()
	s.isCompleted = true
	s.completing = false
	s.mu.Unlock()
	s.Cleanup()
}

// GetVault returns the vault name of the session safely (implements pkgapp.VaultPathHashGetter).
func (s *FileUploadBinaryChunkSession) GetVault() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Vault
}

// GetPathHash returns the path hash of the session safely (implements pkgapp.PathHashGetter & VaultPathHashGetter).
func (s *FileUploadBinaryChunkSession) GetPathHash() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.PathHash
}

// GetContext returns the context string of the session safely.
func (s *FileUploadBinaryChunkSession) GetContext() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Context
}

func (s *FileUploadBinaryChunkSession) GetCreatedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.CreatedAt
}

// FileDownloadChunkSession defines the session state for file chunk download
// Used to track progress and file info for large file chunk downloads
// FileDownloadChunkSession 定义文件分块下载的会话状态。
// 用于跟踪大文件分块下载的进度和文件信息。
type FileDownloadChunkSession struct {
	Window      *pkgapp.DownloadWindow
	SessionID   string // Session ID // 会话 ID
	Path        string // File path (for logging) // 文件路径(用于日志)
	Size        int64  // File size // 文件大小
	TotalChunks int64  // Total chunks // 总分块数
	ChunkSize   int64  // Chunk size // 分块大小
	SavePath    string // File actual save path // 文件实际保存路径
	ContentHash string // Content hash // 内容哈希
}

// FileUploadCheck rejects legacy unconditional WS file uploads in favor of FileCommit.
func (h *FileWSHandler) FileUploadCheck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, FileReceiveUploadCheck, msg, "FILE_COMMIT_REQUIRED")
}

// FileUploadChunkBinary handles binary data for file chunk upload.
// FileUploadChunkBinary 处理文件分块上传的二进制数据。
func (h *FileWSHandler) FileUploadChunkBinary(c *pkgapp.WebsocketClient, data []byte) {
	// Defense-in-depth auth guard in case binary frames ever reach this handler without an authenticated user (PR #502).
	// 纵深鉴权守卫：若未认证连接意外进入二进制分块上传处理器，立即拒绝（PR #502）。
	if c == nil || c.User == nil {
		if c != nil {
			h.logWarn(c, "FileUploadChunkBinary: unauthenticated binary frame rejected")
			c.ToResponse(code.ErrorNotUserAuthToken)
		}
		return
	}

	// Check if context is cancelled (connection might be closed)
	// 检查 context 是否已取消（连接可能已关闭）
	select {
	case <-c.Context().Done():
		h.logInfo(c, "FileUploadChunkBinary: context cancelled, skipping chunk processing")
		return
	default:
	}

	// Verify permissions (file_w scope required for file chunk upload)
	// 校验权限 (文件分块上传需要拥有 file_w 权限范围)
	if !pkgapp.VerifyPermissions(c.GetScope(), "ws", c.ClientType(), "file_w") {
		h.logWarn(c, "FileUploadChunkBinary: permission denied for file_w")
		c.RespondUploadError(code.ErrorAuthTokenScopeRestricted.WithDetails("Permission denied: file_w"), data)
		return
	}

	if len(data) < 40 {
		h.logError(c, "websocket_router.file.FileUploadChunkBinary", fmt.Errorf("invalid data length: %d", len(data)))
		c.RespondUploadError(code.ErrorInvalidParams.WithDetails("invalid chunk header"), data)
		return
	}

	// Parse session ID and chunk index
	// 解析会话 ID 和分块索引
	sessionID := string(data[:36])
	chunkIndex := binary.BigEndian.Uint32(data[36:40])
	chunkData := data[40:]

	uidStr := c.UserID()
	// Get session from global server (supports cross-connection)
	// 从全局服务器获取会话 (支持跨连接)
	binarySession := c.Server.GetSession(uidStr, sessionID)

	if binarySession == nil {
		h.logError(c, "websocket_router.file.FileUploadChunkBinary", fmt.Errorf("session not found: %s", sessionID))
		c.ToResponse(code.ErrorFileUploadSessionNotFound.WithData(map[string]string{
			"sessionID": sessionID,
		}))
		return
	}

	session, ok := binarySession.(*FileUploadBinaryChunkSession)
	if !ok || session == nil {
		h.logError(c, "websocket_router.file.FileUploadChunkBinary", fmt.Errorf("session is nil: %s", sessionID))
		c.ToResponse(code.ErrorFileUploadSessionNotFound.WithData(map[string]string{
			"sessionID": sessionID,
		}))
		return
	}

	// Verify Vault restriction for binary chunk upload session (#458, fail-closed)
	session.mu.Lock()
	sessionVault, sessionCtx, sessionPath := session.Vault, session.Context, session.Path
	session.mu.Unlock()
	if allowedVaults := c.GetVaults(); allowedVaults != "" {
		if sessionVault == "" || !util.VerifyVaultAccess(allowedVaults, sessionVault) {
			h.logWarn(c, "FileUploadChunkBinary: vault access restricted",
				zap.String("sessionID", sessionID),
				zap.String("vault", sessionVault))
			resp := code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted: " + sessionVault)
			if sessionVault != "" {
				resp = resp.WithVault(sessionVault)
			}
			if sessionCtx != "" {
				resp = resp.WithContext(sessionCtx)
			}
			c.ToResponse(resp.WithData(map[string]string{"sessionID": sessionID, "path": sessionPath}))
			return
		}
	}

	session.mu.Lock()
	// 1. Check if completely finished or currently completing (Idempotency for late/duplicate chunks)
	if session.isCompleted || session.completing {
		session.mu.Unlock()
		c.ToResponse(code.Success)
		return
	}

	// 2. Validate chunk bounds (handle 0-byte files explicitly: allow chunkIndex==0 && len==0)
	var offset int64
	if session.Size == 0 {
		if chunkIndex != 0 || len(chunkData) != 0 {
			sessPath := session.Path
			session.mu.Unlock()
			h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails("invalid chunk for empty file").WithVault(sessionVault).WithContext(sessionCtx),
				fmt.Errorf("invalid chunk for empty file: index=%d len=%d", chunkIndex, len(chunkData)),
				map[string]string{"sessionID": sessionID, "path": sessPath},
				"websocket_router.file.FileUploadChunkBinary.BoundsCheck")
			return
		}
		offset = 0
	} else {
		offset = int64(chunkIndex) * session.ChunkSize
		if session.ChunkSize <= 0 || int64(chunkIndex) >= session.TotalChunks || offset < 0 || offset >= session.Size ||
			int64(len(chunkData)) != min(session.ChunkSize, session.Size-offset) {
			sessPath := session.Path
			totalChunks := session.TotalChunks
			totalSize := session.Size
			session.mu.Unlock()
			h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails("chunk out of bounds").WithVault(sessionVault).WithContext(sessionCtx),
				fmt.Errorf("chunk out of bounds: index=%d totalChunks=%d offset=%d len=%d size=%d", chunkIndex, totalChunks, offset, len(chunkData), totalSize),
				map[string]string{"sessionID": sessionID, "path": sessPath},
				"websocket_router.file.FileUploadChunkBinary.BoundsCheck")
			return
		}
	}

	if session.uploadedChunks == nil {
		session.uploadedChunks = make(map[uint32]struct{})
	}
	if session.inflightChunks == nil {
		session.inflightChunks = make(map[uint32]struct{})
	}

	// 3. Check if chunk index has been uploaded or is currently in-flight (Idempotency for duplicate/concurrent chunks)
	if _, uploaded := session.uploadedChunks[chunkIndex]; uploaded {
		session.mu.Unlock()
		c.ToResponse(code.Success)
		return
	}
	if _, inflight := session.inflightChunks[chunkIndex]; inflight {
		session.mu.Unlock()
		c.ToResponse(code.Success)
		return
	}

	if session.FileHandle == nil {
		if session.SavePath == "" {
			session.mu.Unlock()
			c.ToResponse(code.ErrorFileUploadSessionNotFound.WithData(map[string]string{
				"sessionID": sessionID,
				"path":      sessionPath,
			}).WithVault(sessionVault).WithContext(sessionCtx))
			return
		}
		// Lazy initialize file handle on first chunk
		f, err := os.Create(session.SavePath)
		if err != nil {
			session.mu.Unlock()
			h.handleFileUploadSessionCleanup(c, sessionID)
			h.respondErrorWithData(c, code.ErrorFileUploadFailed.WithVault(sessionVault).WithContext(sessionCtx), err, map[string]string{"sessionID": sessionID, "path": sessionPath}, "websocket_router.file.FileUploadChunkBinary.Create")
			return
		}
		session.FileHandle = f
	}
	fileHandle := session.FileHandle
	session.inflightChunks[chunkIndex] = struct{}{}
	session.mu.Unlock()

	if len(chunkData) > 0 {
		if _, err := fileHandle.WriteAt(chunkData, offset); err != nil {
			session.mu.Lock()
			delete(session.inflightChunks, chunkIndex)
			session.mu.Unlock()
			// Cleanup session on fatal error
			h.handleFileUploadSessionCleanup(c, sessionID)
			h.respondErrorWithData(c, code.ErrorFileUploadFailed.WithVault(sessionVault).WithContext(sessionCtx), err, map[string]string{"sessionID": sessionID, "path": sessionPath}, "websocket_router.file.FileUploadChunkBinary.WriteAt")
			return
		}
	}

	// Commit chunk and atomically claim completion so at most ONE goroutine commits the uploaded file.
	session.mu.Lock()
	delete(session.inflightChunks, chunkIndex)
	session.uploadedChunks[chunkIndex] = struct{}{}
	session.UploadedChunks = int64(len(session.uploadedChunks))
	session.UploadedBytes += int64(len(chunkData))
	oldPrefix := session.confirmedPrefix
	session.confirmedPrefix = pkgapp.ContiguousChunks(oldPrefix, session.uploadedChunks)
	next, block, pathHashForAck := session.confirmedPrefix, session.ChunkSize, session.PathHash
	checkpoint := session.Size >= 8<<20 && (next/4 > oldPrefix/4 || next == 1)

	expectedChunks := session.TotalChunks
	if session.Size == 0 && expectedChunks == 0 {
		expectedChunks = 1
	}

	shouldComplete := len(session.uploadedChunks) == int(expectedChunks) && len(session.inflightChunks) == 0 && !session.completing && !session.isCompleted
	var cancelFunc context.CancelFunc
	var handleToClose *os.File
	var savePath, uploadedPath, uploadedClientOpID string
	var uploadedBytes, uploadedChunksCount, totalSize int64
	if shouldComplete {
		sessionCtx = session.Context
		session.completing = true
		cancelFunc = session.CancelFunc
		session.CancelFunc = nil
		handleToClose = session.FileHandle
		session.FileHandle = nil
		savePath = session.SavePath
		uploadedPath = session.Path
		uploadedClientOpID = session.ClientOpID
		uploadedBytes = session.UploadedBytes
		uploadedChunksCount = session.UploadedChunks
		totalSize = session.Size
	}
	session.mu.Unlock()

	if !shouldComplete {
		if checkpoint {
			c.ConfirmUploadPrefix(sessionVault, sessionID, sessionPath, pathHashForAck, next, block)
		}
		return
	}

	h.logInfo(c, "FileUploadComplete: upload finished",
		zap.String("sessionID", sessionID),
		zap.String("path", uploadedPath),
		zap.Int64("uploadedBytes", uploadedBytes),
		zap.Int64("totalSize", totalSize),
		zap.Int64("uploadedChunks", uploadedChunksCount),
		zap.Int64("totalChunks", expectedChunks))

	// Cancel timeout timer
	if cancelFunc != nil {
		cancelFunc()
	}

	// Close temp file handle
	if handleToClose != nil {
		if err := handleToClose.Close(); err != nil {
			session.abortCompletion(c)
			h.respondErrorWithData(c, code.ErrorFileUploadFailed.WithVault(sessionVault).WithContext(sessionCtx), err, map[string]string{"sessionID": sessionID, "path": uploadedPath}, "websocket_router.file.FileUploadChunkBinary.Close")
			return
		}
	}

	defer session.abortCompletion(c)
	if session.commit == nil {
		resp := code.ErrorInvalidParams.WithDetails("FILE_COMMIT_REQUIRED").WithVault(sessionVault).WithContext(sessionCtx).WithPath(uploadedPath)
		if uploadedClientOpID != "" {
			resp = resp.WithClientOpID(uploadedClientOpID)
		}
		c.ToResponse(resp, FileUploadAck)
		return
	}
	p := *session.commit
	p.Context = sessionCtx
	h.finishFileCommit(c, &p, savePath)
}

// FileDelete rejects legacy unconditional WS file deletes in favor of FileCommitDelete.
func (h *FileWSHandler) FileDelete(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, FileReceiveDelete, msg, "COMMIT_REQUIRED")
}

// FileRename rejects legacy unconditional WS file renames in favor of FileCommitRename.
func (h *FileWSHandler) FileRename(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.rejectLegacyWrite(c, FileReceiveRename, msg, "COMMIT_REQUIRED")
}

// FileChunkDownload handles file chunk download request.
// Client requests file download via this interface, server creates download session and starts sending chunks.
// FileChunkDownload 处理文件分片下载请求。
// 客户端通过此接口请求下载文件,服务端创建下载会话并开始发送分片。
func (h *FileWSHandler) FileChunkDownload(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.FileGetRequest{}

	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.file.FileChunkDownload.BindAndValid", msg)
		return
	}
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	ctx := c.Context()

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "FileChunkDownload", params.Path, params.Vault)

	// Get file info
	// 获取文件信息
	fileService := h.App.GetFileService(c.ClientType(), c.ClientName(), c.ClientVersion())
	fileSvc, err := fileService.Get(ctx, c.User.UID, params)
	if err != nil {
		h.respondError(c, code.ErrorFileGetFailed, err, "websocket_router.file.FileChunkDownload.Get", msg)
		return
	}

	// Check if file exists on disk
	// 检查文件是否存在于磁盘
	if _, err := os.Stat(fileSvc.SavePath); os.IsNotExist(err) {
		h.respondError(c, code.ErrorFileGetFailed, fmt.Errorf("file not found on disk: %s (path: %s, pathHash: %s)", fileSvc.SavePath, fileSvc.Path, fileSvc.PathHash), "websocket_router.file.FileChunkDownload.Stat", msg)
		return
	}

	// Create download session
	// 创建下载会话
	sessionID := uuid.New().String()
	chunkSize := getChunkSizeFromConfig(h.App.Config()) // 从注入的配置获取

	// Calculate total chunks
	// 计算总分块数
	totalChunks := util.Ceil(fileSvc.Size, chunkSize)

	// Initialize download session
	// 初始化下载会话
	session := &FileDownloadChunkSession{
		SessionID:   sessionID,
		Path:        fileSvc.Path,
		Size:        fileSvc.Size,
		TotalChunks: totalChunks,
		ChunkSize:   chunkSize,
		SavePath:    fileSvc.SavePath,
		ContentHash: fileSvc.ContentHash,
	}

	session.Window = c.NewDownloadWindow(params.Vault, sessionID, session.Size, chunkSize)
	if session.Window != nil {
		c.AnnounceDownload(session.Window, params.Context, map[string]any{
			"sessionId": sessionID, "path": fileSvc.Path, "size": session.Size, "chunkSize": chunkSize,
			"totalChunks": totalChunks, "contentHash": session.ContentHash, "mtime": fileSvc.Mtime, "ctime": fileSvc.Ctime,
		})
	} else {
		// Send download ready message
		// 发送下载准备消息
		c.ToResponse(code.Success.WithData(
			dto.FileSyncDownloadMessage{
				Path:        fileSvc.Path,
				ContentHash: session.ContentHash,
				Ctime:       fileSvc.Ctime,
				Mtime:       fileSvc.Mtime,
				SessionID:   session.SessionID,
				ChunkSize:   session.ChunkSize,
				TotalChunks: session.TotalChunks,
				Size:        session.Size,
			},
		).WithVault(params.Vault).WithContext(params.Context), FileSyncChunkDownload)
	}

	// Start chunk sending, pass timeout and logger
	// 启动分片发送,传入超时时间和 logger
	safego.Go(h.App.Logger(), func() { h.handleFileChunkDownloadSendChunks(c, session) })
}

// FileSync handles read-only pull file synchronization.
func (h *FileWSHandler) FileSync(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.FileSyncRequest{}

	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.file.FileSync.BindAndValid", msg)
		return
	}
	if params.Direction != syncPull {
		c.ToResponse(code.ErrorInvalidParams.WithDetails("STRICT_SYNC_READ_ONLY").WithContext(params.Context).WithVault(params.Vault), msg.Type)
		return
	}

	if !receiveSyncBatch(h.WSHandler, c, params.Context, "file", FileSyncBatchAck,
		syncBatchScope{vault: params.Vault, lastTime: params.LastTime, direction: params.Direction}, params.BatchIndex, params.TotalBatches,
		&params.Files, &params.DelFiles, &params.MissingFiles) {
		return
	}
	h.doFileSync(c, params)
}

// doFileSync runs the read-only pull file differential sync logic.
func (h *FileWSHandler) doFileSync(c *pkgapp.WebsocketClient, params *dto.FileSyncRequest) {
	ctx := c.Context()

	// Normalize all incoming paths (#451)
	for i := range params.Files {
		params.Files[i].Path, params.Files[i].PathHash = normalizePathAndHash(params.Files[i].Path, params.Files[i].PathHash)
	}
	for i := range params.DelFiles {
		params.DelFiles[i].Path, params.DelFiles[i].PathHash = normalizePathAndHash(params.DelFiles[i].Path, params.DelFiles[i].PathHash)
	}
	for i := range params.MissingFiles {
		params.MissingFiles[i].Path, params.MissingFiles[i].PathHash = normalizePathAndHash(params.MissingFiles[i].Path, params.MissingFiles[i].PathHash)
	}

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "FileSync", "", params.Vault)

	// ListByLastTime resolves the vault without creating it during a pull.
	// 拉取时仅由查询解析仓库，不创建仓库。
	fileService := h.App.GetFileService(c.ClientType(), c.ClientName(), c.ClientVersion())

	// Record sync start time before querying to avoid missing writes that occur during query processing.
	// 查询前记录同步开始时间，防止查询处理期间的写入被遗漏（经典增量同步快照时间戳方案）。
	syncStartTime := synccursor.BeforeRead(c.User.UID)

	list, err := fileService.ListByLastTime(ctx, c.User.UID, params)
	if err != nil {
		h.respondErrorWithMeta(c, code.ErrorFileListFailed, err, "websocket_router.file.FileSync.ListByLastTime", FileReceiveSync, params.Vault, params.Context, "")
		return
	}

	cFiles := make(map[string]dto.FileSyncCheckRequest, len(params.Files))
	for _, file := range params.Files {
		cFiles[file.PathHash] = file
	}

	var messageQueue []dto.WSQueuedMessage
	var needModifyCount int64
	var needSyncMtimeCount int64

	cDelFilesKeys := make(map[string]struct{}, len(params.DelFiles))
	for _, f := range params.DelFiles {
		cDelFilesKeys[f.PathHash] = struct{}{}
	}

	// Handle files missing on client (only for incremental sync)
	// 处理客户端缺失的文件（仅限增量同步）
	if params.LastTime > 0 && len(params.MissingFiles) > 0 {
		for _, missingFile := range params.MissingFiles {
			if _, excluded := cDelFilesKeys[missingFile.PathHash]; excluded {
				continue
			}
			getParams := &dto.FileGetRequest{
				Vault:    params.Vault,
				PathHash: missingFile.PathHash,
			}
			fileSvc, err := fileService.Get(ctx, c.User.UID, getParams)
			if err != nil {
				if errors.Is(err, code.ErrorFileNotFound) || errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				h.respondErrorWithMeta(c, code.ErrorFileGetFailed, err, "FileSync.GetMissing", FileReceiveSync, params.Vault, params.Context, missingFile.Path)
				return
			}

			if fileSvc != nil && fileSvc.Action != "delete" {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  FileSyncUpdate,
					Data: dto.FileSyncModifyMessage{
						Path:             fileSvc.Path,
						PathHash:         fileSvc.PathHash,
						ContentHash:      fileSvc.ContentHash,
						Size:             fileSvc.Size,
						Ctime:            fileSvc.Ctime,
						Mtime:            fileSvc.Mtime,
						UpdatedTimestamp: fileSvc.UpdatedTimestamp,
						Revision:         computeFileDTORevision(h.App, c.User.UID, fileSvc),
					},
				})
				needModifyCount++
				cDelFilesKeys[fileSvc.PathHash] = struct{}{}
			}
		}
	}

	// Iterate over server file list for processing
	// 遍历服务端文件列表进行处理
	for _, file := range list {
		if _, ok := cDelFilesKeys[file.PathHash]; ok {
			continue
		}
		if file.Action == "delete" {
			continue
		}

		if cFile, ok := cFiles[file.PathHash]; ok {
			if file.ContentHash == cFile.ContentHash && file.Mtime == cFile.Mtime {
				continue
			} else if file.ContentHash != cFile.ContentHash {
				if mirrorPull(params.Context) || file.Mtime > cFile.Mtime {
					// 服务端修改时间比客户端新, 通知客户端下载更新文件（使用值类型避免 Protobuf 指针断言失败 #436）
					fileMessage := dto.FileSyncModifyMessage{
						Path:             file.Path,
						PathHash:         file.PathHash,
						ContentHash:      file.ContentHash,
						Size:             file.Size,
						Ctime:            file.Ctime,
						Mtime:            file.Mtime,
						UpdatedTimestamp: file.UpdatedTimestamp,
						Revision:         computeFileDTORevision(h.App, c.User.UID, file),
					}
					messageQueue = append(messageQueue, dto.WSQueuedMessage{
						Context: params.Context,
						Action:  FileSyncUpdate,
						Data:    fileMessage,
					})
					needModifyCount++
				}
			} else {
				messageQueue = append(messageQueue, dto.WSQueuedMessage{
					Context: params.Context,
					Action:  FileSyncMtime,
					Data: dto.FileSyncMtimeMessage{
						Path:             file.Path,
						Ctime:            file.Ctime,
						Mtime:            file.Mtime,
						UpdatedTimestamp: file.UpdatedTimestamp,
						Revision:         computeFileDTORevision(h.App, c.User.UID, file),
					},
				})
				needSyncMtimeCount++
			}
		} else {
			messageQueue = append(messageQueue, dto.WSQueuedMessage{
				Context: params.Context,
				Action:  FileSyncUpdate,
				Data: dto.FileSyncModifyMessage{
					Path:             file.Path,
					PathHash:         file.PathHash,
					ContentHash:      file.ContentHash,
					Size:             file.Size,
					Ctime:            file.Ctime,
					Mtime:            file.Mtime,
					UpdatedTimestamp: file.UpdatedTimestamp,
					Revision:         computeFileDTORevision(h.App, c.User.UID, file),
				},
			})
			needModifyCount++
		}
	}

	h.prepareSyncPages(c, "file", params.Context, params.Vault, messageQueue, nil)

	// Send FileSyncEnd message
	c.ToResponse(code.Success.WithData(
		dto.FileSyncEndMessage{
			LastTime:           syncStartTime,
			NeedModifyCount:    needModifyCount,
			NeedSyncMtimeCount: needSyncMtimeCount,
		},
	).WithVault(params.Vault).WithContext(params.Context), FileSyncEnd)
}

// FileSyncPageAck handles WebSocket messages for client page ACK
// FileSyncPageAck 处理客户端发来的分页下载 ACK 消息
func (h *FileWSHandler) FileSyncPageAck(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	h.receiveSyncPageAck(c, msg, "file", FileSyncEnd, dto.FileSyncEndMessage{})
}

// cleanupSession cleans up discarded upload sessions due to completion or timeout.
// cleanupSession 清理因为完成或超时而废弃的上传会话。
func (h *FileWSHandler) handleFileUploadSessionCleanup(c *pkgapp.WebsocketClient, sessionID string) {
	uidStr := c.UserID()
	binarySession := c.Server.GetSession(uidStr, sessionID)
	if binarySession == nil {
		return
	}
	c.Server.RemoveSession(uidStr, sessionID)

	session := binarySession.(pkgapp.SessionCleaner)
	session.Cleanup()

	h.logInfo(c, "cleanupSession: session cleaned up",
		zap.String("sessionID", sessionID))
}

func (h *FileWSHandler) handleFileUploadSessionTimeout(c *pkgapp.WebsocketClient, sessionID string, timeout time.Duration) context.CancelFunc {
	if timeout <= 0 {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	uidStr := c.UserID()
	server := c.Server

	go func() {
		timer := time.NewTimer(timeout)
		defer timer.Stop()

		select {
		case <-timer.C:
			binarySession := server.GetSession(uidStr, sessionID)
			if binarySession == nil {
				return
			}
			if sess, ok := binarySession.(*FileUploadBinaryChunkSession); ok {
				sess.mu.Lock()
				inProgressOrDone := sess.completing || sess.isCompleted
				sess.mu.Unlock()
				if inProgressOrDone {
					return
				}
			}
			h.logWarn(c, "startSessionTimeout: session timeout, cleaning up",
				zap.String("sessionID", sessionID),
				zap.Duration("timeout", timeout))

			h.handleFileUploadSessionCleanup(c, sessionID)
		case <-ctx.Done():
			return
		}
	}()

	return cancel
}

var uploadSessionLocks = keyedmutex.New()

// handleFileUploadSessionCreate initializes a strict FileCommit upload session and returns it.
func (h *FileWSHandler) handleFileUploadSessionCreate(c *pkgapp.WebsocketClient, vault, path, pathHash, contentHash string, size, ctime, mtime int64, context string, clientOpID string, cmd *dto.NoteModifyOrCreateRequest) (*FileUploadBinaryChunkSession, error) {
	if cmd == nil {
		return nil, code.ErrorInvalidParams.WithDetails("FILE_COMMIT_REQUIRED")
	}
	uidStr := c.UserID()
	// Serialize lookup, cleanup and registration. The chunk stream itself runs unlocked.
	defer uploadSessionLocks.Lock(uidStr + "\x00" + vault + "\x00" + pathHash)()
	// Check if there is an active session for the same (vault, pathHash), reuse it if attributes match and not completing/completed (#395)
	if existingSession := c.Server.GetSessionByVaultAndPathHash(uidStr, vault, pathHash); existingSession != nil {
		if session, ok := existingSession.(*FileUploadBinaryChunkSession); ok {
			session.mu.Lock()
			var sameCommand bool
			if session.commit != nil {
				a, b := *cmd, *session.commit
				a.Context, b.Context = "", ""
				sameCommand = a == b
				ownerClosed := session.owner != nil && session.owner.IsClosed()
				if !session.isCompleted && (!sameCommand || session.completing) {
					if !sameCommand && a.ClientOpID == b.ClientOpID {
						session.mu.Unlock()
						return nil, domain.ErrOperationReused
					}
					if !ownerClosed || session.completing {
						session.mu.Unlock()
						return nil, code.ErrorFileUploadCheckFailed.WithDetails("UPLOAD_IN_PROGRESS")
					}
				}
			}
			canReuse := sameCommand && !session.isCompleted && !session.completing &&
				session.ContentHash == contentHash && session.Vault == vault && session.Size == size
			if canReuse {
				session.owner = c
				session.Context = context
				session.ClientOpID = clientOpID
				sessID := session.ID
				session.mu.Unlock()
				h.App.Logger().Info("FileUploadSessionCreate: reusing existing active session for vault and path hash",
					zap.String("traceId", c.TraceID),
					zap.Int64("uid", c.User.UID),
					zap.String("sessionID", sessID),
					zap.String("vault", vault),
					zap.String("path", path),
				)
				return session, nil
			}
			session.mu.Unlock()
		}
	}

	// Clean up any existing stale sessions for the same (vault, pathHash) only (isolated by vault, #395)
	h.App.Logger().Info("FileUploadSessionCreate: cleaning existing stale sessions for vault and path hash",
		zap.String("traceId", c.TraceID),
		zap.Int64("uid", c.User.UID),
		zap.String("vault", vault),
		zap.String("pathHash", pathHash),
		zap.String("path", path),
	)
	c.Server.CleanSessionsByVaultAndPathHash(uidStr, vault, pathHash)

	sessionID := uuid.New().String()
	h.App.Logger().Info("FileUploadSessionCreate: creating upload session",
		zap.String(logger.FieldTraceID, c.TraceID),
		zap.Int64(logger.FieldUID, c.User.UID),
		zap.String("sessionID", sessionID),
		zap.String("vault", vault),
		zap.String("path", path),
		zap.String("pathHash", pathHash),
		zap.Int64("size", size),
	)

	cfg := h.App.Config()
	tempDir := cfg.App.TempPath
	if tempDir == "" {
		tempDir = "storage/temp"
	}

	// Create temp directory
	if err := os.MkdirAll(tempDir, 0754); err != nil {
		h.logError(c, "websocket_router.file.handleFileUploadSession.MkdirAll", err)
		return nil, err
	}

	var tempPath string
	for i := 0; i < 10; i++ {
		tryFileName := uuid.New().String()
		tryPath := filepath.Join(tempDir, tryFileName)
		if _, err := os.Stat(tryPath); os.IsNotExist(err) {
			tempPath = tryPath
			break
		}
	}

	// Initialize chunk upload session
	session := &FileUploadBinaryChunkSession{
		commit:         cmd,
		owner:          c,
		ID:             sessionID,
		Vault:          vault,
		Path:           path,
		PathHash:       pathHash,
		ContentHash:    contentHash,
		Size:           size,
		Ctime:          ctime,
		Mtime:          mtime,
		ChunkSize:      getChunkSizeFromConfig(cfg),
		SavePath:       tempPath,
		FileHandle:     nil,
		CreatedAt:      time.Now(),
		inflightChunks: make(map[uint32]struct{}),
		uploadedChunks: make(map[uint32]struct{}),
		Context:        context,
		ClientOpID:     clientOpID,
	}
	// Adjust chunk count based on file size
	session.TotalChunks = util.Ceil(session.Size, session.ChunkSize)

	// Configure timeout
	var timeout time.Duration
	if cfg.App.UploadSessionTimeout != "" && cfg.App.UploadSessionTimeout != "0" {
		var err error
		timeout, err = util.ParseDuration(cfg.App.UploadSessionTimeout)
		if err != nil {
			h.logWarn(c, "handleFileUploadSession: invalid upload-session-timeout config, using default 20m",
				zap.String("config", cfg.App.UploadSessionTimeout),
				zap.Error(err))
			timeout = 20 * time.Minute
		}
	} else {
		timeout = 20 * time.Minute
	}

	// Start timeout cleanup task
	session.CancelFunc = h.handleFileUploadSessionTimeout(c, sessionID, timeout)

	// Register to global server
	c.Server.SetSession(uidStr, session.ID, session)

	return session, nil
}

// handleFileChunkDownloadSendChunks executes file chunk sending.
// Runs in independent goroutine, reads file and sends binary chunks via WebSocket.
// handleFileChunkDownloadSendChunks 执行文件分片发送。
// 在独立的 goroutine 中运行,读取文件并通过 WebSocket 发送二进制分片。
func (h *FileWSHandler) handleFileChunkDownloadSendChunks(c *pkgapp.WebsocketClient, session *FileDownloadChunkSession) {
	logger := h.App.Logger()
	if session.Window != nil {
		defer c.CloseDownloadWindow(session.Window)
	}
	// Get timeout from config, default 1 hour
	// 从配置获取超时时间，默认 1 小时
	timeout := 1 * time.Hour
	cfg := h.App.Config()
	if cfg.App.DownloadSessionTimeout != "" && cfg.App.DownloadSessionTimeout != "0" {
		if t, err := util.ParseDuration(cfg.App.DownloadSessionTimeout); err == nil {
			timeout = t
		} else {
			LogWarnWithLogger(logger, c, "sendFileChunks: invalid download-session-timeout config, using default 1h",
				zap.String("config", cfg.App.DownloadSessionTimeout),
				zap.Error(err))
		}
	}

	// Create timeout context, based on WebSocket connection context
	// 创建超时上下文，基于 WebSocket 连接的 context
	ctx, cancel := context.WithTimeout(c.Context(), timeout)
	defer cancel()

	// Open file
	// 打开文件
	file, err := os.Open(session.SavePath)
	if err != nil {
		LogErrorWithLogger(logger, c, "sendFileChunks: failed to open file", err)
		if session.Window != nil {
			c.FailDownloadWindow(session.Window)
			return
		}
		c.ToResponse(code.ErrorFileGetFailed.WithDetails("failed to open file"))
		return
	}
	defer file.Close()
	if session.Window != nil {
		info, statErr := file.Stat()
		if statErr != nil || info.Size() != session.Size {
			c.FailDownloadWindow(session.Window)
			return
		}
		if err := c.ServeDownloadWindow(ctx, session.Window, file, VaultFileMsgType); err != nil && !errors.Is(err, context.Canceled) {
			LogErrorWithLogger(logger, c, "windowed download failed", err)
			c.FailDownloadWindow(session.Window)
		}
		return
	}

	LogInfoWithLogger(logger, c, "sendFileChunks: starting file download",
		zap.String("sessionID", session.SessionID),
		zap.String("path", session.Path),
		zap.Int64("size", session.Size),
		zap.Int64("totalChunks", session.TotalChunks))

	// Loop to send chunks
	// 循环发送分片
	for chunkIndex := int64(0); chunkIndex < session.TotalChunks; chunkIndex++ {
		// Check timeout
		// 检查超时
		select {
		case <-ctx.Done():
			LogWarnWithLogger(logger, c, "sendFileChunks: download timeout",
				zap.String("sessionID", session.SessionID),
				zap.Int64("sentChunks", chunkIndex),
				zap.Int64("totalChunks", session.TotalChunks))
			return
		default:
		}

		// Calculate current chunk size
		// 计算当前分片的大小
		chunkStart := chunkIndex * session.ChunkSize
		chunkEnd := chunkStart + session.ChunkSize
		if chunkEnd > session.Size {
			chunkEnd = session.Size
		}
		currentChunkSize := chunkEnd - chunkStart

		// 读取分片数据
		chunkData := make([]byte, currentChunkSize)
		n, err := file.ReadAt(chunkData, chunkStart)
		if err != nil && err.Error() != "EOF" {
			LogErrorWithLogger(logger, c, "sendFileChunks: failed to read chunk", err)
			c.ToResponse(code.ErrorFileGetFailed.WithDetails("failed to read file chunk"))
			return
		}

		// 构造二进制消息
		// 格式: [36 bytes session_id][4 bytes chunk_index][chunk_data]
		headerSize := 40
		packet := make([]byte, headerSize+n)

		// 1. Session ID (36 bytes)
		copy(packet[0:36], []byte(session.SessionID))

		// 2. Chunk Index (4 bytes, Big Endian)
		binary.BigEndian.PutUint32(packet[36:40], uint32(chunkIndex))

		// 3. Chunk Data
		copy(packet[40:], chunkData[:n])

		// 发送二进制消息
		err = c.SendBinary(VaultFileMsgType, packet)
		if err != nil {
			LogErrorWithLogger(logger, c, "sendFileChunks: failed to send chunk", err)
			return
		}

		// 每发送 100 个分片记录一次日志
		if (chunkIndex+1)%100 == 0 || chunkIndex == session.TotalChunks-1 {
			LogInfoWithLogger(logger, c, "sendFileChunks: progress",
				zap.String("sessionID", session.SessionID),
				zap.Int64("sent", chunkIndex+1),
				zap.Int64("total", session.TotalChunks))
		}
	}

	LogInfoWithLogger(logger, c, "sendFileChunks: download completed",
		zap.String("sessionID", session.SessionID),
		zap.String("path", session.Path),
		zap.Int64("totalChunks", session.TotalChunks))
}

func (h *FileWSHandler) FileRePush(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage) {
	params := &dto.FileGetRequest{}
	valid, errs := c.BindAndValidWithAction(msg.Type, msg.Data, params)
	if !valid {
		h.respondErrorWithData(c, code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()), errs, errs.MapsToString(), "websocket_router.file.FileRePush.BindAndValid", msg)
		return
	}
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	pkgapp.NoteModifyLog(c.TraceID, c.User.UID, "FileRePush", params.Path, params.Vault)

	ctx := c.Context()

	fileSvc, err := h.App.GetFileService(c.ClientType(), c.ClientName(), c.ClientVersion()).Get(ctx, c.User.UID, params)
	if err != nil {
		h.App.Logger().Debug("websocket_router.file.FileRePush.Get: record not found or error, proceeding to send delete",
			zap.String(logger.FieldTraceID, c.TraceID),
			zap.Error(err))
	}

	if fileSvc != nil && fileSvc.Action != "delete" {
		c.ToResponse(code.Success.WithData(
			dto.FileSyncModifyMessage{
				Path:             fileSvc.Path,
				PathHash:         fileSvc.PathHash,
				ContentHash:      fileSvc.ContentHash,
				Size:             fileSvc.Size,
				Ctime:            fileSvc.Ctime,
				Mtime:            fileSvc.Mtime,
				UpdatedTimestamp: fileSvc.UpdatedTimestamp,
				Revision:         computeFileDTORevision(h.App, c.User.UID, fileSvc),
			},
		).WithVault(params.Vault), FileSyncUpdate)
	} else {
		// If file not found, send delete message to client to clean up local unauthorized creation
		// 如果未找到文件，则向客户端发送删除消息，以清理本地未授权的创建
		c.ToResponse(code.Success.WithData(
			dto.FileSyncDeleteMessage{
				Path:     params.Path,
				PathHash: params.PathHash,
			},
		).WithVault(params.Vault), string(FileSyncDelete))
	}
}

// getChunkSizeFromConfig 从注入的配置获取分片大小, 默认为 512KB
func getChunkSizeFromConfig(cfg *app.AppConfig) int64 {
	return util.ParseSize(cfg.App.FileChunkSize, 1024*512)
}
