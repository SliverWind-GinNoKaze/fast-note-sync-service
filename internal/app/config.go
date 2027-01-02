// Package app provides application container, encapsulates all dependencies and services
// Package app 提供应用容器，封装所有依赖和服务
package app

import (
	"os"
	"path/filepath"
	"time"

	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/haierkeys/fast-note-sync-service/pkg/workerpool"
	"github.com/haierkeys/fast-note-sync-service/pkg/writequeue"

	"github.com/creasty/defaults"
	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/pkg/errors"
	"gopkg.in/yaml.v3"
)

// AppConfig application configuration
// AppConfig 应用配置
type AppConfig struct {
	File string `yaml:"-"` // config file path, not serialized
	// 配置文件路径, 不序列化

	Server           config.ServerConfig           `yaml:"server"`
	App              config.AppSettings            `yaml:"app"`
	Security         config.SecurityConfig         `yaml:"security"`
	Database         config.DatabaseConfig         `yaml:"database"`
	UserDatabase     config.DatabaseConfig         `yaml:"user-database"`
	Log              config.LogConfig              `yaml:"log"`
	User             config.UserConfig             `yaml:"user"`
	Tracer           config.TracerConfig           `yaml:"tracer"`
	ShortLink        config.ShortLinkConfig        `yaml:"short-link"`
	Storage          config.StorageConfig          `yaml:"storage"`
	Git              config.GitConfig              `yaml:"git"`
	WebGUI           config.WebGUIConfig           `yaml:"webgui"`
	Cloudflare       config.CloudflareConfig       `yaml:"cloudflare"`
	OAuth            config.OAuthConfig            `yaml:"oauth"`
	OIDC             config.OIDCConfig             `yaml:"oidc"`
	AttachmentStatic config.AttachmentStaticConfig `yaml:"attachment-static"` // Attachment static access configuration // 附件模拟静态访问配置
}

// LoadConfig loads configuration from file
// LoadConfig 从文件加载配置
// returns configuration instance and absolute path of configuration file
// 返回配置实例和配置文件的绝对路径
func LoadConfig(f string) (*AppConfig, string, error) {
	realpath, err := filepath.Abs(f)
	if err != nil {
		return nil, "", err
	}
	realpath = filepath.Clean(realpath)

	c := new(AppConfig)
	c.File = realpath

	// Set default values
	// 设置默认值
	if err := defaults.Set(c); err != nil {
		return nil, realpath, errors.Wrap(err, "set default config failed")
	}

	file, err := os.ReadFile(realpath)
	if err != nil {
		return nil, realpath, errors.Wrap(err, "read config file failed")
	}

	err = yaml.Unmarshal(file, c)
	if err != nil {
		return nil, realpath, errors.Wrap(err, "parse config file failed")
	}

	// Set default values again to fill fields that exist in YAML but have empty values
	// 再次设置默认值，以填充 YAML 中存在但值为空的字段
	// defaults.Set filled only when the field is the zero value of the type
	// defaults.Set 只有在字段为该类型的零值时才会填充
	if err := defaults.Set(c); err != nil {
		return nil, realpath, errors.Wrap(err, "re-set default config failed")
	}
	// Apply default database type only to primary database so omitted user-database.type stays empty
	// and falls back to inheriting the primary database (Issue #408).
	// 仅为默认主库填充 sqlite 类型，使未显式配置的 user-database.type 保持为空以启用继承主库的 Fallback 模式。
	if c.Database.Type == "" {
		c.Database.Type = "sqlite"
	}
	// Production entry point on the experiment branch. Keep the legacy
	// settings intact so switching binaries does not persist a protocol change.
	if c.Server.EnableCommitProtocol != nil && !*c.Server.EnableCommitProtocol {
		return nil, realpath, errors.New("experimental sync requires server.enable-commit-protocol, use the previous build for legacy sync")
	}
	c.Server.CommitOnly = true
	if c.Server.EnableCommitProtocol == nil {
		c.Server.EnableCommitProtocol = util.Ptr(true)
	}
	c.OAuth.Normalize()
	if err := c.OAuth.Validate(); err != nil {
		return nil, realpath, errors.Wrap(err, "validate oauth config failed")
	}
	c.OIDC.Normalize()
	if err := c.OIDC.Validate(); err != nil {
		return nil, realpath, errors.Wrap(err, "validate oidc config failed")
	}

	return c, realpath, nil
}

// Save saves configuration to file
// Save 保存配置到文件
func (c *AppConfig) Save() error {
	data, err := yaml.Marshal(c)
	if err != nil {
		return errors.Wrap(err, "marshal config failed")
	}

	err = os.WriteFile(c.File, data, 0644)
	if err != nil {
		return errors.Wrap(err, "write config file failed")
	}

	return nil
}

