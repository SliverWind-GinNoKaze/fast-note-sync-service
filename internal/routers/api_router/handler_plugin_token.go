package api_router

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/middleware"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	apperrors "github.com/haierkeys/fast-note-sync-service/pkg/errors"
	"go.uber.org/zap"
)

// PluginTokenHandler restricted self-service token management for plugin clients.
// PluginTokenHandler 供插件使用的受限令牌自管理接口。
// Security model:
// - Caller must be admin UID (same rule as CheckAdmin).
// - Caller token must be a manual token (IssueType=2), unrestricted vaults, full content permissions.
// - Current token cannot edit/revoke itself; login tokens cannot be modified/revoked here.
// - Create / rotate are intentionally not exposed.
type PluginTokenHandler struct {
	*Handler
}

func NewPluginTokenHandler(a *app.App, wss *pkgapp.WebsocketServer) *PluginTokenHandler {
	return &PluginTokenHandler{Handler: NewHandlerWithWSS(a, wss)}
}

func scopeHasFullFunctions(scope string) bool {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return true
	}
	functions := ""
	for _, part := range strings.Fields(scope) {
		if strings.HasPrefix(part, "f:") {
			functions = strings.TrimSpace(part[2:])
		}
	}
	if functions == "" || functions == "*" {
		return true
	}
	for _, item := range strings.Split(functions, ",") {
		if strings.TrimSpace(item) == "*" {
			return true
		}
	}
	return false
}

func (h *PluginTokenHandler) authorize(c *gin.Context) (int64, *code.Code) {
	uid := pkgapp.GetUID(c)
	if uid == 0 {
		return 0, code.ErrorInvalidUserAuthToken
	}
	cfg := h.App.Config()
	if cfg.User.AdminUID != 0 && uid != int64(cfg.User.AdminUID) {
		return 0, code.ErrorUserIsNotAdmin
	}
	tokenID := pkgapp.GetTokenID(c)
	if tokenID == 0 {
		return 0, code.ErrorInvalidAuthToken
	}
	current, err := h.App.TokenService.GetActiveToken(c.Request.Context(), uid, tokenID)
	if err != nil || current == nil {
		if appErr, ok := err.(*code.Code); ok {
			return 0, appErr
		}
		return 0, code.ErrorInvalidAuthToken
	}
	if current.IssueType != 2 {
		return 0, code.ErrorAuthTokenClientRestricted.WithDetails("Only manual admin tokens can manage plugin tokens")
	}
	if current.Vaults != "" || !scopeHasFullFunctions(current.Scope) {
		return 0, code.ErrorAuthTokenScopeRestricted.WithDetails("Token requires unrestricted vaults and full content permissions")
	}
	return uid, nil
}

