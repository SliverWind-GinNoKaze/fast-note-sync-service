// Package service implements the business logic layer
// Package service 实现业务逻辑层
package service

import "sync"

// ServiceConfig service layer configuration
// ServiceConfig 服务层配置
type ServiceConfig struct {
	mu    sync.RWMutex
	User  UserServiceConfig  // User related config // 用户相关配置
	App   AppServiceConfig   // App related config // 应用相关配置
	Token TokenServiceConfig // Token related config // Token 相关配置
}

// ServiceConfigBinder allows services whose constructors accept a sub-config snapshot
// (e.g. TokenService, NoteHistoryService, StorageService) to bind to the shared live
// *ServiceConfig so runtime admin config updates take effect immediately without restart.
// ServiceConfigBinder 允许构造函数接收子配置快照的服务绑定到共享的实时 *ServiceConfig，
// 使运行时后台配置更新无需重启即可立即生效。
type ServiceConfigBinder interface {
	SetServiceConfig(cfg *ServiceConfig)
}

func cloneIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

// UserConfig returns a race-free snapshot of UserServiceConfig.
// UserConfig 返回并发安全的 UserServiceConfig 快照。
func (c *ServiceConfig) UserConfig() UserServiceConfig {
	if c == nil {
		return UserServiceConfig{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	userCfg := c.User
	userCfg.PasswordLoginIsEnable = cloneBoolPtr(userCfg.PasswordLoginIsEnable)
	return userCfg
}

// AppConfig returns a race-free snapshot of AppServiceConfig.
// AppConfig 返回并发安全的 AppServiceConfig 快照。
func (c *ServiceConfig) AppConfig() AppServiceConfig {
	if c == nil {
		return AppServiceConfig{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	appCfg := c.App
	appCfg.HistoryKeepVersions = cloneIntPtr(appCfg.HistoryKeepVersions)
	appCfg.SettingHistoryEnabled = cloneBoolPtr(appCfg.SettingHistoryEnabled)
	appCfg.SettingHistoryKeepVersions = cloneIntPtr(appCfg.SettingHistoryKeepVersions)
	return appCfg
}

// TokenConfig returns a race-free snapshot of TokenServiceConfig.
// TokenConfig 返回并发安全的 TokenServiceConfig 快照。
func (c *ServiceConfig) TokenConfig() TokenServiceConfig {
	if c == nil {
		return TokenServiceConfig{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Token
}

// Update atomically replaces the live User, App, and Token sub-configs under a write lock.
// Update 在写锁保护下原子替换运行时的 User、App 和 Token 子配置。
func (c *ServiceConfig) Update(user UserServiceConfig, app AppServiceConfig, token TokenServiceConfig) {
	if c == nil {
		return
	}
	user.PasswordLoginIsEnable = cloneBoolPtr(user.PasswordLoginIsEnable)
	app.HistoryKeepVersions = cloneIntPtr(app.HistoryKeepVersions)
	app.SettingHistoryEnabled = cloneBoolPtr(app.SettingHistoryEnabled)
	app.SettingHistoryKeepVersions = cloneIntPtr(app.SettingHistoryKeepVersions)
	c.mu.Lock()
	c.User = user
	c.App = app
	c.Token = token
	c.mu.Unlock()
}

// UserServiceConfig user service configuration
// UserServiceConfig 用户服务配置
type UserServiceConfig struct {
	PasswordLoginIsEnable *bool // nil means enabled // nil 表示开启
	RegisterIsEnable      bool  // Whether registration is enabled // 注册是否启用
	AdminUID              int   // Admin UID, 0 means no restriction // 管理员 UID，0 表示不限制
}

// PasswordLoginEnabled reports whether local password login is enabled (nil defaults to true).
// PasswordLoginEnabled 报告是否允许本地密码登录（nil 默认为开启）。
func (c UserServiceConfig) PasswordLoginEnabled() bool {
	return c.PasswordLoginIsEnable == nil || *c.PasswordLoginIsEnable
}

// TokenServiceConfig token service configuration for WebGUI auto-issued login tokens
// TokenServiceConfig WebGUI 自动签发登录 Token 的配置
type TokenServiceConfig struct {
	WebGUILoginTokenExpiry string // Expiry duration of WebGUI login tokens (e.g. 7d, 24h) // WebGUI 登录 Token 有效期（如 7d、24h）
	WebGUILoginTokenBindIP bool   // Whether to bind client IP on WebGUI login token issuance // WebGUI 登录 Token 是否绑定客户端 IP
}

// AppServiceConfig app service configuration
// AppServiceConfig 应用服务配置
type AppServiceConfig struct {
	SoftDeleteRetentionTime    string                 // Soft delete retention time (e.g., 7d, 24h, 30m, 0/empty for no cleanup) // 软删除保留时间（支持格式：7d、24h、30m、0 或空表示不自动清理）
	HistoryKeepVersions        *int                   // History versions to keep; nil = default 100, explicit 0 = keep unlimited (no cleanup) // 历史记录保留版本数；nil=默认100，显式 0=无限保留不清理
	SettingHistoryEnabled      *bool                  // Whether setting history recording is enabled; nil = default true // 是否开启配置历史记录；nil=默认开启
	SettingHistoryKeepVersions *int                   // Setting history versions to keep; nil = default 8, explicit 0 = keep unlimited (no cleanup) // 配置历史保留版本数；nil=默认8，显式 0=无限保留不清理
	HistorySaveDelay           string                 // History save delay (e.g., 10s, 1m, default 10s) // 历史记录保存延迟时间（支持格式：10s、1m，默认 10s）
	ShareTokenExpiry        string                 // Share token expiry // 分享 Token 过期时间
	ShortLink               ShortLinkServiceConfig // Short link configuration // 短链配置
}

// ShortLinkServiceConfig short link service configuration
// ShortLinkServiceConfig 短链服务配置
type ShortLinkServiceConfig struct {
	BaseURL  string // Base URL // 基础 URL
	APIKey   string // API Key // API 密钥
	Password string // Password // 密码
	Cloaking bool   // Cloaking // 遮盖
}

