package api_router

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/routers/websocket_router"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/middleware"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
)

// ShareHandler share API router handler
// ShareHandler 分享 API 路由处理器
type ShareHandler struct {
	*Handler
}

// NewShareHandler creates ShareHandler instance with WebSocket server
// NewShareHandler 创建带 WebSocket 服务的 ShareHandler 实例
func NewShareHandler(app *app.App, wss *pkgapp.WebsocketServer) *ShareHandler {
	return &ShareHandler{
		Handler: NewHandlerWithWSS(app, wss),
	}
}

// Create creates a share
// @Summary Create resource share
// @Description Create a share token for a specific note or attachment, automatically resolve attachment references and authorize
// @Tags Share
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.ShareCreateRequest true "Share Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.ShareCreateResponse} "Success"
// @Router /api/share [post]
// hasScopePerm checks whether the request's scoped REST token holds the required function permission.
// Unscoped requests (e.g., direct unit tests or legacy unrestricted tokens) return true.
func hasShareScopePerm(c *gin.Context, perm string) bool {
	scope := c.GetString("scope")
	if scope == "" {
		return true
	}
	clientType := c.GetHeader("x-client")
	if clientType == "" {
		clientType = c.Query("client")
	}
	if clientType == "" {
		clientType = c.GetString("token_client_type")
	}
	return pkgapp.VerifyPermissions(scope, "rest", clientType, perm)
}

func (h *ShareHandler) Create(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareCreateRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()

	// Sharing non-markdown attachments requires file_w when using a scoped token.
	if !strings.HasSuffix(strings.ToLower(params.Path), ".md") && !hasShareScopePerm(c, "file_w") {
		response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Permission denied: file_w required to share attachment"))
		return
	}

	// Call service layer to generate Token (automatically identify type and resolve associated resources)
	// 调用服务层生成 Token (自动识别类型及解析关联资源)
	shareRes, err := h.App.ShareService.ShareGenerate(ctx, uid, params.Vault, params.Path, params.PathHash, params.Password, params.ExpireAt)
	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	shareRes.BaseUrl = h.getShareBaseUrl(c)
	response.ToResponse(code.Success.WithData(shareRes))
	h.WSS.BroadcastToUser(uid, code.Success.WithVault(params.Vault), websocket_router.ShareSyncRefresh)
}

// @Summary Get shared note details
// @Description Get specific note content (restricted read-only access) via share token
// @Tags Share
// @Security ShareAuthToken
// @Param Share-Token header string true "Auth Token"
// @Produce json
// @Param params query dto.ShareResourceRequest true "Get Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.NoteDTO} "Success"
// @Router /api/share/note [get]
func (h *ShareHandler) NoteGet(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareResourceRequest{}

	// Parameter binding and validation
	// 参数绑定和验证
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get authorization Token
	// 获取授权 Token
	token, _ := c.Get("share_token")
	shareToken, _ := token.(string)
	if shareToken == "" {
		response.ToResponse(code.ErrorInvalidAuthToken)
		return
	}

	ctx := c.Request.Context()
	if ctx.Value("share_entity") == nil {
		if entity := pkgapp.GetShareEntity(c); entity != nil {
			ctx = context.WithValue(ctx, "share_entity", entity)
		}
	}
	noteDTO, err := h.App.ShareService.GetSharedNote(ctx, shareToken, params.ID, params.Password)
	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			h.logError(ctx, "ShareHandler.NoteGet", err)
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	response.ToResponse(code.Success.WithData(noteDTO))
}