func (h *PluginTokenHandler) List(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	uid, authErr := h.authorize(c)
	if authErr != nil {
		response.ToResponse(authErr)
		return
	}
	ctx := c.Request.Context()
	tokens, err := h.App.TokenService.ListByUser(ctx, uid)
	if err != nil {
		h.logError(ctx, "PluginTokenHandler.List", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	recentClientsMap, _ := h.App.TokenService.GetRecentClients(ctx, uid, time.Hour)
	var activeClientsMap map[int64][]string
	if wss := h.App.GetWSS(); wss != nil {
		activeClientsMap = wss.GetActiveTokenClients(uid)
	}
	currentID := pkgapp.GetTokenID(c)
	list := make([]*dto.PluginTokenDTO, 0, len(tokens))
	for _, token := range tokens {
		if token == nil {
			continue
		}
		tokenCopy := *token
		var onlineClients []string
		if names, ok := activeClientsMap[token.ID]; ok {
			tokenCopy.IsWsOnline = true
			onlineClients = append([]string{}, names...)
			if tokenCopy.ActiveClients == nil {
				tokenCopy.ActiveClients = names
			}
		}
		if clients, ok := recentClientsMap[token.ID]; ok {
			merged := make([]string, 0, len(clients)+len(tokenCopy.ActiveClients))
			seen := make(map[string]struct{})
			for _, name := range append(append([]string{}, tokenCopy.ActiveClients...), clients...) {
				if name == "" {
					continue
				}
				if _, exists := seen[name]; exists {
					continue
				}
				seen[name] = struct{}{}
				merged = append(merged, name)
			}
			tokenCopy.ActiveClients = merged
		}
		editable := token.IssueType == 2 && token.ID != currentID
		list = append(list, &dto.PluginTokenDTO{
			TokenResponse: tokenCopy,
			OnlineClients: onlineClients,
			IsCurrent:     token.ID == currentID,
			Editable:      editable,
			Revocable:     editable,
		})
	}
	response.ToResponse(code.Success.WithData(dto.PluginTokenListResponse{
		List:           list,
		CurrentTokenID: currentID,
		CanManage:      true,
	}))
}

func (h *PluginTokenHandler) authorizeTarget(c *gin.Context, tokenID int64) (*domain.AuthToken, *code.Code) {
	uid, authErr := h.authorize(c)
	if authErr != nil {
		return nil, authErr
	}
	currentID := pkgapp.GetTokenID(c)
	if tokenID == currentID {
		return nil, code.ErrorAuthTokenScopeRestricted.WithDetails("Current token cannot be modified or revoked from plugin management")
	}
	target, err := h.App.TokenService.GetActiveToken(c.Request.Context(), uid, tokenID)
	if err != nil || target == nil {
		if appErr, ok := err.(*code.Code); ok {
			return nil, appErr
		}
		return nil, code.ErrorInvalidAuthToken
	}
	if target.IssueType != 2 {
		return nil, code.ErrorAuthTokenScopeRestricted.WithDetails("Only manual tokens can be managed from plugin management")
	}
	return target, nil
}

func (h *PluginTokenHandler) Update(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	tokenID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.ToResponse(code.ErrorInvalidParams.WithDetails("invalid id"))
		return
	}
	uid, authErr := h.authorize(c)
	if authErr != nil {
		response.ToResponse(authErr)
		return
	}
	if _, targetErr := h.authorizeTarget(c, tokenID); targetErr != nil {
		response.ToResponse(targetErr)
		return
	}
	params := &dto.TokenUpdateRequest{}
	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		h.App.Logger().Error("PluginTokenHandler.Update.BindAndValid err", zap.Error(errs))
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}
	if err := h.App.TokenService.Update(c.Request.Context(), uid, tokenID, params); err != nil {
		h.logError(c.Request.Context(), "PluginTokenHandler.Update", err)
		apperrors.ErrorResponse(c, err)
		return
	}
	response.ToResponse(code.Success)
}

func (h *PluginTokenHandler) Revoke(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	tokenID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.ToResponse(code.ErrorInvalidParams.WithDetails("invalid id"))
		return
	}
	uid, authErr := h.authorize(c)
	if authErr != nil {
		response.ToResponse(authErr)
		return
	}
	if _, targetErr := h.authorizeTarget(c, tokenID); targetErr != nil {
		response.ToResponse(targetErr)
		return
	}
	if err := h.App.TokenService.Revoke(c.Request.Context(), uid, tokenID); err != nil {
		h.logError(c.Request.Context(), "PluginTokenHandler.Revoke", err)
		apperrors.ErrorResponse(c, err)
		return
	}
	response.ToResponse(code.Success)
}

