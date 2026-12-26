package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// TokenService defines the token management service interface
type TokenService interface {
	// Create creates a new manual token
	Create(ctx context.Context, uid int64, params *dto.TokenIssueRequest) (*dto.TokenCreateResponse, error)
	// CreateForLogin creates a token during the login flow
	CreateForLogin(ctx context.Context, uid int64, clientType, ip, userAgent string) (*domain.AuthToken, string, error)
	// ListByUser lists all active tokens for a user
	ListByUser(ctx context.Context, uid int64) ([]*dto.TokenResponse, error)
	// Update updates a token's properties
	Update(ctx context.Context, uid int64, tokenID int64, params *dto.TokenUpdateRequest) error
	// Revoke revokes a token
	Revoke(ctx context.Context, uid int64, tokenID int64) error
	// Rotate rotates a token (generates new JWT and invalidates old ones)
	Rotate(ctx context.Context, uid int64, tokenID int64) (*dto.TokenCreateResponse, error)
	// RotateForLogin rotates a login token for webgui
	// RotateForLogin 为 webgui 轮转登录令牌
	RotateForLogin(ctx context.Context, uid int64, tokenID int64, ip, userAgent string) (*domain.AuthToken, string, error)
	// GetActiveToken gets an active token by ID
	GetActiveToken(ctx context.Context, uid int64, tokenID int64) (*domain.AuthToken, error)
	// RecordAccessLog records a token access log
	RecordAccessLog(ctx context.Context, log *domain.AuthTokenLog) error
	// ListLogs lists access logs for a specific token
	ListLogs(ctx context.Context, uid, tokenID int64, page, pageSize int) ([]*dto.TokenLogResponse, int64, error)
	// UpdateLastUsedAt updates the last used time of a token
	UpdateLastUsedAt(ctx context.Context, tokenID int64) error
	// SetSyncHandler sets the sync hook
	SetSyncHandler(handler func(uid int64, tokenID int64, scope string, kick bool))
	// GetRecentClients gets unique client names for all tokens of a user in the last duration
	// GetRecentClients 获取用户所有令牌在最近一段时间内的唯一客户端名称
	GetRecentClients(ctx context.Context, uid int64, duration time.Duration) (map[int64][]string, error)
	// CleanExpired revokes expired tokens for a user
	// CleanExpired 注销已过期的令牌
	CleanExpired(ctx context.Context, uid int64, issueType int) error
}

// maxTokenExpiredDays is the upper bound for manual token validity in days (100 years),
// preventing int64 overflow when multiplying by 24*time.Hour.
const maxTokenExpiredDays = 36500

// TokenRevokerAll is an optional extension implemented by the concrete TokenService
// to revoke all active tokens of a user and kick their active WS connections.
type TokenRevokerAll interface {
	RevokeAllByUID(ctx context.Context, uid int64) error
}

// TokenServiceUserValidator is an optional extension allowing TokenService
// to verify that the token's owning user has not been soft-deleted/disabled.
type TokenServiceUserValidator interface {
	SetUserRepo(userRepo domain.UserRepository)
}

// TokenServiceWSSyncExt is an optional extension for wiring fine-grained WebSocket
// permission sync (scope + vaults) and user-level connection kick callbacks.
type TokenServiceWSSyncExt interface {
	SetPermissionsSyncHandler(handler func(uid int64, tokenID int64, scope string, vaults string))
	SetUserKickHandler(handler func(uid int64))
}

type tokenService struct {
	tokenRepo              domain.AuthTokenRepository
	logRepo                domain.AuthTokenLogRepository
	userRepo               domain.UserRepository
	tokenManager           app.TokenManager
	logger                 *zap.Logger
	config                 TokenServiceConfig                                           // Token config snapshot // Token 配置快照
	svcConfig              atomic.Pointer[ServiceConfig]                                // Live shared service config when bound // 绑定后的实时共享服务配置
	lastLogMap             sync.Map                                                     // TokenID -> time.Time (for 30s rate limiting)
	SyncHandler            func(uid int64, tokenID int64, scope string, kick bool)      // Hook for syncing to other modules (like WS)
	PermissionsSyncHandler func(uid int64, tokenID int64, scope string, vaults string)  // Optional hook for syncing scope+vaults to WS
	UserKickHandler        func(uid int64)                                              // Optional hook for kicking all WS connections of a user
}