// GetWorkerPoolConfig gets Worker Pool configuration
// GetWorkerPoolConfig 获取 Worker Pool 配置
func (c *AppConfig) GetWorkerPoolConfig() workerpool.Config {
	cfg := workerpool.DefaultConfig()

	if c.App.WorkerPoolMaxWorkers > 0 {
		cfg.MaxWorkers = c.App.WorkerPoolMaxWorkers
	}
	if c.App.WorkerPoolQueueSize > 0 {
		cfg.QueueSize = c.App.WorkerPoolQueueSize
	}

	return cfg
}

// GetWriteQueueConfig gets Write Queue configuration
// GetWriteQueueConfig 获取 Write Queue 配置
func (c *AppConfig) GetWriteQueueConfig() writequeue.Config {
	cfg := writequeue.DefaultConfig()

	if c.App.WriteQueueCapacity > 0 {
		cfg.QueueCapacity = c.App.WriteQueueCapacity
	}
	if c.App.WriteQueueTimeout != "" {
		if timeout, err := util.ParseDuration(c.App.WriteQueueTimeout); err == nil && timeout > 0 {
			cfg.WriteTimeout = timeout
		}
	}
	if c.App.WriteQueueIdleTime != "" {
		if idleTime, err := util.ParseDuration(c.App.WriteQueueIdleTime); err == nil && idleTime > 0 {
			cfg.IdleTimeout = idleTime
		}
	}

	return cfg
}

// GetTokenExpiry gets Token expiry duration
// GetTokenExpiry 获取 Token 过期时间
func (c *AppConfig) GetTokenExpiry() time.Duration {
	if expiry, err := util.ParseDuration(c.Security.TokenExpiry); err == nil && expiry > 0 {
		return expiry
	}
	return 365 * 24 * time.Hour
}

// GetShareTokenExpiry gets share Token expiry duration
// GetShareTokenExpiry 获取分享 Token 过期时间
func (c *AppConfig) GetShareTokenExpiry() time.Duration {
	if expiry, err := util.ParseDuration(c.Security.ShareTokenExpiry); err == nil && expiry > 0 {
		return expiry
	}
	return 30 * 24 * time.Hour
}

// BuildServiceConfig constructs service-layer sub-configs from AppConfig.
// BuildServiceConfig 从 AppConfig 构建服务层子配置快照。
func (c *AppConfig) BuildServiceConfig() (service.UserServiceConfig, service.AppServiceConfig, service.TokenServiceConfig) {
	bindIP := false
	if c.Security.WebGUILoginTokenBindIP != nil {
		bindIP = *c.Security.WebGUILoginTokenBindIP
	}
	var historyKeepVersions *int
	if c.App.HistoryKeepVersions != nil {
		v := *c.App.HistoryKeepVersions
		historyKeepVersions = &v
	}
	var settingHistoryEnabled *bool
	if c.App.SettingHistoryEnabled != nil {
		v := *c.App.SettingHistoryEnabled
		settingHistoryEnabled = &v
	}
	var settingHistoryKeepVersions *int
	if c.App.SettingHistoryKeepVersions != nil {
		v := *c.App.SettingHistoryKeepVersions
		settingHistoryKeepVersions = &v
	}
	var passwordLoginIsEnable *bool
	if c.User.PasswordLoginIsEnable != nil {
		v := *c.User.PasswordLoginIsEnable
		passwordLoginIsEnable = &v
	}
	userCfg := service.UserServiceConfig{
		PasswordLoginIsEnable: passwordLoginIsEnable,
		RegisterIsEnable:      c.User.RegisterIsEnable,
		AdminUID:              c.User.AdminUID,
	}
	tokenCfg := service.TokenServiceConfig{
		WebGUILoginTokenExpiry: c.Security.WebGUILoginTokenExpiry,
		WebGUILoginTokenBindIP: bindIP,
	}
	appCfg := service.AppServiceConfig{
		SoftDeleteRetentionTime:    c.App.SoftDeleteRetentionTime,
		HistoryKeepVersions:        historyKeepVersions,
		SettingHistoryEnabled:      settingHistoryEnabled,
		SettingHistoryKeepVersions: settingHistoryKeepVersions,
		HistorySaveDelay:           c.App.HistorySaveDelay,
		ShareTokenExpiry:        c.Security.ShareTokenExpiry,
		ShortLink: service.ShortLinkServiceConfig{
			BaseURL:  c.ShortLink.BaseURL,
			APIKey:   c.ShortLink.APIKey,
			Password: c.ShortLink.Password,
			Cloaking: c.ShortLink.Cloaking,
		},
	}
	return userCfg, appCfg, tokenCfg
}
