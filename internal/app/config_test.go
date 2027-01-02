package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/pkg/fileurl"
	"github.com/stretchr/testify/require"
)

func TestLoadConfigPreservesExplicitFalseAndEmptyDefaults(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(configPath, []byte(`
app:
  ws-parallel-enabled: false
  ws-check-utf8-enabled: false
  ws-compression-enabled: false
security:
  webgui-login-token-expiry:
  webgui-login-token-bind-ip: false
tracer:
  enabled: false
storage:
  local-fs:
    httpfs-is-enable: false
  aliyun-oss:
    is-enable: false
  aws-s3:
    is-enable:
database:
  auto-migrate: false
user-database:
  auto-migrate: false
`), 0644)
	require.NoError(t, err)

	cfg, _, err := LoadConfig(configPath)
	require.NoError(t, err)

	require.False(t, *cfg.App.WebSocketParallelEnabled)
	require.False(t, *cfg.App.WebSocketCheckUtf8Enabled)
	require.False(t, *cfg.App.WebSocketCompressionEnabled)
	require.False(t, *cfg.Security.WebGUILoginTokenBindIP)
	require.False(t, *cfg.Tracer.Enabled)
	require.False(t, *cfg.Storage.LocalFS.HttpfsIsEnable)
	require.False(t, *cfg.Storage.AliyunOSS.IsEnabled)
	require.False(t, *cfg.Database.AutoMigrate)
	require.False(t, *cfg.UserDatabase.AutoMigrate)

	require.Equal(t, "7d", cfg.Security.WebGUILoginTokenExpiry)
	require.True(t, *cfg.Storage.AwsS3.IsEnabled)
	require.True(t, *cfg.Storage.MinIO.IsEnabled)
}

func TestLoadConfigMCPDisableLocalhostProtection(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(configPath, []byte(`
server:
  mcp-disable-localhost-protection: true
`), 0644)
	require.NoError(t, err)

	cfg, _, err := LoadConfig(configPath)
	require.NoError(t, err)
	require.True(t, cfg.Server.MCPDisableLocalhostProtection)
}

func TestLoadConfigDatabaseTypeDefaultsAndUserDatabaseFallback(t *testing.T) {
	t.Run("only primary postgres configured leaves user-database type empty", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		err := os.WriteFile(configPath, []byte(`
database:
  type: postgres
  host: 127.0.0.1
  port: 5432
  name: fns
`), 0644)
		require.NoError(t, err)

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.Equal(t, "postgres", cfg.Database.Type)
		require.Equal(t, "", cfg.UserDatabase.Type)
	})

	t.Run("omitted primary database type defaults to sqlite while user-database remains empty", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		err := os.WriteFile(configPath, []byte(`{}`), 0644)
		require.NoError(t, err)

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.Equal(t, "sqlite", cfg.Database.Type)
		require.Equal(t, "", cfg.UserDatabase.Type)
	})

	t.Run("explicit user-database type is preserved", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		err := os.WriteFile(configPath, []byte(`
database:
  type: postgres
user-database:
  type: sqlite
`), 0644)
		require.NoError(t, err)

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.Equal(t, "postgres", cfg.Database.Type)
		require.Equal(t, "sqlite", cfg.UserDatabase.Type)
	})
}

func TestLoadConfigGitPrivateNetworkOptions(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(configPath, []byte(`
git:
  allow-private-network: true
  allowed-hosts:
    - git.internal.local
    - 10.0.0.5
`), 0644)
	require.NoError(t, err)

	cfg, _, err := LoadConfig(configPath)
	require.NoError(t, err)
	require.True(t, cfg.Git.AllowPrivateNetwork)
	require.Equal(t, []string{"git.internal.local", "10.0.0.5"}, cfg.Git.AllowedHosts)
}