func NewTokenService(tokenRepo domain.AuthTokenRepository, logRepo domain.AuthTokenLogRepository, tokenManager app.TokenManager, logger *zap.Logger, config TokenServiceConfig) TokenService {
	return &tokenService{
		tokenRepo:    tokenRepo,
		logRepo:      logRepo,
		tokenManager: tokenManager,
		logger:       logger,
		config:       config,
	}
}

// SetServiceConfig binds tokenService to the shared live *ServiceConfig so runtime
// updates to WebGUILoginTokenExpiry / WebGUILoginTokenBindIP take effect immediately.
func (s *tokenService) SetServiceConfig(cfg *ServiceConfig) {
	s.svcConfig.Store(cfg)
}

func (s *tokenService) tokenConfig() TokenServiceConfig {
	if cfg := s.svcConfig.Load(); cfg != nil {
		return cfg.TokenConfig()
	}
	return s.config
}

// generateJWT issues a JWT whose exp matches the explicit expiry duration when supported (Issue #426).
func (s *tokenService) generateJWT(uid int64, nickname, ip string, tokenID int64, nonce string, expiry time.Duration) (string, error) {
	if tm, ok := s.tokenManager.(app.TokenManagerWithExpiry); ok {
		return tm.GenerateWithExpiry(uid, nickname, ip, tokenID, nonce, expiry)
	}
	return s.tokenManager.Generate(uid, nickname, ip, tokenID, nonce)
}

func (s *tokenService) domainToDTO(token *domain.AuthToken) *dto.TokenResponse {
	return &dto.TokenResponse{
		ID:         token.ID,
		Scope:      token.Scope,
		ClientType: token.ClientType,
		BoundIP:    token.BoundIP,
		UserAgent:  token.UserAgent,
		Vaults:     token.Vaults,
		IssueType:  token.IssueType,
		LastUsedAt: timex.Time(token.LastUsedAt),
		ExpiredAt:  timex.Time(token.ExpiredAt),
		CreatedAt:  timex.Time(token.CreatedAt),
	}
}

