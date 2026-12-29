package middleware

import (
	"context"
	"net/http"
	"net/url"
	stdpath "path"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"

	"github.com/gin-gonic/gin"
)

func firstUserRepo(userRepos []domain.UserRepository) domain.UserRepository {
	for _, r := range userRepos {
		if r != nil {
			return r
		}
	}
	return nil
}

func UserAuthTokenWithConfig(secretKey string, tokenService service.TokenService, userRepos ...domain.UserRepository) gin.HandlerFunc {
	userRepo := firstUserRepo(userRepos)
	return func(c *gin.Context) {
		response := app.NewResponse(c)
		user, scope, vaults, dbToken, logEntry, appErr := authenticateUserTokenWithLog(c, secretKey, tokenService, userRepo)
		if appErr != nil {
			response.ToResponse(appErr)
			c.Abort()
			return
		}
		applyAuthenticatedUserContext(c, user, scope, vaults, dbToken)
		c.Next()

		if logEntry != nil && tokenService != nil {
			logEntry.StatusCode = int64(c.Writer.Status())
			recordAuthTokenLogAsync(tokenService, logEntry)
		}
	}
}

func applyAuthenticatedUserContext(c *gin.Context, user *app.UserEntity, scope, vaults string, dbToken *domain.AuthToken) {
	c.Set("user_token", user)
	c.Set("scope", scope)
	c.Set("vaults", vaults)
	// Inject vaults into c.Request.Context() via service.WithAllowedVaults so service-layer guards enforce it automatically.
	// 通过 service.WithAllowedVaults 将 vaults 注入 c.Request.Context()，使服务层守卫自动生效。
	c.Request = c.Request.WithContext(service.WithAllowedVaults(c.Request.Context(), vaults))
	if dbToken != nil {
		// Inject server-side token attributes for downstream middleware (e.g. RequireWebGUI)
		// 注入服务端 Token 属性，供下游中间件（如 RequireWebGUI）进行联合校验，防止请求头伪造绕过
		c.Set("token_issue_type", dbToken.IssueType)
		c.Set("token_client_type", dbToken.ClientType)
	}
}

func ExtractUserAuthToken(c *gin.Context) string {
	authHeader := c.GetHeader("Authorization")
	if authHeader != "" && strings.HasPrefix(authHeader, "Bearer ") {
		return strings.TrimPrefix(authHeader, "Bearer ")
	}

	if authHeader := c.GetHeader("Token"); authHeader != "" {
		return authHeader
	}
	if authHeader := c.GetHeader("token"); authHeader != "" {
		return authHeader
	}

	return c.Query("token")
}

func AuthenticateUserToken(c *gin.Context, secretKey string, tokenService service.TokenService, userRepos ...domain.UserRepository) (*app.UserEntity, string, string, *domain.AuthToken, *code.Code) {
	user, scope, vaults, dbToken, logEntry, appErr := authenticateUserTokenWithLog(c, secretKey, tokenService, firstUserRepo(userRepos))
	if appErr != nil {
		return nil, "", "", nil, appErr
	}
	if logEntry != nil && tokenService != nil {
		logEntry.StatusCode = int64(c.Writer.Status())
		recordAuthTokenLogAsync(tokenService, logEntry)
	}
	return user, scope, vaults, dbToken, nil
}