func TestConfigTokenExpiryFallbacks(t *testing.T) {
	defaultTokenExpiry := 365 * 24 * time.Hour
	defaultShareExpiry := 30 * 24 * time.Hour

	cases := []struct {
		name string
		raw  string
	}{
		{name: "overflow huge days", raw: "106752d"},
		{name: "zero days", raw: "0d"},
		{name: "negative days", raw: "-10d"},
		{name: "invalid format", raw: "not-a-duration"},
		{name: "empty", raw: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &AppConfig{}
			cfg.Security.TokenExpiry = tc.raw
			cfg.Security.ShareTokenExpiry = tc.raw

			require.Equal(t, defaultTokenExpiry, cfg.GetTokenExpiry())
			require.Equal(t, defaultShareExpiry, cfg.GetShareTokenExpiry())
		})
	}

	validCfg := &AppConfig{}
	validCfg.Security.TokenExpiry = "14d"
	validCfg.Security.ShareTokenExpiry = "7d"
	require.Equal(t, 14*24*time.Hour, validCfg.GetTokenExpiry())
	require.Equal(t, 7*24*time.Hour, validCfg.GetShareTokenExpiry())
}

func TestLoadConfigHttpfsIsEnableDefaultsFalseAndRespectsTrue(t *testing.T) {
	defaultPath := filepath.Join(t.TempDir(), "default.yaml")
	require.NoError(t, os.WriteFile(defaultPath, []byte("{}\n"), 0644))

	defaultCfg, _, err := LoadConfig(defaultPath)
	require.NoError(t, err)
	require.NotNil(t, defaultCfg.Storage.LocalFS.HttpfsIsEnable)
	require.False(t, *defaultCfg.Storage.LocalFS.HttpfsIsEnable)

	enabledPath := filepath.Join(t.TempDir(), "enabled.yaml")
	require.NoError(t, os.WriteFile(enabledPath, []byte("storage:\n  local-fs:\n    httpfs-is-enable: true\n"), 0644))

	enabledCfg, _, err := LoadConfig(enabledPath)
	require.NoError(t, err)
	require.NotNil(t, enabledCfg.Storage.LocalFS.HttpfsIsEnable)
	require.True(t, *enabledCfg.Storage.LocalFS.HttpfsIsEnable)
}

func TestLoadConfigPullSourceDefaultsToAlteredAndPreservesExplicitModes(t *testing.T) {
	t.Run("omitted pull-source defaults to altered", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configPath, []byte("{}\n"), 0644))

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.Equal(t, fileurl.SourceAltered, cfg.App.PullSource)

		sel := fileurl.NewSourceSelector(cfg.App.PullSource)
		require.Equal(t, fileurl.SourceAltered, sel.Mode())
		require.True(t, sel.IsGitHub())
	})

	t.Run("empty pull-source defaults to altered", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configPath, []byte("app:\n  pull-source: \"\"\n"), 0644))

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.Equal(t, fileurl.SourceAltered, cfg.App.PullSource)
	})

	t.Run("sample config.yaml defaults to altered", func(t *testing.T) {
		cfg, _, err := LoadConfig("../../config/config.yaml")
		require.NoError(t, err)
		require.Equal(t, fileurl.SourceAltered, cfg.App.PullSource)
	})

	for _, tc := range []struct {
		mode        string
		checkGitHub bool
		wantGitHub  bool
	}{
		{mode: fileurl.SourceAltered, checkGitHub: true, wantGitHub: true},
		{mode: fileurl.SourceAuto, checkGitHub: false},
		{mode: fileurl.SourceGitHub, checkGitHub: true, wantGitHub: true},
		{mode: fileurl.SourceCNB, checkGitHub: true, wantGitHub: false},
	} {
		t.Run("explicit "+tc.mode+" is preserved", func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(configPath, []byte("app:\n  pull-source: "+tc.mode+"\n"), 0644))

			cfg, _, err := LoadConfig(configPath)
			require.NoError(t, err)
			require.Equal(t, tc.mode, cfg.App.PullSource)

			sel := fileurl.NewSourceSelector(cfg.App.PullSource)
			require.Equal(t, tc.mode, sel.Mode())
			if tc.checkGitHub {
				require.Equal(t, tc.wantGitHub, sel.IsGitHub())
			}
		})
	}
}

