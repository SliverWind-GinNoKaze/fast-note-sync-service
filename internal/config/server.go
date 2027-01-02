package config

import (
	"strings"

	"golang.org/x/mod/semver"
)

// DefaultMinClientVersion is the built-in minimum sync plugin semver for 4.0.0 strict servers.
// Earlier 3.x clients (even with pv=3) do not implement the 4.0.0 pull-only / strict commit contract.
const DefaultMinClientVersion = "4.0.0"

// ServerConfig server configuration
// ServerConfig 服务器配置
type ServerConfig struct {
	// EnableCommitProtocol is retained for YAML backward compatibility with earlier releases.
	// Explicit false is rejected at startup because this server only serves strict pv3 conditional commits.
	EnableCommitProtocol *bool `yaml:"enable-commit-protocol"`
	// RequireNoteCommit is retained for YAML backward compatibility with earlier releases.
	RequireNoteCommit bool `yaml:"require-note-commit"`
	// RequireResourceCommit is retained for YAML backward compatibility with earlier releases.
	RequireResourceCommit bool `yaml:"require-resource-commit"`
	// MinClientVersion enforces a minimum plugin semver before any WS sync or write.
	// EffectiveMinClientVersion floors empty or older values at DefaultMinClientVersion ("4.0.0")
	// while allowing administrators to raise the floor higher (e.g. "4.1.0").
	MinClientVersion string `yaml:"min-client-version"`
	// MinProtocolVersion enforces a minimum WS handshake protocol version (pv, floor >= 3) before any sync or write.
	MinProtocolVersion int `yaml:"min-protocol-version"`
	// OperationReceiptRetentionTime controls how long committed operation receipts are retained before GC (e.g. "30d").
	OperationReceiptRetentionTime string `yaml:"operation-receipt-retention-time" default:"30d"`
	// RunMode run mode
	// RunMode 运行模式
	RunMode string `yaml:"run-mode" default:"release"`
	// HttpPort HTTP port
	// HttpPort HTTP 端口
	HttpPort string `yaml:"http-port" default:":9000"`
	// ReadTimeout read timeout (seconds)
	// ReadTimeout 读取超时（秒）
	ReadTimeout int `yaml:"read-timeout" default:"60"`
	// WriteTimeout write timeout (seconds)
	// WriteTimeout 写入超时（秒）
	WriteTimeout int `yaml:"write-timeout" default:"60"`
	// PrivateHttpListen private HTTP listen address
	// PrivateHttpListen 私有 HTTP 监听地址
	PrivateHttpListen string `yaml:"private-http-listen"`
	// WebGuiPort independent WebGUI port
	// WebGuiPort 独立 Web 界面端口
	WebGuiPort string `yaml:"webgui-port"`
	// SharePort independent share page port
	// SharePort 独立分享页面端口
	SharePort string `yaml:"share-port"`
	// ExtApiUrl external API URL
	// ExtApiUrl external API URL
	// ExtApiUrl 外部访问 API 的地址
	ExtApiUrl          string   `yaml:"ext-api-url"`
	CORSAllowedOrigins []string `yaml:"cors-allowed-origins"` // CORSAllowedOrigins allowed origins for CORS / CORSAllowedOrigins 跨域允许源白名单
	TrustedProxies     []string `yaml:"trusted-proxies"`      // TrustedProxies trusted proxies IP/CIDR list / TrustedProxies 可信代理 IP/CIDR 列表

	// ShareBaseUrl external share page base URL
	// ShareBaseUrl 外部分享页面基础 URL
	ShareBaseUrl string `yaml:"share-base-url"`
	// MCPSSEPingInterval MCP SSE ping interval (seconds)
	// MCPSSEPingInterval MCP SSE 保活心跳间隔（秒）
	MCPSSEPingInterval int `yaml:"mcp-sse-ping-interval" default:"30"`
	// MCPDisableLocalhostProtection disables MCP DNS rebinding protection for trusted loopback proxies
	// MCPDisableLocalhostProtection 为可信的本机反向代理关闭 MCP DNS 重绑定保护
	MCPDisableLocalhostProtection bool `yaml:"mcp-disable-localhost-protection"`
	// CustomResponseHeaders custom response headers for all requests
	// CustomResponseHeaders 所有请求的自定义响应头
	CustomResponseHeaders map[string]string `yaml:"custom-response-headers"` // Custom response headers mapped to string
}

// NoteCommitEnabled reports whether vNext note commit actions are accepted on this server.
func (c ServerConfig) NoteCommitEnabled() bool { return true }

// ResourceCommitEnabled reports whether vNext setting/file/folder commit actions are accepted on this server.
func (c ServerConfig) ResourceCommitEnabled() bool { return true }

// CommitProtocolEnabled reports whether any vNext commit protocol domain is enabled.
func (c ServerConfig) CommitProtocolEnabled() bool { return true }

// NoteCommitRequired reports whether legacy WS note write actions are rejected in favor of conditional commits.
func (c ServerConfig) NoteCommitRequired() bool { return true }

// ResourceCommitRequired reports whether legacy WS resource write actions are rejected in favor of conditional commits.
func (c ServerConfig) ResourceCommitRequired() bool { return true }

// ProtocolFloor returns the effective minimum WS protocol version (always at least 3).
func (c ServerConfig) ProtocolFloor() int { return max(3, c.MinProtocolVersion) }

// EffectiveMinClientVersion returns the effective minimum sync plugin semver
// (always at least DefaultMinClientVersion "4.0.0", allowing higher administrator overrides).
func (c ServerConfig) EffectiveMinClientVersion() string {
	const floor = "v" + DefaultMinClientVersion
	v := strings.TrimSpace(c.MinClientVersion)
	if v != "" {
		if strings.HasPrefix(v, "V") {
			v = "v" + v[1:]
		} else if !strings.HasPrefix(v, "v") {
			v = "v" + v
		}
		if semver.IsValid(v) && semver.Compare(v, floor) > 0 {
			return strings.TrimPrefix(v, "v")
		}
	}
	return DefaultMinClientVersion
}
