package api_router

import (
	"context"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/middleware"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	apperrors "github.com/haierkeys/fast-note-sync-service/pkg/errors"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
)

// FileHandler file API router handler
// FileHandler 文件 API 路由处理器
type FileHandler struct {
	*Handler
}

// NewFileHandler creates FileHandler instance
// NewFileHandler 创建 FileHandler 实例
func NewFileHandler(a *app.App, wss *pkgapp.WebsocketServer) *FileHandler {
	return &FileHandler{
		Handler: NewHandlerWithWSS(a, wss),
	}
}

// List retrieves file list
// @Summary Get file list
// @Description Get attachment list for current user with pagination, search, filter, and sort support
// @Tags File
// @Security UserAuthToken
// @Produce json
// @Param params query dto.FileListRequest true "Query Parameters"
// @Param pagination query pkgapp.PaginationRequest true "Pagination Parameters"
// @Success 200 {object} pkgapp.Res{data=pkgapp.ListRes{list=[]dto.FileDTO}} "Success"
// @Router /api/files [get]
func (h *FileHandler) List(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileListRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		h.App.Logger().Error("FileHandler.List.BindAndValid errs", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	// 获取用户 ID
	uid := pkgapp.GetUID(c)
	if c.Query("mirror") == "1" && uid != 0 {
		bucketMask, filterBuckets, bucketErr := parseMirrorBuckets(c.Query("buckets"))
		if bucketErr != nil {
			response.ToResponse(code.ErrorInvalidParams.WithDetails("invalid buckets parameter"))
			return
		}
		rows, err := h.App.GetFileService(h.getClientInfo(c)).ListByLastTime(c.Request.Context(), uid, &dto.FileSyncRequest{Vault: params.Vault})
		if err != nil {
			apperrors.ErrorResponse(c, err)
			return
		}
		items := make([]gin.H, 0, len(rows))
		for _, row := range rows {
			if row.Action != "delete" && (!filterBuckets || (bucketMask&(1<<uint(mirrorPathBucket(row.Path)))) != 0) {
				items = append(items, gin.H{"path": row.Path, "revision": row.UpdatedTimestamp, "contentHash": row.ContentHash, "size": row.Size})
			}
		}
		c.Header("Cache-Control", "no-store")
		response.ToResponse(code.Success.WithData(gin.H{"mirror": 1, "vault": params.Vault, "kind": "file", "items": items}))
		return
	}

	if uid == 0 {
		h.App.Logger().Error("FileHandler.List err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Get request context
	// 获取请求上下文
	ctx := c.Request.Context()

	pager := pkgapp.NewPager(c)
	fileSvc := h.App.GetFileService(h.getClientInfo(c))
	files, count, err := fileSvc.List(ctx, uid, params, pager)
	if err != nil {
		h.logError(ctx, "FileHandler.List", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponseList(code.Success, files, count)
}

// GetInfo retrieves raw content of file or note
// @Summary Get attachment content
// @Description Get raw binary data of an attachment by path, supports strong cache control
// @Tags File
// @Security UserAuthToken
// @Produce octet-stream
// @Param params query dto.FileGetRequest true "Get Parameters"
// @Success 200 {file} binary "Success"
// @Router /api/file [get]
func (h *FileHandler) GetInfo(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileGetRequest{}

	// Parameter binding and validation
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		h.App.Logger().Error("FileHandler.GetContent.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.GetContent err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Calculate PathHash
	if params.PathHash == "" {
		params.PathHash = util.EncodeHash32(params.Path)
	}

	// Get request context
	ctx := c.Request.Context()

	fileSvc := h.App.GetFileService(h.getClientInfo(c))
	savePath, contentType, mtime, etag, fileName, err := fileSvc.GetContentInfo(ctx, uid, params)
	if err != nil {
		h.logError(ctx, "FileHandler.GetContent", err)
		response.ToResponse(code.Failed.WithDetails(err.Error()))
		return
	}

	// Open file for zero-copy serving
	file, err := os.Open(savePath)
	if err != nil {
		h.logError(ctx, "FileHandler.GetContent.Open", err)
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	defer file.Close()

	// Set secure response headers
	setSecureFileResponseHeaders(c, contentType, fileName, etag)

	http.ServeContent(c.Writer, c.Request, fileName, time.UnixMilli(mtime), file)
}

// isScriptableMIME reports whether the media type can execute scripts when rendered inline in a browser.
func isScriptableMIME(contentType, fileName string) bool {
	mediaType := ""
	if contentType != "" {
		if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
			mediaType = strings.ToLower(strings.TrimSpace(parsed))
		} else {
			mediaType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
		}
	}
	if mediaType == "" && fileName != "" {
		if extType := mime.TypeByExtension(strings.ToLower(filepath.Ext(fileName))); extType != "" {
			if parsed, _, err := mime.ParseMediaType(extType); err == nil {
				mediaType = strings.ToLower(strings.TrimSpace(parsed))
			}
		}
	}
	switch mediaType {
	case "text/html",
		"application/xhtml+xml",
		"image/svg+xml",
		"application/javascript",
		"text/javascript",
		"application/x-javascript",
		"text/xml",
		"application/xml":
		return true
	default:
		return false
	}
}

// setSecureFileResponseHeaders configures private caching, nosniff, and sandbox/attachment headers for scriptable MIME types.
func setSecureFileResponseHeaders(c *gin.Context, contentType, fileName, etag string) {
	if contentType != "" {
		c.Header("Content-Type", contentType)
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, no-cache")
	if etag != "" {
		c.Header("ETag", etag)
	}
	if isScriptableMIME(contentType, fileName) {
		c.Header("Content-Security-Policy", "sandbox")
		baseName := filepath.Base(fileName)
		if baseName == "" || baseName == "." || baseName == "/" {
			c.Header("Content-Disposition", "attachment")
		} else {
			disposition := mime.FormatMediaType("attachment", map[string]string{"filename": baseName})
			if disposition == "" {
				disposition = "attachment"
			}
			c.Header("Content-Disposition", disposition)
		}
	}
}

type hash32StreamWriter struct {
	hash int32
}

func (w *hash32StreamWriter) Write(p []byte) (int, error) {
	h := w.hash
	for _, b := range p {
		h = (h << 5) - h + int32(b)
	}
	w.hash = h
	return len(p), nil
}

// hashTempFile computes the exact same 32-bit content hash as util.EncodeHash32Bytes
// using streaming io.Copy/io.CopyN (constant memory, no OOM on large attachments).
func hashTempFile(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()

	var hw hash32StreamWriter
	if size <= util.FileHashThreshold {
		if _, err := io.Copy(&hw, f); err != nil {
			return "", err
		}
	} else {
		for _, start := range util.FileHashSampleOffsets(size) {
			if _, err := f.Seek(start, io.SeekStart); err != nil {
				return "", err
			}
			if _, err := io.CopyN(&hw, f, util.FileHashSliceSize); err != nil {
				return "", err
			}
		}
	}
	return strconv.Itoa(int(hw.hash)), nil
}

// GetSharedContent retrieves shared file content
// @Summary Get shared attachment content
// @Description Get raw binary data of a specific attachment via share token
// @Tags File
// @Produce octet-stream
// @Success 200 {file} binary "Success"
// @Router /api/share/file [get]

// Delete deletes a file
// @Summary Delete attachment
// @Description Permanently delete a specific attachment record and its physical file
// @Tags File
// @Security UserAuthToken
// @Produce json
// @Param params query dto.FileDeleteRequest true "Delete Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.FileDTO} "Success"
// @Router /api/file [delete]
func (h *FileHandler) Delete(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileDeleteRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)

	if !valid {
		h.App.Logger().Error("FileHandler.Delete.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	// 获取用户 ID
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.Delete err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Calculate PathHash
	// 计算 PathHash
	if params.PathHash == "" {
		params.PathHash = util.EncodeHash32(params.Path)
	}

	// Get request context
	// 获取请求上下文
	ctx := c.Request.Context()

	fileSvc := h.App.GetFileService(h.getClientInfo(c))
	if revision, ok := c.GetQuery("mirrorRevision"); ok {
		current, getErr := h.App.GetFileService(h.getClientInfo(c)).Get(c.Request.Context(), uid, &dto.FileGetRequest{Vault: params.Vault, Path: params.Path, PathHash: params.PathHash})
		if getErr != nil || current == nil || current.Path != params.Path || current.Action == "delete" || strconv.FormatInt(current.UpdatedTimestamp, 10) != revision {
			response.ToResponse(code.ErrorInvalidParams.WithDetails("mirror target changed"))
			return
		}
		params.MirrorTarget = current
	}
	// Execute deletion
	// 执行删除
	file, err := fileSvc.Delete(ctx, uid, params)
	if err != nil {
		h.logError(ctx, "FileHandler.Delete", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponse(code.Success.WithData(file))

	h.WSS.BroadcastToUser(uid, code.Success.WithData(
		dto.FileSyncDeleteMessage{
			Path:     file.Path,
			PathHash: file.PathHash,
			Ctime:    file.Ctime,
			Mtime:    file.Mtime,
			Size:     file.Size,
		},
	).WithVault(params.Vault), "FileSyncDelete")
}

// Get retrieves file metadata
// @Summary Get attachment info
// @Description Get attachment metadata (FileDTO) by path
// @Tags File
// @Security UserAuthToken
// @Produce json
// @Param params query dto.FileGetRequest true "Get Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.FileDTO} "Success"
// @Router /api/file/info [get]
func (h *FileHandler) Get(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileGetRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		h.App.Logger().Error("FileHandler.Get.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	// 获取用户 ID
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.Get err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Calculate PathHash
	// 计算 PathHash
	if params.PathHash == "" {
		params.PathHash = util.EncodeHash32(params.Path)
	}

	// Get request context
	// 获取请求上下文
	ctx := c.Request.Context()

	fileSvc := h.App.GetFileService(h.getClientInfo(c))
	file, err := fileSvc.Get(ctx, uid, params)
	if err != nil {
		h.logError(ctx, "FileHandler.Get", err)
		response.ToResponse(code.Failed.WithDetails(err.Error()))
		return
	}

	if file == nil {
		response.ToResponse(code.ErrorNoteNotFound)
		return
	}

	response.ToResponse(code.Success.WithData(file))
}

// Restore restores a file from trash
// @Summary Restore attachment
// @Description Restore deleted attachment from trash
// @Tags File
// @Security UserAuthToken
// @Produce json
// @Param params body dto.FileRestoreRequest true "Restore Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.FileDTO} "Success"
// @Router /api/file/restore [put]
func (h *FileHandler) Restore(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileRestoreRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		h.App.Logger().Error("FileHandler.Restore.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	// 获取用户 ID
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.Restore err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Calculate PathHash
	// 计算 PathHash
	if params.PathHash == "" {
		params.PathHash = util.EncodeHash32(params.Path)
	}

	// Get request context
	// 获取请求上下文
	ctx := c.Request.Context()

	fileSvc := h.App.GetFileService(h.getClientInfo(c))

	// Execute restore
	// 执行恢复
	file, err := fileSvc.Restore(ctx, uid, params)
	if err != nil {
		h.logError(ctx, "FileHandler.Restore.FileRestore", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponse(code.Success.WithData(file))
	h.WSS.BroadcastToUser(uid, code.Success.WithData(file).WithVault(params.Vault), "FileSyncUpdate")
}

// logError records error log, including Trace ID
// logError 记录错误日志，包含 Trace ID
func (h *FileHandler) logError(ctx context.Context, method string, err error) {
	traceID := middleware.GetTraceID(ctx)
	h.App.Logger().Error(method,
		zap.Error(err),
		zap.String("traceId", traceID),
	)
}

// RecycleClear clears files from recycle bin
// @Summary Clear recycle bin
// @Description Permanently clear selected files from recycle bin
// @Tags File
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.FileRecycleClearRequest true "Clear Parameters"
// @Success 200 {object} pkgapp.Res "Success"
// @Router /api/file/recycle-clear [delete]
func (h *FileHandler) RecycleClear(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileRecycleClearRequest{}

	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		h.App.Logger().Error("FileHandler.RecycleClear.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.RecycleClear err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	ctx := c.Request.Context()
	fileSvc := h.App.GetFileService(h.getClientInfo(c))
	if err := fileSvc.RecycleClear(ctx, uid, params); err != nil {
		h.logError(ctx, "FileHandler.RecycleClear", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponse(code.Success)
}

// Rename renames a file
// @Summary Rename attachment
// @Description Rename an attachment to a new path
// @Tags File
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.FileRenameRequest true "Rename Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.FileDTO} "Success"
// @Router /api/file/rename [post]
func (h *FileHandler) Rename(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.FileRenameRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		h.App.Logger().Error("FileHandler.Rename.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	// 获取用户 ID
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.Rename err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Validate paths
	if !util.ValidatePath(params.Path) || !util.ValidatePath(params.OldPath) {
		response.ToResponse(code.ErrorInvalidPath)
		return
	}

	// Calculate PathHash
	if params.PathHash == "" {
		params.PathHash = util.EncodeHash32(params.Path)
	}
	if params.OldPathHash == "" {
		params.OldPathHash = util.EncodeHash32(params.OldPath)
	}

	// Get request context
	// 获取请求上下文
	ctx := c.Request.Context()

	fileSvc := h.App.GetFileService(h.getClientInfo(c))

	oldFile, newFile, err := fileSvc.Rename(ctx, uid, params)
	if err != nil {
		h.logError(ctx, "FileHandler.Rename", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponse(code.Success.WithData(newFile))

	// Broadcast WebSocket event: FileSyncRename
	// 广播 WebSocket 事件: 文件同步重命名
	h.WSS.BroadcastToUser(uid, code.Success.WithData(dto.FileSyncRenameMessage{
		Path:             newFile.Path,
		PathHash:         newFile.PathHash,
		ContentHash:      newFile.ContentHash,
		Ctime:            newFile.Ctime,
		Mtime:            newFile.Mtime,
		Size:             newFile.Size,
		UpdatedTimestamp: newFile.UpdatedTimestamp,
		OldPath:          oldFile.Path,
		OldPathHash:      oldFile.PathHash,
	}).WithVault(params.Vault), "FileSyncRename")
}

// Upload uploads a file
// @Summary Upload attachment
// @Description Upload a file as an attachment
// @Tags File
// @Security UserAuthToken
// @Accept multipart/form-data
// @Produce json
// @Param vault formData string true "Vault name"
// @Param path formData string true "File path"
// @Param ctime formData int64 false "Creation timestamp"
// @Param mtime formData int64 false "Modification timestamp"
// @Param file formData file true "File to upload"
// @Success 200 {object} pkgapp.Res{data=dto.FileDTO} "Success"
// @Router /api/file [post]
func (h *FileHandler) Upload(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	input := &dto.FileUploadRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, input)
	if !valid {
		h.App.Logger().Error("FileHandler.Upload.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get UID
	// 获取用户 ID
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		h.App.Logger().Error("FileHandler.Upload err uid=0")
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}

	// Validate path
	// 校验路径合法性，防止路径遍历
	if !util.ValidatePath(input.Path) {
		response.ToResponse(code.ErrorInvalidPath)
		return
	}

	// Calculate PathHash
	if input.PathHash == "" {
		input.PathHash = util.EncodeHash32(input.Path)
	}

	// Get file from form
	file, err := c.FormFile("file")
	if err != nil {
		response.ToResponse(code.ErrorInvalidParams.WithDetails("file is required"))
		return
	}

	// Default timestamps if not provided
	ctime := input.Ctime
	mtime := input.Mtime
	if ctime == 0 {
		ctime = time.Now().UnixMilli()
	}
	if mtime == 0 {
		mtime = time.Now().UnixMilli()
	}

	// Create temp path
	tempDir := h.App.Config().App.TempPath
	if tempDir == "" {
		tempDir = "storage/temp"
	}
	_ = os.MkdirAll(tempDir, 0755)
	tempPath := filepath.Join(tempDir, uuid.New().String())

	// Save uploaded file to temp path
	if err := c.SaveUploadedFile(file, tempPath); err != nil {
		h.logError(c.Request.Context(), "FileHandler.Upload.SaveUploadedFile", err)
		response.ToResponse(code.Failed.WithDetails("failed to save temp file"))
		return
	}
	defer os.Remove(tempPath) // Clean up temp file

	// Compute content hash via streaming io.Copy/io.CopyN to avoid OOM on large files
	// 流式计算内容哈希，避免大附件一次性读入内存导致 OOM
	contentHash, err := hashTempFile(tempPath)
	if err != nil {
		h.logError(c.Request.Context(), "FileHandler.Upload.HashFile", err)
		response.ToResponse(code.Failed.WithDetails("failed to read temp file"))
		return
	}

	// Map to internal Service DTO
	params := &dto.FileUpdateRequest{
		Vault:       input.Vault,
		Path:        input.Path,
		PathHash:    input.PathHash,
		ContentHash: contentHash,
		SavePath:    tempPath,
		Size:        file.Size,
		Ctime:       ctime,
		Mtime:       mtime,
	}

	ctx := c.Request.Context()
	fileSvc := h.App.GetFileService(h.getClientInfo(c))
	_, fileDTO, err := fileSvc.UpdateOrCreate(ctx, uid, params, false)
	if err != nil {
		h.logError(ctx, "FileHandler.Upload.UpdateOrCreate", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponse(code.Success.WithData(fileDTO))

	// Broadcast WebSocket event: FileSyncUpdate
	// 广播 WebSocket 事件: 文件同步更新
	h.WSS.BroadcastToUser(uid, code.Success.WithData(
		dto.FileSyncModifyMessage{
			Path:             fileDTO.Path,
			PathHash:         fileDTO.PathHash,
			ContentHash:      fileDTO.ContentHash,
			Size:             fileDTO.Size,
			Ctime:            fileDTO.Ctime,
			Mtime:            fileDTO.Mtime,
			UpdatedTimestamp: fileDTO.UpdatedTimestamp,
		},
	).WithVault(input.Vault), "FileSyncUpdate")
}
