package config

// GitConfig Git commit configuration
// GitConfig Git 提交配置
type GitConfig struct {
	// Name author name for git commit
	// Name git 提交的作者名称
	Name string `yaml:"name" default:"FNS Service"`
	// Email author email for git commit
	// Email git 提交的作者邮箱
	Email string `yaml:"email" default:"fns@email.com"`
	// AllowPrivateNetwork whether to allow git sync to private/internal network addresses
	// AllowPrivateNetwork 是否允许向内网/私有网络地址执行 Git 同步
	AllowPrivateNetwork bool `yaml:"allow-private-network"`
	// AllowedHosts explicit whitelist of allowed git hostnames
	// AllowedHosts 允许的 Git 主机白名单
	AllowedHosts []string `yaml:"allowed-hosts"`
}