func authenticateUserTokenWithLog(c *gin.Context, secretKey string, tokenService service.TokenService, userRepo domain.UserRepository) (*app.UserEntity, string, string, *domain.AuthToken, *domain.AuthTokenLog, *code.Code) {
	token := ExtractUserAuthToken(c)
	if token == "" {
		return nil, "", "", nil, nil, code.ErrorNotUserAuthToken
	}

	if tokenService == nil {
		return nil, "", "", nil, nil, code.ErrorInvalidUserAuthToken
	}

	user, err := app.ParseTokenWithKey(token, secretKey)
	if err != nil {
		if appErr, ok := err.(*code.Code); ok {
			return nil, "", "", nil, nil, appErr
		}
		return nil, "", "", nil, nil, code.ErrorInvalidUserAuthToken
	}

	ctx := c.Request.Context()
	dbToken, err := tokenService.GetActiveToken(ctx, user.UID, user.TokenID)
	if err != nil || dbToken == nil {
		if appErr, ok := err.(*code.Code); ok {
			return nil, "", "", nil, nil, appErr
		}
		return nil, "", "", nil, nil, code.ErrorInvalidUserAuthToken
	}

	if dbToken.TokenString != "" && user.Nonce != dbToken.TokenString {
		return nil, "", "", nil, nil, code.ErrorInvalidUserAuthToken.WithDetails("Token has been rotated")
	}

	if userRepo != nil {
		activeUser, err := userRepo.GetByUID(ctx, user.UID, true)
		if err != nil || activeUser == nil || activeUser.IsDeleted {
			return nil, "", "", nil, nil, code.ErrorInvalidUserAuthToken.WithDetails("User account is disabled or deleted")
		}
	}

	reqClientType := c.GetHeader("x-client")
	if reqClientType == "" {
		reqClientType = c.Query("client")
	}
	if reqClientType == "" && dbToken.IssueType == 1 && isHeaderlessLoginTokenResourceRead(c) {
		reqClientType = dbToken.ClientType
	}

	if dbToken.IssueType == 1 && !app.MatchWildcard(dbToken.ClientType, reqClientType) {
		return nil, "", "", nil, nil, code.ErrorAuthTokenClientRestricted.WithDetails("Client mismatch")
	}

	if dbToken.UserAgent != "" {
		if reqUserAgent := c.GetHeader("User-Agent"); !app.MatchWildcard(dbToken.UserAgent, reqUserAgent) {
			return nil, "", "", nil, nil, code.ErrorAuthTokenUARestricted.WithDetails("User-Agent mismatch")
		}
	}

	if dbToken.BoundIP != "" {
		if reqIP := c.ClientIP(); !app.MatchWildcard(dbToken.BoundIP, reqIP) {
			return nil, "", "", nil, nil, code.ErrorAuthTokenIPRestricted.WithDetails("IP mismatch")
		}
	}

	cleanPath := stdpath.Clean(c.Request.URL.Path)
	method := c.Request.Method
	isRead := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions

	protocol := "rest"
	if cleanPath == "/api/mcp" || strings.HasPrefix(cleanPath, "/api/mcp/") {
		protocol = "mcp"
	}

	requiredFuncs, exempt := requiredFunctionsForPath(cleanPath, isRead)
	if !exempt && !verifyAnyPermission(dbToken.Scope, protocol, reqClientType, requiredFuncs) {
		resPath := c.Query("path")
		if resPath == "" {
			resPath = c.Query("name")
		}
		if resPath == "" {
			resPath = c.Query("file")
		}
		if resPath == "" {
			resPath = cleanPath
		}
		return nil, "", "", nil, nil, code.ErrorAuthTokenScopeRestricted.WithDetails("Permission denied: " + resPath)
	}

	if dbToken.Vaults != "" {
		targetVault := app.RequestParam(c, "vault")
		if targetVault != "" && !util.VerifyVaultAccess(dbToken.Vaults, targetVault) {
			return nil, "", "", nil, nil, code.ErrorAuthTokenScopeRestricted.WithDetails("Vault access restricted: " + targetVault)
		}
	}

	logEntry := snapshotAuthTokenLog(c, dbToken, protocol, reqClientType)

	return user, dbToken.Scope, dbToken.Vaults, dbToken, logEntry, nil
}