func (h *PluginTokenHandler) ListLogs(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	tokenID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.ToResponse(code.ErrorInvalidParams.WithDetails("invalid id"))
		return
	}
	uid, authErr := h.authorize(c)
	if authErr != nil {
		response.ToResponse(authErr)
		return
	}
	params := &dto.TokenLogListRequest{}
	if valid, errs := pkgapp.BindAndValid(c, params); !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}
	if params.Page <= 0 {
		params.Page = 1
	}
	if params.PageSize <= 0 {
		params.PageSize = 10
	}
	if params.PageSize > 100 {
		params.PageSize = 100
	}
	logs, totalRows, err := h.App.TokenService.ListLogs(c.Request.Context(), uid, tokenID, params.Page, params.PageSize)
	if err != nil {
		h.logError(c.Request.Context(), "PluginTokenHandler.ListLogs", err)
		apperrors.ErrorResponse(c, err)
		return
	}
	response.ToResponseList(code.Success, logs, int(totalRows))
}

func (h *PluginTokenHandler) logError(ctx context.Context, method string, err error) {
	traceID := middleware.GetTraceID(ctx)
	h.App.Logger().Error(method,
		zap.Error(err),
		zap.String("traceId", traceID),
	)
}

type pluginQuickAuthRequest struct {
	Credentials string `json:"credentials" binding:"required"`
	Password    string `json:"password" binding:"required"`
	ClientName  string `json:"clientName"`
	ExpiredDays int    `json:"expiredDays"`
}

type pluginQuickAuthResponse struct {
	Token     string `json:"token"`
	TokenID   int64  `json:"tokenId"`
	UID       int64  `json:"uid"`
	Username  string `json:"username"`
	Email     string `json:"email"`
	ExpiredAt string `json:"expiredAt,omitempty"`
}

type passwordCredentialVerifier interface {
	VerifyPassword(ctx context.Context, credentials string, password string) (*dto.UserDTO, error)
}

// QuickAuth authenticates a user by username/email + password and mints a dedicated
// manual Obsidian plugin token (IssueType=2, p:rest,ws c:ObsidianPlugin f:*).
func (h *PluginTokenHandler) QuickAuth(c *gin.Context) {
	response := pkgapp.NewResponse(c)
	if h.App == nil || h.App.Config() == nil || !h.App.Config().User.PasswordLoginEnabled() {
		response.ToResponse(code.ErrorUserPasswordLoginIsDisable)
		return
	}

	params := &pluginQuickAuthRequest{}
	valid, errs := pkgapp.BindAndValid(c, params)
	if !valid {
		response.ToResponse(code.ErrorInvalidParams.WithDetails(errs.ErrorsToString()).WithData(errs.MapsToString()))
		return
	}

	verifier, ok := h.App.UserService.(passwordCredentialVerifier)
	if !ok {
		response.ToResponse(code.ErrorUserPasswordLoginIsDisable)
		return
	}

	ctx := c.Request.Context()
	userDTO, err := verifier.VerifyPassword(ctx, params.Credentials, params.Password)
	if err != nil {
		h.logError(ctx, "PluginTokenHandler.QuickAuth.VerifyPassword", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	clientLabel := strings.TrimSpace(params.ClientName)
	if clientLabel == "" {
		clientLabel = "Obsidian"
	}
	if len(clientLabel) > 64 {
		clientLabel = clientLabel[:64]
	}

	expiredDays := params.ExpiredDays
	if expiredDays < 1 || expiredDays > 36500 {
		expiredDays = 365
	}

	tokenRes, err := h.App.TokenService.Create(ctx, userDTO.UID, &dto.TokenIssueRequest{
		ClientType:  clientLabel,
		Protocol:    "rest,ws",
		Client:      "ObsidianPlugin",
		Function:    "*",
		ExpiredDays: expiredDays,
	})
	if err != nil {
		h.logError(ctx, "PluginTokenHandler.QuickAuth.TokenCreate", err)
		apperrors.ErrorResponse(c, err)
		return
	}

	response.ToResponse(code.Success.WithData(pluginQuickAuthResponse{
		Token:     tokenRes.TokenString,
		TokenID:   tokenRes.ID,
		UID:       userDTO.UID,
		Username:  userDTO.Username,
		Email:     userDTO.Email,
		ExpiredAt: tokenRes.ExpiredAt.String(),
	}))
}