// GetSharedContent retrieves shared file content
// @Summary Get shared attachment content
// @Description Get raw binary data of a specific attachment via share token
// @Tags Share
// @Security ShareAuthToken
// @Param Share-Token header string true "Auth Token"
// @Produce octet-stream
// @Param params query dto.ShareResourceRequest true "Get Parameters"
// @Success 200 {file} binary "Success"
// @Router /api/share/file [get]
func (h *ShareHandler) FileGet(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareResourceRequest{}

	// Parameter binding and validation
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	// Get authorization Token
	token, _ := c.Get("share_token")
	shareToken, _ := token.(string)
	if shareToken == "" {
		response.ToResponse(code.ErrorInvalidAuthToken)
		return
	}

	ctx := c.Request.Context()
	if ctx.Value("share_entity") == nil {
		if entity := pkgapp.GetShareEntity(c); entity != nil {
			ctx = context.WithValue(ctx, "share_entity", entity)
		}
	}
	savePath, contentType, mtime, etag, fileName, err := h.App.ShareService.GetSharedFileInfo(ctx, shareToken, params.ID, params.Password)

	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			h.logError(ctx, "ShareHandler.FileGet", err)
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	// Open file for zero-copy serving
	file, err := os.Open(savePath)
	if err != nil {
		h.logError(ctx, "ShareHandler.FileGet.Open", err)
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	defer file.Close()

	// Set secure response headers (nosniff, private cache, CSP sandbox & attachment for scriptable MIME)
	setSecureFileResponseHeaders(c, contentType, fileName, etag)

	http.ServeContent(c.Writer, c.Request, fileName, time.UnixMilli(mtime), file)
}

// Query queries a share by path
// @Summary Query share by path
// @Description Get share token and info by vault and path
// @Tags Share
// @Security UserAuthToken
// @Param params query dto.ShareQueryRequest true "Query Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.ShareCreateResponse} "Success"
// @Router /api/share [get]
func (h *ShareHandler) Query(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareQueryRequest{}

	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()

	share, err := h.App.ShareService.GetShareByPath(ctx, uid, params.Vault, params.PathHash)
	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	// Determine main ID and type for response
	var mainID int64
	var mainType string
	if ids, ok := share.Resources["note"]; ok && len(ids) > 0 {
		mainID, _ = strconv.ParseInt(ids[0], 10, 64)
		mainType = "note"
	} else if ids, ok := share.Resources["file"]; ok && len(ids) > 0 {
		mainID, _ = strconv.ParseInt(ids[0], 10, 64)
		mainType = "file"
	}

	if mainType == "file" && !hasShareScopePerm(c, "file_r") {
		response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Permission denied: file_r required to query attachment share"))
		return
	}

	// Generate Token again with share's authoritative ExpiresAt (#434)
	var token string
	if tmWithExpiry, ok := h.App.TokenManager.(pkgapp.TokenManagerWithExpiry); ok {
		token, err = tmWithExpiry.ShareGenerateWithExpiry(share.ID, uid, share.Resources, share.ExpiresAt)
	} else {
		token, err = h.App.TokenManager.ShareGenerate(share.ID, uid, share.Resources)
	}
	if err != nil {
		response.ToResponse(code.Failed.WithDetails(err.Error()))
		return
	}

	response.ToResponse(code.Success.WithData(&dto.ShareCreateResponse{
		ID:         mainID,
		Type:       mainType,
		Token:      token,
		ExpiresAt:  share.ExpiresAt,
		ShortLink:  share.ShortLink,
		IsPassword: share.Password != "",
		BaseUrl:    h.getShareBaseUrl(c),
	}))
}

// Cancel cancels a share by ID or path
// @Summary Cancel share
// @Description Cancel a share by ID or path parameters
// @Tags Share
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.ShareCancelRequest true "Cancel Parameters"
// @Success 200 {object} pkgapp.Res "Success"
// @Router /api/share [delete]
func (h *ShareHandler) Cancel(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareCancelRequest{}

	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()
	allowedVaults := c.GetString("vaults")
	if allowedVaults != "" && ctx.Value("vaults") == nil {
		ctx = context.WithValue(ctx, "vaults", allowedVaults)
	}

	if allowedVaults != "" {
		if params.Vault != "" && !util.VerifyVaultAccess(allowedVaults, params.Vault) {
			response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted: " + params.Vault))
			return
		}
		if params.ID > 0 {
			vaultName, ok := h.resolveShareVaultName(ctx, uid, params.ID)
			if !ok || !util.VerifyVaultAccess(allowedVaults, vaultName) {
				response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted"))
				return
			}
		}
	}

	var err error
	if params.ID > 0 {
		err = h.App.ShareService.StopShare(ctx, uid, params.ID)
	} else if params.Vault != "" && params.PathHash != "" {
		err = h.App.ShareService.StopShareByPath(ctx, uid, params.Vault, params.PathHash)
	} else {
		response.ToResponse(code.ErrorInvalidParams.WithDetails("Either ID or Vault + PathHash must be provided"))
		return
	}

	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	response.ToResponse(code.Success)
	h.WSS.BroadcastToUser(uid, code.Success.WithVault(params.Vault), websocket_router.ShareSyncRefresh)
}

// UpdatePassword updates share password and expiration time
// @Summary Update share password
// @Description Set or update password and expiration time for a share record
// @Tags Share
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.SharePasswordUpdateRequest true "Update Parameters"
// @Success 200 {object} pkgapp.Res "Success"
// @Router /api/share/password [post]
func (h *ShareHandler) UpdatePassword(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.SharePasswordUpdateRequest{}

	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()

	err := h.App.ShareService.UpdateSharePassword(ctx, uid, params.Vault, params.Path, params.PathHash, params.Password, params.ExpireAt)
	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	response.ToResponse(code.Success)
}

// CreateShortLink creates a short link for an existing share
// @Summary Create short link for share
// @Description Call sink.cool API to generate a short link for a given share record
// @Tags Share
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.ShareShortLinkCreateRequest true "Short Link Parameters"
// @Success 200 {object} pkgapp.Res{data=string} "Success"
// @Router /api/share/short_link [post]
func (h *ShareHandler) CreateShortLink(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareShortLinkCreateRequest{}

	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()

	// Only compute baseURL when client did not provide the full share URL
	baseURL := ""
	if params.URL == "" {
		baseURL = h.getShareBaseUrl(c)
	}

	shortURL, err := h.App.ShareService.CreateShortLink(ctx, uid, params.Vault, params.Path, params.PathHash, baseURL, params.URL, params.IsForce)
	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	response.ToResponse(code.Success.WithData(shortURL))
}

// List lists all shares of a user
// @Summary List shares
// @Description Get all active and inactive shares of the user, supports sorting and pagination
// @Tags Share
// @Security UserAuthToken
// @Param sort_by query string false "Sort field: created_at, updated_at, expires_at (default: created_at)"
// @Param sort_order query string false "Sort direction: asc or desc (default: desc)"
// @Param page query int false "Page number"
// @Param pageSize query int false "Page size"
// @Produce json
// @Success 200 {object} pkgapp.Res{data=pkgapp.ListRes{list=[]dto.ShareListItem}} "Success"
// @Router /api/shares [get]
func (h *ShareHandler) List(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.ShareListRequest{}

	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()
	allowedVaults := c.GetString("vaults")
	if allowedVaults != "" && ctx.Value("vaults") == nil {
		ctx = context.WithValue(ctx, "vaults", allowedVaults)
	}
	pager := pkgapp.NewPager(c)

	items, count, err := h.App.ShareService.ListShares(ctx, uid, params.SortBy, params.SortOrder, pager)
	if err != nil {
		response.ToResponse(code.Failed.WithDetails(err.Error()))
		return
	}

	if allowedVaults != "" {
		filtered := make([]*dto.ShareListItem, 0, len(items))
		for _, item := range items {
			vaultName := item.VaultName
			if vaultName == "" {
				if resolved, ok := h.resolveShareVaultName(ctx, uid, item.ID); ok {
					vaultName = resolved
					item.VaultName = resolved
				}
			}
			if vaultName != "" && util.VerifyVaultAccess(allowedVaults, vaultName) {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) != len(items) {
			count = len(filtered)
		}
		items = filtered
	}

	if !hasShareScopePerm(c, "file_r") {
		filtered := make([]*dto.ShareListItem, 0, len(items))
		for _, item := range items {
			if len(item.Resources["note"]) == 0 && len(item.Resources["file"]) > 0 {
				continue
			}
			filtered = append(filtered, item)
		}
		if len(filtered) != len(items) {
			count = len(filtered)
		}
		items = filtered
	}

	baseUrl := h.getShareBaseUrl(c)
	for i := range items {
		items[i].BaseUrl = baseUrl
	}

	response.ToResponseList(code.Success, items, count)
}

// NoteSharePaths returns active shared note paths for a vault
// NoteSharePaths 返回指定 vault 下有效分享的笔记路径列表，供前端懒加载分享图标
// @Summary Get active shared note paths
// @Tags Share
// @Security UserAuthToken
// @Param vault query string true "Vault name"
// @Success 200 {object} pkgapp.Res{data=[]string} "Success"
// @Router /api/notes/share-paths [get]
func (h *ShareHandler) NoteSharePaths(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	vault := c.Query("vault")
	if vault == "" {
		response.ToResponse(code.ErrorInvalidParams)
		return
	}

	uid := pkgapp.GetUID(c)
	ctx := c.Request.Context()

	paths, err := h.App.ShareService.GetActiveNotePathsByVault(ctx, uid, vault)
	if err != nil {
		if cObj, ok := err.(*code.Code); ok {
			response.ToResponse(cObj)
		} else {
			response.ToResponse(code.Failed.WithDetails(err.Error()))
		}
		return
	}

	response.ToResponse(code.Success.WithData(paths))
}

// logError records error log, including Trace ID
// logError 记录错误日志，包含 Trace ID
func (h *ShareHandler) logError(ctx context.Context, method string, err error) {
	traceID := middleware.GetTraceID(ctx)
	h.App.Logger().Error(method,
		zap.Error(err),
		zap.String("traceId", traceID),
	)
}
// resolveShareVaultName resolves the vault name owning the given share record ID.
// Returns ("", false) when the share, underlying resource, or vault cannot be resolved (fail closed).
func (h *ShareHandler) resolveShareVaultName(ctx context.Context, uid, shareID int64) (string, bool) {
	if h.App == nil || h.App.Repositories == nil || h.App.ShareRepo == nil {
		return "", false
	}
	share, err := h.App.ShareRepo.GetByID(ctx, uid, shareID)
	if err != nil || share == nil {
		return "", false
	}
	var vaultID int64
	switch share.ResType {
	case "note":
		if h.App.NoteRepo == nil {
			return "", false
		}
		note, err := h.App.NoteRepo.GetByID(ctx, share.ResID, uid)
		if err != nil || note == nil {
			return "", false
		}
		vaultID = note.VaultID
	case "file":
		if h.App.FileRepo == nil {
			return "", false
		}
		file, err := h.App.FileRepo.GetByID(ctx, share.ResID, uid)
		if err != nil || file == nil {
			return "", false
		}
		vaultID = file.VaultID
	default:
		return "", false
	}
	if vaultID <= 0 {
		return "", false
	}
	if h.App.VaultRepo != nil {
		v, err := h.App.VaultRepo.GetByID(ctx, vaultID, uid)
		if err == nil && v != nil && v.Name != "" {
			return v.Name, true
		}
	}
	if h.App.Services != nil && h.App.VaultService != nil {
		v, err := h.App.VaultService.Get(ctx, uid, vaultID)
		if err == nil && v != nil && v.Name != "" {
			return v.Name, true
		}
	}
	return "", false
}

func (h *ShareHandler) getShareBaseUrl(c *gin.Context) string {
	cfg := h.App.Config().Server
	// Priority 1: ShareBaseUrl (works in both single-port and multi-port deployments)
	if base := strings.TrimRight(strings.TrimSpace(cfg.ShareBaseUrl), "/"); base != "" {
		return base
	}

	// Priority 2: ExtApiUrl
	if base := strings.TrimRight(strings.TrimSpace(cfg.ExtApiUrl), "/"); base != "" {
		return base
	}

	// Priority 3: Dynamic construction from request origin
	scheme := "http"
	if strings.EqualFold(c.Request.URL.Scheme, "https") || c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}

	return fmt.Sprintf("%s://%s", scheme, c.Request.Host)
}