func TestLoadConfigPasswordLoginDefaultsAndExplicitFalse(t *testing.T) {
	t.Run("omitted password-login-is-enable defaults to true", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configPath, []byte("{}\n"), 0644))

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.NotNil(t, cfg.User.PasswordLoginIsEnable)
		require.True(t, *cfg.User.PasswordLoginIsEnable)
		require.True(t, cfg.User.PasswordLoginEnabled())
	})

	t.Run("explicit false is preserved across defaults.Set", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configPath, []byte("user:\n  password-login-is-enable: false\n"), 0644))

		cfg, _, err := LoadConfig(configPath)
		require.NoError(t, err)
		require.NotNil(t, cfg.User.PasswordLoginIsEnable)
		require.False(t, *cfg.User.PasswordLoginIsEnable)
		require.False(t, cfg.User.PasswordLoginEnabled())

		userCfg, _, _ := cfg.BuildServiceConfig()
		require.NotNil(t, userCfg.PasswordLoginIsEnable)
		require.False(t, userCfg.PasswordLoginEnabled())
	})

	t.Run("sample config.yaml defaults password-login-is-enable to true", func(t *testing.T) {
		cfg, _, err := LoadConfig("../../config/config.yaml")
		require.NoError(t, err)
		require.True(t, cfg.User.PasswordLoginEnabled())
	})
}

func TestExperimentalProtocolPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, test := range []struct {
		config        string
		floor         int
		minClient     string
		expectInvalid bool
	}{
		{"server: {}", 3, config.DefaultMinClientVersion, false},
		{"server: {min-protocol-version: 5}", 5, config.DefaultMinClientVersion, false},
		{"server: {min-client-version: \"3.3.333\"}", 3, config.DefaultMinClientVersion, false},
		{"server: {min-client-version: \"4.1.0\"}", 3, "4.1.0", false},
		{"server: {min-client-version: \"v4.2.3\"}", 3, "4.2.3", false},
		{"server: {min-client-version: \"not-a-semver\"}", 3, config.DefaultMinClientVersion, false},
		{"server: {enable-commit-protocol: false}", 0, "", true},
	} {
		require.NoError(t, os.WriteFile(path, []byte(test.config), 0600))
		cfg, _, err := LoadConfig(path)
		if test.expectInvalid {
			require.ErrorContains(t, err, "enable-commit-protocol")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, test.floor, cfg.Server.ProtocolFloor())
		require.Equal(t, test.minClient, cfg.Server.EffectiveMinClientVersion())
		require.True(t, cfg.Server.NoteCommitEnabled())
		require.True(t, cfg.Server.ResourceCommitEnabled())
		require.True(t, cfg.Server.CommitProtocolEnabled())
		require.True(t, cfg.Server.NoteCommitRequired())
		require.True(t, cfg.Server.ResourceCommitRequired())
		require.False(t, cfg.Server.RequireNoteCommit)
		require.False(t, cfg.Server.RequireResourceCommit)
	}

	// Direct App construction without LoadConfig must also enforce strict pv3 commit-only policy and built-in client floor.
	directApp := NewTestApp(&Services{})
	policy := directApp.SyncProtocolPolicy()
	require.True(t, policy.NoteCommitEnabled)
	require.True(t, policy.ResourceCommitEnabled)
	require.True(t, policy.RequireNoteCommit)
	require.True(t, policy.RequireResourceCommit)
	require.Equal(t, 3, policy.MinProtocolVersion)
	require.Equal(t, config.DefaultMinClientVersion, policy.MinClientVersion)
}
