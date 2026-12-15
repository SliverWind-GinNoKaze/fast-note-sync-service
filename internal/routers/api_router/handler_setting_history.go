package api_router

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/middleware"
	"github.com/haierkeys/fast-note-sync-service/internal/routers/websocket_router"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	apperrors "github.com/haierkeys/fast-note-sync-service/pkg/errors"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
)

// SettingHistoryHandler setting history API router handler
// SettingHistoryHandler 配置历史 API 路由处理器
type SettingHistoryHandler struct {
	*Handler
}

// NewSettingHistoryHandler creates SettingHistoryHandler instance
// NewSettingHistoryHandler 创建 SettingHistoryHandler 实例
func NewSettingHistoryHandler(a *app.App, wss *pkgapp.WebsocketServer) *SettingHistoryHandler {
	return &SettingHistoryHandler{Handler: NewHandlerWithWSS(a, wss)}
}

type SettingHistoryGetRequestParams struct {
	ID int64 `form:"id" binding:"required"`
}

// Get retrieves specific setting history details
// @Summary Get setting history details
// @Tags Setting History
// @Security UserAuthToken
// @Produce json
// @Param id query int64 true "History Record ID"
// @Success 200 {object} pkgapp.Res{data=dto.SettingHistoryDTO} "Success"
// @Router /api/setting/history [get]
func (h *SettingHistoryHandler) Get(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &SettingHistoryGetRequestParams{}
	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		h.App.Logger().Error("SettingHistoryHandler.Get.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}
	ctx := c.Request.Context()
	history, err := h.App.SettingHistoryService.Get(ctx, uid, params.ID)
	if err != nil {
		h.logError(ctx, "SettingHistoryHandler.Get", err)
		apperrors.ErrorResponse(c, err)
		return
	}
	if allowedVaults := c.GetString("vaults"); allowedVaults != "" {
		if history == nil || h.App.VaultService == nil {
			response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted"))
			return
		}
		vault, vErr := h.App.VaultService.Get(ctx, uid, history.VaultID)
		if vErr != nil || vault == nil || !util.VerifyVaultAccess(allowedVaults, vault.Name) {
			response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted"))
			return
		}
	}
	response.ToResponse(code.Success.WithData(history))
}

// List retrieves setting history list
// @Summary Get setting history list
// @Tags Setting History
// @Security UserAuthToken
// @Produce json
// @Param params query dto.SettingHistoryListRequest true "Query Parameters"
// @Param pagination query pkgapp.PaginationRequest true "Pagination Parameters"
// @Success 200 {object} pkgapp.Res{data=pkgapp.ListRes{list=[]dto.SettingHistoryNoContentDTO}} "Success"
// @Router /api/setting/histories [get]
func (h *SettingHistoryHandler) List(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.SettingHistoryListRequest{}
	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		h.App.Logger().Error("SettingHistoryHandler.List.BindAndValid errs", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}
	ctx := c.Request.Context()
	if params.PathHash == "" {
		params.PathHash = util.EncodeHash32(params.Path)
	}
	pager := pkgapp.NewPager(c)
	list, count, err := h.App.SettingHistoryService.List(ctx, uid, params, pager)
	if err != nil {
		h.logError(ctx, "SettingHistoryHandler.List", err)
		apperrors.ErrorResponse(c, err)
		return
	}
	response.ToResponseList(code.Success, list, int(count))
}

// Restore restores setting content from history
// @Summary Restore setting from history
// @Tags Setting History
// @Security UserAuthToken
// @Accept json
// @Produce json
// @Param params body dto.SettingHistoryRestoreRequest true "Restore Parameters"
// @Success 200 {object} pkgapp.Res{data=dto.SettingDTO} "Success"
// @Router /api/setting/history/restore [put]
func (h *SettingHistoryHandler) Restore(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	params := &dto.SettingHistoryRestoreRequest{}
	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		h.App.Logger().Error("SettingHistoryHandler.Restore.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		response.ToResponse(code.ErrorInvalidUserAuthToken)
		return
	}
	ctx := c.Request.Context()
	if allowedVaults := c.GetString("vaults"); allowedVaults != "" {
		if !util.VerifyVaultAccess(allowedVaults, params.Vault) {
			response.ToResponse(code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted: " + params.Vault))
			return
		}
	}
	clientType, clientName, clientVersion := h.getClientInfo(c)
	setting, err := h.App.SettingHistoryService.Restore(ctx, uid, params.Vault, params.HistoryID, clientType, clientName, clientVersion)
	if err != nil {
		h.logError(ctx, "SettingHistoryHandler.Restore", err)
		apperrors.ErrorResponse(c, err)
		return
	}
	response.ToResponse(code.Success.WithData(setting).WithVault(params.Vault))
	if h.WSS != nil {
		h.WSS.BroadcastToUser(uid, code.Success.WithData(dto.SettingSyncModifyMessage{
			Vault:            params.Vault,
			Path:             setting.Path,
			PathHash:         setting.PathHash,
			Content:          setting.Content,
			ContentHash:      setting.ContentHash,
			Ctime:            setting.Ctime,
			Mtime:            setting.Mtime,
			UpdatedTimestamp: setting.UpdatedTimestamp,
		}).WithVault(params.Vault), string(websocket_router.SettingSyncModify))
	}
}

func (h *SettingHistoryHandler) logError(ctx context.Context, method string, err error) {
	traceID := middleware.GetTraceID(ctx)
	h.App.Logger().Error(method,
		zap.Error(err),
		zap.String("traceId", traceID),
	)
}