func (s *tokenService) Create(ctx context.Context, uid int64, params *dto.TokenIssueRequest) (*dto.TokenCreateResponse, error) {
	if params.ExpiredDays < 1 || params.ExpiredDays > maxTokenExpiredDays {
		return nil, code.ErrorInvalidParams.WithDetails("expiredDays must be between 1 and 36500")
	}

	// Format scope for 3D-RBAC compatibility
	var formattedScope string
	if params.Protocol != "" || params.Client != "" || params.Function != "" {
		p := params.Protocol
		if p == "" {
			p = "*"
		}
		c := params.Client
		if c == "" {
			c = "*"
		}
		f := params.Function
		if f == "" {
			f = "*"
		}
		formattedScope = fmt.Sprintf("p:%s c:%s f:%s", p, c, f)
	} else {
		// Legacy format (e.g. "p:rest,ws c:ObsidianPlugin f:*")
		formattedScope = "p:" + params.Scope
		if params.ClientType != "" {
			formattedScope += " c:" + params.ClientType
		}
		formattedScope += " f:*"
	}

	now := time.Now()
	expiry := time.Duration(params.ExpiredDays) * 24 * time.Hour
	expiredAt := now.Add(expiry)

	t := &domain.AuthToken{
		UID:        uid,
		Scope:      formattedScope,
		ClientType: params.ClientType,
		BoundIP:    params.BoundIP,
		UserAgent:  params.UserAgent,
		Vaults:     params.Vaults,
		Status:     1,
		IssueType:  2, // Manual
		ExpiredAt:  expiredAt,
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	t, err := s.tokenRepo.Create(ctx, t)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Generate JWT using token_id and a random nonce with expiry strictly aligned to DB ExpiredAt (Issue #426)
	nonce := util.GetRandomString(16)
	tokenStr, err := s.generateJWT(uid, "", "", t.ID, nonce, time.Until(t.ExpiredAt))
	if err != nil {
		return nil, code.ErrorTokenGenerate.WithDetails(err.Error())
	}

	// Save nonce to database
	err = s.tokenRepo.UpdateTokenString(ctx, t.ID, nonce)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	t.TokenString = nonce
	res := &dto.TokenCreateResponse{
		TokenResponse: *s.domainToDTO(t),
		TokenString:   tokenStr,
	}
	return res, nil
}

func (s *tokenService) CreateForLogin(ctx context.Context, uid int64, clientType, ip, userAgent string) (*domain.AuthToken, string, error) {
	// Restrict to REST protocol and bind to clientType
	scope := "p:rest c:" + clientType + " f:*"

	// Resolve expiry from config, fallback to 7 days
	// 从配置读取有效期，默认 7 天
	tokCfg := s.tokenConfig()
	expiry := 7 * 24 * time.Hour
	if d, err := util.ParseDuration(tokCfg.WebGUILoginTokenExpiry); err == nil && d > 0 {
		expiry = d
	}

	// Bind IP only if configured
	// 根据配置决定是否绑定 IP
	boundIP := ""
	if tokCfg.WebGUILoginTokenBindIP {
		boundIP = ip
	}

	now := time.Now()
	t := &domain.AuthToken{
		UID:        uid,
		Scope:      scope,
		ClientType: clientType,
		BoundIP:    boundIP,
		UserAgent:  userAgent,
		Status:     1,
		IssueType:  1, // Login
		CreatedAt:  now,
		UpdatedAt:  now,
		ExpiredAt:  now.Add(expiry),
	}

	t, err := s.tokenRepo.Create(ctx, t)
	if err != nil {
		return nil, "", code.ErrorDBQuery.WithDetails(err.Error())
	}

	nonce := util.GetRandomString(16)
	tokenStr, err := s.generateJWT(uid, "", ip, t.ID, nonce, time.Until(t.ExpiredAt))
	if err != nil {
		return nil, "", code.ErrorTokenGenerate.WithDetails(err.Error())
	}

	err = s.tokenRepo.UpdateTokenString(ctx, t.ID, nonce)
	if err != nil {
		return nil, "", code.ErrorDBQuery.WithDetails(err.Error())
	}

	t.TokenString = nonce

	return t, tokenStr, nil
}

func (s *tokenService) ListByUser(ctx context.Context, uid int64) ([]*dto.TokenResponse, error) {
	tokens, err := s.tokenRepo.ListByUID(ctx, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	var res []*dto.TokenResponse
	for _, t := range tokens {
		res = append(res, s.domainToDTO(t))
	}
	return res, nil
}

func (s *tokenService) Update(ctx context.Context, uid int64, tokenID int64, params *dto.TokenUpdateRequest) error {
	// Need to check if token belongs to user first
	token, err := s.tokenRepo.GetByID(ctx, tokenID)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if token.UID != uid {
		return code.ErrorInvalidAuthToken
	}

	// Only manual tokens can be fully edited
	if token.IssueType != 2 {
		// For login tokens, maybe only allow scope update or just deny
		if params.Scope != "" {
			if err := s.tokenRepo.UpdateScope(ctx, tokenID, params.Scope); err != nil {
				return code.ErrorDBQuery.WithDetails(err.Error())
			}
			if s.SyncHandler != nil {
				s.SyncHandler(uid, tokenID, params.Scope, false)
			}
			return nil
		}
		return code.ErrorInvalidAuthToken.WithDetails("Only manual tokens can be fully edited")
	}

	if params.ExpiredDays < 0 || params.ExpiredDays > maxTokenExpiredDays {
		return code.ErrorInvalidParams.WithDetails("expiredDays must be between 0 and 36500")
	}

	oldVaults := token.Vaults
	oldBoundIP := token.BoundIP

	// Update fields if provided
	if params.ClientType != "" {
		token.ClientType = params.ClientType
	}
	if params.BoundIP != "" {
		token.BoundIP = params.BoundIP
	}
	if params.UserAgent != "" {
		token.UserAgent = params.UserAgent
	}
	token.Vaults = params.Vaults
	// Only update ExpiredAt when ExpiredDays > 0; passing 0 preserves the existing expiration time.
	// 仅在 ExpiredDays > 0 时更新 ExpiredAt；传入 0 表示不修改有效期，保持原 ExpiredAt 不变。
	if params.ExpiredDays > 0 {
		token.ExpiredAt = time.Now().Add(time.Duration(params.ExpiredDays) * 24 * time.Hour)
	}

	// Format scope
	if params.Protocol != "" || params.Client != "" || params.Function != "" {
		p := params.Protocol
		if p == "" {
			p = "*"
		}
		c := params.Client
		if c == "" {
			c = "*"
		}
		f := params.Function
		if f == "" {
			f = "*"
		}
		token.Scope = fmt.Sprintf("p:%s c:%s f:%s", p, c, f)
	} else if params.Scope != "" {
		// If explicit scope is provided, we use it, but check if it's legacy
		if !app.Is3DRBACScope(params.Scope) {
			token.Scope = "p:" + params.Scope + " c:" + token.ClientType + " f:*"
		} else {
			token.Scope = params.Scope
		}
	}

	err = s.tokenRepo.Update(ctx, token)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}

	vaultsChanged := token.Vaults != oldVaults
	boundIPChanged := token.BoundIP != oldBoundIP

	// Trigger sync hook:
	// - BoundIP changed: force kick so WS reconnects and re-validates client IP.
	// - Vaults changed: push updated permissions via PermissionsSyncHandler if wired,
	//   otherwise force kick via SyncHandler so tightened vault restrictions take effect immediately.
	// - Otherwise: live-update scope/permissions without disconnecting.
	if boundIPChanged {
		if s.SyncHandler != nil {
			s.SyncHandler(uid, tokenID, token.Scope, true)
		}
	} else if vaultsChanged {
		if s.PermissionsSyncHandler != nil {
			s.PermissionsSyncHandler(uid, tokenID, token.Scope, token.Vaults)
		} else if s.SyncHandler != nil {
			s.SyncHandler(uid, tokenID, token.Scope, true)
		}
	} else {
		if s.PermissionsSyncHandler != nil {
			s.PermissionsSyncHandler(uid, tokenID, token.Scope, token.Vaults)
		} else if s.SyncHandler != nil {
			s.SyncHandler(uid, tokenID, token.Scope, false)
		}
	}
	return nil
}

func (s *tokenService) Revoke(ctx context.Context, uid int64, tokenID int64) error {
	token, err := s.tokenRepo.GetByID(ctx, tokenID)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if token.UID != uid {
		return code.ErrorInvalidAuthToken
	}

	err = s.tokenRepo.Revoke(ctx, tokenID)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Trigger sync hook (scope empty means revoked/no permission)
	if s.SyncHandler != nil {
		s.SyncHandler(uid, tokenID, "", true)
	}
	return nil
}

func (s *tokenService) Rotate(ctx context.Context, uid int64, tokenID int64) (*dto.TokenCreateResponse, error) {
	token, err := s.tokenRepo.GetByID(ctx, tokenID)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if token.UID != uid {
		return nil, code.ErrorInvalidAuthToken
	}

	// Only active tokens can be rotated
	if token.Status != 1 {
		return nil, code.ErrorInvalidAuthToken.WithDetails("Token is not active")
	}

	// Prohibit rotation for login tokens (IssueType == 1)
	if token.IssueType == 1 {
		return nil, code.ErrorInvalidAuthToken.WithDetails("Rotation is not allowed for login tokens")
	}

	// Check expiry
	remaining := time.Until(token.ExpiredAt)
	if remaining <= 0 {
		return nil, code.ErrorTokenExpired
	}

	// Generate new JWT with new nonce and expiry aligned to DB ExpiredAt (Issue #426)
	nonce := util.GetRandomString(16)
	tokenStr, err := s.generateJWT(uid, "", "", token.ID, nonce, remaining)
	if err != nil {
		return nil, code.ErrorTokenGenerate.WithDetails(err.Error())
	}

	// Update nonce in database
	err = s.tokenRepo.UpdateTokenString(ctx, token.ID, nonce)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	token.TokenString = nonce
	res := &dto.TokenCreateResponse{
		TokenResponse: *s.domainToDTO(token),
		TokenString:   tokenStr,
	}

	// Trigger sync hook (just in case scope changed or we need to notify other modules)
	if s.SyncHandler != nil {
		s.SyncHandler(uid, tokenID, token.Scope, true)
	}

	return res, nil
}

// RotateForLogin rotates a login token for webgui
// RotateForLogin 为 webgui 轮转登录令牌
func (s *tokenService) RotateForLogin(ctx context.Context, uid int64, tokenID int64, ip, userAgent string) (*domain.AuthToken, string, error) {
	token, err := s.tokenRepo.GetByID(ctx, tokenID)
	if err != nil {
		return nil, "", code.ErrorDBQuery.WithDetails(err.Error())
	}
	if token.UID != uid {
		return nil, "", code.ErrorInvalidAuthToken
	}

	// Verify that the token is for webgui client
	// 验证该令牌属于 webgui 客户端
	if strings.ToLower(token.ClientType) != "webgui" {
		return nil, "", code.ErrorInvalidAuthToken.WithDetails("Only webgui tokens can be rotated for login")
	}

	// Only active tokens can be rotated
	// 只有激活状态的令牌才可以轮转
	if token.Status != 1 {
		return nil, "", code.ErrorInvalidAuthToken.WithDetails("Token is not active")
	}

	// Resolve expiry duration from config, fallback to 7 days
	// 从配置解析过期时长，默认 7 天
	tokCfg := s.tokenConfig()
	expiry := 7 * 24 * time.Hour
	if d, err := util.ParseDuration(tokCfg.WebGUILoginTokenExpiry); err == nil && d > 0 {
		expiry = d
	}

	// Update bound IP if configured
	// 若配置了绑定 IP 则进行更新
	boundIP := ""
	if tokCfg.WebGUILoginTokenBindIP {
		boundIP = ip
	}

	now := time.Now()
	token.BoundIP = boundIP
	token.UserAgent = userAgent
	token.ExpiredAt = now.Add(expiry)
	token.UpdatedAt = now

	// Generate new JWT using token ID and a random nonce aligned to DB ExpiredAt (Issue #426)
	// 使用令牌 ID 和随机 Nonce 生成新 JWT，过期时间与 DB ExpiredAt 保持一致
	nonce := util.GetRandomString(16)
	tokenStr, err := s.generateJWT(uid, "", ip, token.ID, nonce, time.Until(token.ExpiredAt))
	if err != nil {
		return nil, "", code.ErrorTokenGenerate.WithDetails(err.Error())
	}

	// Save new nonce and properties to database
	// 保存新 Nonce 和属性至数据库
	err = s.tokenRepo.UpdateTokenString(ctx, token.ID, nonce)
	if err != nil {
		return nil, "", code.ErrorDBQuery.WithDetails(err.Error())
	}

	token.TokenString = nonce
	err = s.tokenRepo.Update(ctx, token)
	if err != nil {
		return nil, "", code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Trigger sync hook (invalidate/refresh client connection)
	// 触发同步钩子以失效或刷新客户端连接
	if s.SyncHandler != nil {
		s.SyncHandler(uid, tokenID, token.Scope, true)
	}

	return token, tokenStr, nil
}

func (s *tokenService) RecordAccessLog(ctx context.Context, log *domain.AuthTokenLog) error {
	_ = s.tokenRepo.UpdateLastUsedAt(ctx, log.TokenID)

	// Rate limiting: 30s per TokenID + Protocol
	// 30秒内相同 Token 和协议的连续请求只记录一次
	key := fmt.Sprintf("%d_%s", log.TokenID, log.Protocol)
	if lastTime, ok := s.lastLogMap.Load(key); ok {
		if time.Since(lastTime.(time.Time)) < 30*time.Second {
			return nil
		}
	}
	s.lastLogMap.Store(key, time.Now())

	return s.logRepo.Create(ctx, log)
}

func (s *tokenService) ListLogs(ctx context.Context, uid, tokenID int64, page, pageSize int) ([]*dto.TokenLogResponse, int64, error) {
	// Verify token ownership
	token, err := s.tokenRepo.GetByID(ctx, tokenID)
	if err != nil {
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if token.UID != uid {
		return nil, 0, code.ErrorInvalidAuthToken
	}

	logs, count, err := s.logRepo.ListByTokenID(ctx, tokenID, page, pageSize)
	if err != nil {
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}

	var res []*dto.TokenLogResponse
	for _, l := range logs {
		res = append(res, &dto.TokenLogResponse{
			ID:            l.ID,
			Protocol:      l.Protocol,
			Client:        l.Client,
			ClientName:    l.ClientName,
			ClientVersion: l.ClientVersion,
			IP:            l.IP,
			UA:            l.UA,
			StatusCode:    l.StatusCode,
			CreatedAt:     timex.Time(l.CreatedAt),
		})
	}
	return res, count, nil
}

func (s *tokenService) GetActiveToken(ctx context.Context, uid int64, tokenID int64) (*domain.AuthToken, error) {
	token, err := s.tokenRepo.GetByID(ctx, tokenID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorInvalidUserAuthToken.WithDetails("Token has been revoked or no longer exists")
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if token.UID != uid {
		return nil, code.ErrorInvalidUserAuthToken.WithDetails("Token does not belong to the authenticated user")
	}
	if token.Status != 1 {
		return nil, code.ErrorInvalidUserAuthToken.WithDetails("Token has been revoked or no longer exists")
	}
	if time.Now().After(token.ExpiredAt) {
		return nil, code.ErrorTokenExpired
	}
	// Reject tokens belonging to soft-deleted / disabled users when userRepo is wired
	// 若已注入 userRepo，校验令牌所属用户未被禁用或软删除
	if s.userRepo != nil {
		user, err := s.userRepo.GetByUID(ctx, uid, true)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, code.ErrorInvalidUserAuthToken.WithDetails("User has been disabled or does not exist")
			}
			return nil, code.ErrorDBQuery.WithDetails(err.Error())
		}
		if user == nil || user.IsDeleted {
			return nil, code.ErrorInvalidUserAuthToken.WithDetails("User has been disabled")
		}
	}
	return token, nil
}

// RevokeAllByUID revokes all active tokens for a user and kicks their online WS connections.
// RevokeAllByUID 吊销用户所有活跃令牌并踢断其在线 WebSocket 连接。
func (s *tokenService) RevokeAllByUID(ctx context.Context, uid int64) error {
	var activeTokens []*domain.AuthToken
	if s.UserKickHandler == nil && s.SyncHandler != nil {
		if tokens, err := s.tokenRepo.ListByUID(ctx, uid); err == nil {
			activeTokens = tokens
		}
	}

	if err := s.tokenRepo.RevokeAllByUID(ctx, uid); err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}

	if s.UserKickHandler != nil {
		s.UserKickHandler(uid)
	} else if s.SyncHandler != nil {
		for _, t := range activeTokens {
			s.SyncHandler(uid, t.ID, "", true)
		}
	}
	return nil
}

func (s *tokenService) SetUserRepo(userRepo domain.UserRepository) {
	s.userRepo = userRepo
}

func (s *tokenService) SetPermissionsSyncHandler(handler func(uid int64, tokenID int64, scope string, vaults string)) {
	s.PermissionsSyncHandler = handler
}

func (s *tokenService) SetUserKickHandler(handler func(uid int64)) {
	s.UserKickHandler = handler
}

func (s *tokenService) UpdateLastUsedAt(ctx context.Context, tokenID int64) error {
	return s.tokenRepo.UpdateLastUsedAt(ctx, tokenID)
}

func (s *tokenService) SetSyncHandler(handler func(uid int64, tokenID int64, scope string, kick bool)) {
	s.SyncHandler = handler
}

func (s *tokenService) GetRecentClients(ctx context.Context, uid int64, duration time.Duration) (map[int64][]string, error) {
	return s.logRepo.ListRecentClientsByUID(ctx, uid, duration)
}

func (s *tokenService) CleanExpired(ctx context.Context, uid int64, issueType int) error {
	err := s.tokenRepo.RevokeExpiredByUID(ctx, uid, issueType)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	return nil
}

var (
	_ TokenService              = (*tokenService)(nil)
	_ TokenRevokerAll           = (*tokenService)(nil)
	_ TokenServiceUserValidator = (*tokenService)(nil)
	_ TokenServiceWSSyncExt     = (*tokenService)(nil)
)