// requiredFunctionsForPath maps a cleaned request path and read/write mode to the
// acceptable 3D-RBAC function permissions (any match grants access).
// Unknown /api/* paths fail closed to config_r / config_w rather than leaving write endpoints open.
func requiredFunctionsForPath(cleanPath string, isRead bool) ([]string, bool) {
	if cleanPath == "/api/health" {
		return nil, true
	}

	// MCP endpoints validate protocol/client here and enforce per-tool function permissions inside MCP handlers.
	if cleanPath == "/api/mcp" || strings.HasPrefix(cleanPath, "/api/mcp/") {
		return nil, false
	}

	// Explicitly exempted authenticated utility endpoints (still require protocol & client match).
	switch cleanPath {
	case "/api/auth/logout", "/api/user/info", "/api/admin/check", "/api/version/probe":
		return nil, false
	}

	// GET /api/vault accepts either vault_r (e.g. OAuth vaults:read) or note_r (legacy/REST clients).
	if cleanPath == "/api/vault" && isRead {
		return []string{"vault_r", "note_r"}, false
	}

	// GET /api/folder/files lists vault attachments and requires file_r rather than note_r.
	if cleanPath == "/api/folder/files" {
		if isRead {
			return []string{"file_r"}, false
		}
		return []string{"file_w"}, false
	}

	var resource string
	switch {
	case strings.HasPrefix(cleanPath, "/api/note"),
		strings.HasPrefix(cleanPath, "/api/folder"),
		strings.HasPrefix(cleanPath, "/api/share"):
		resource = "note"
	case strings.HasPrefix(cleanPath, "/api/file"),
		strings.HasPrefix(cleanPath, "/api/storage"):
		resource = "file"
	case strings.HasPrefix(cleanPath, "/api/setting"),
		strings.HasPrefix(cleanPath, "/api/admin"),
		strings.HasPrefix(cleanPath, "/api/vault"),
		strings.HasPrefix(cleanPath, "/api/backup"),
		strings.HasPrefix(cleanPath, "/api/git-sync"),
		strings.HasPrefix(cleanPath, "/api/sync-log"),
		strings.HasPrefix(cleanPath, "/api/token"),
		strings.HasPrefix(cleanPath, "/api/oauth"),
		strings.HasPrefix(cleanPath, "/api/user"):
		resource = "config"
	default:
		// Fail closed for unmapped /api/* routes instead of bypassing function-level checks.
		if strings.HasPrefix(cleanPath, "/api/") || cleanPath == "/api" {
			resource = "config"
		}
	}

	if resource == "" {
		return nil, false
	}
	if isRead {
		return []string{resource + "_r"}, false
	}
	return []string{resource + "_w"}, false
}

func verifyAnyPermission(scope, protocol, clientType string, functions []string) bool {
	if len(functions) == 0 {
		return app.VerifyPermissions(scope, protocol, clientType, "")
	}
	for _, fn := range functions {
		if app.VerifyPermissions(scope, protocol, clientType, fn) {
			return true
		}
	}
	return false
}

// snapshotAuthTokenLog synchronously copies all header/IP fields from gin.Context
// so async persistence goroutines never touch a recycled *gin.Context.
func snapshotAuthTokenLog(c *gin.Context, dbToken *domain.AuthToken, protocol, reqClientType string) *domain.AuthTokenLog {
	clientName := c.GetHeader("x-client-name")
	if clientName != "" {
		if decoded, err := url.QueryUnescape(clientName); err == nil {
			clientName = decoded
		}
	}
	return &domain.AuthTokenLog{
		TokenID:       dbToken.ID,
		UID:           dbToken.UID,
		Protocol:      protocol,
		Client:        reqClientType,
		ClientName:    clientName,
		ClientVersion: c.GetHeader("x-client-version"),
		IP:            c.ClientIP(),
		UA:            c.GetHeader("User-Agent"),
	}
}

func recordAuthTokenLogAsync(tokenService service.TokenService, entry *domain.AuthTokenLog) {
	go func(ts service.TokenService, logEntry *domain.AuthTokenLog) {
		_ = ts.RecordAccessLog(context.Background(), logEntry)
	}(tokenService, entry)
}

func isHeaderlessLoginTokenResourceRead(c *gin.Context) bool {
	return stdpath.Clean(c.Request.URL.Path) == "/api/file" &&
		(c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead)
}

// UserAuthToken user Token authentication middleware (no secret key, always fails)
// UserAuthToken 用户 Token 认证中间件（无密钥，始终失败）
// Deprecated: Use UserAuthTokenWithConfig instead
// Deprecated: 推荐使用 UserAuthTokenWithConfig
func UserAuthToken() gin.HandlerFunc {
	// Without token service this cannot work properly in 3D RBAC
	return UserAuthTokenWithConfig("", nil)
}
