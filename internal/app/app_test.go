package app

import (
	"context"
	"embed"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/dao"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestApp_GetSupportRecordsReturnsIsolatedCopy(t *testing.T) {
	a := &App{
		Infra: &Infra{
			logger: zap.NewNop(),
		},
	}
	a.UpdateSupportRecords("en", []pkgapp.SupportRecord{
		{Name: "Alice", Amount: "10", Unit: "CNY", Time: time.Now().Format("2006/01/02 15:04:05")},
	})

	// Mutating the returned map and slice must not affect internal state
	snapshot := a.GetSupportRecords()
	snapshot["en"][0].Name = "Tampered"
	snapshot["evil"] = []pkgapp.SupportRecord{{Name: "Mallory"}}

	fresh := a.GetSupportRecords()
	require.Equal(t, "Alice", fresh["en"][0].Name)
	_, hasEvil := fresh["evil"]
	require.False(t, hasEvil)

	// Concurrent reads and writes must be race-free
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				m := a.GetSupportRecords()
				for k, v := range m {
					_ = k
					_ = len(v)
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				a.UpdateSupportRecords("en", []pkgapp.SupportRecord{
					{Name: "Bob", Amount: "20", Unit: "CNY", Time: time.Now().Format("2006/01/02 15:04:05")},
				})
			}
		}()
	}
	wg.Wait()
}

func TestApp_GetSupportRecordsPage_Amount6MWindow(t *testing.T) {
	a := &App{
		Infra: &Infra{
			logger: zap.NewNop(),
		},
	}
	now := time.Now()
	recent2m := now.AddDate(0, -2, 0).Format("2006/01/02 15:04:05")
	within6m := now.AddDate(0, -4, -15).Format("2006/01/02 15:04:05")
	older7m := now.AddDate(0, -7, 0).Format("2006/01/02 15:04:05")

	a.UpdateSupportRecords("en", []pkgapp.SupportRecord{
		{Name: "Recent2M", Amount: "10", Unit: "CNY", Time: recent2m},
		{Name: "Within6M", Amount: "50", Unit: "CNY", Time: within6m},
		{Name: "Older7M", Amount: "100", Unit: "CNY", Time: older7m},
	})

	recs3m, total3m := a.GetSupportRecordsPage("en", "amount_3m", "desc", 1, 10)
	require.Equal(t, 1, total3m)
	require.Len(t, recs3m, 1)
	require.Equal(t, "Recent2M", recs3m[0].Name)

	recs6m, total6m := a.GetSupportRecordsPage("en", "amount_6m", "desc", 1, 10)
	require.Equal(t, 2, total6m)
	require.Len(t, recs6m, 2)
	require.Equal(t, "Within6M", recs6m[0].Name)
	require.Equal(t, "Recent2M", recs6m[1].Name)
}

func TestApp_ConcurrentSetAndGetWSS(t *testing.T) {
	a := &App{
		Infra: &Infra{
			config: &AppConfig{},
			logger: zap.NewNop(),
		},
	}

	wss1 := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, a)
	wss2 := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, a)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if (id+j)%2 == 0 {
					a.SetWSS(wss1)
				} else {
					a.SetWSS(wss2)
				}
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = a.GetWSS()
				a.BroadcastClientInfo()
			}
		}()
	}
	wg.Wait()
	require.NotNil(t, a.GetWSS())
}

func TestApp_SyncServiceConfig_PropagatesToLiveServices(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll("storage/database", 0755))

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`
user:
  register-is-enable: true
  admin-uid: 0
app:
  fts-bleve-enabled: false
  soft-delete-retention-time: "90d"
  history-keep-versions: 100
  history-save-delay: "10s"
security:
  auth-token-key: "test-auth-key"
  share-token-key: "test-share-key"
  share-token-expiry: "30d"
  webgui-login-token-expiry: "7d"
  webgui-login-token-bind-ip: true
database:
  type: sqlite
  path: storage/database/db.sqlite3
  enable-write-queue: true
`), 0644))

	cfg, _, err := LoadConfig(cfgPath)
	require.NoError(t, err)
	db, err := dao.NewEngine(cfg.Database, zap.NewNop())
	require.NoError(t, err)

	var emptyFS embed.FS
	a, err := NewApp(cfg, zap.NewNop(), db, emptyFS)
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })

	ctx := context.Background()

	// 1. Initially registerIsEnable=true, adminUid=0 with 0 users -> open.
	require.True(t, a.UserService.IsRegisterEnabled(ctx))

	// Register user 1 -> with adminUid=0, registration closes immediately.
	u1, err := a.UserService.Register(ctx, &dto.UserCreateRequest{
		Email:           "u1@example.com",
		Username:        "user1",
		Password:        "SecretPass123!",
		ConfirmPassword: "SecretPass123!",
	}, "127.0.0.1", "web", "ua")
	require.NoError(t, err)
	require.Equal(t, int64(1), u1.UID)
	require.False(t, a.UserService.IsRegisterEnabled(ctx))

	// Second user is rejected while adminUid=0.
	_, err = a.UserService.Register(ctx, &dto.UserCreateRequest{
		Email:           "u2@example.com",
		Username:        "user2",
		Password:        "SecretPass123!",
		ConfirmPassword: "SecretPass123!",
	}, "127.0.0.1", "web", "ua")
	require.ErrorIs(t, err, code.ErrorUserRegisterIsDisable)

	// 2. Hot-reload: set adminUid=1, registerIsEnable=true, and updated token/history/share settings.
	a.LockConfig()
	cfg.User.AdminUID = 1
	cfg.User.RegisterIsEnable = true
	cfg.App.SoftDeleteRetentionTime = "14d"
	cfg.App.HistoryKeepVersions = util.Ptr(250)
	cfg.App.HistorySaveDelay = "30s"
	cfg.Security.ShareTokenExpiry = "12h"
	cfg.Security.WebGUILoginTokenExpiry = "48h"
	cfg.Security.WebGUILoginTokenBindIP = util.Ptr(false)
	a.SyncServiceConfigLocked()
	a.UnlockConfig()

	// UserService immediately sees open registration without restart, and user 2 can register.
	require.True(t, a.UserService.IsRegisterEnabled(ctx))
	u2, err := a.UserService.Register(ctx, &dto.UserCreateRequest{
		Email:           "u2@example.com",
		Username:        "user2",
		Password:        "SecretPass123!",
		ConfirmPassword: "SecretPass123!",
	}, "127.0.0.1", "web", "ua")
	require.NoError(t, err)
	require.Equal(t, int64(2), u2.UID)

	// TokenService immediately sees updated expiry (48h) and bindIP=false.
	tok, _, err := a.TokenService.CreateForLogin(ctx, u1.UID, "web", "198.51.100.5", "ua")
	require.NoError(t, err)
	require.Empty(t, tok.BoundIP)
	require.InDelta(t, (48 * time.Hour).Seconds(), time.Until(tok.ExpiredAt).Seconds(), 10)

	// TokenManager immediately sees updated ShareTokenExpiry (12h).
	shareTok, err := a.TokenManager.ShareGenerate(99, u1.UID, map[string][]string{"note": {"1"}})
	require.NoError(t, err)
	parsedShare, err := a.TokenManager.ShareParse(shareTok)
	require.NoError(t, err)
	require.InDelta(t, (12 * time.Hour).Seconds(), time.Until(parsedShare.ExpiresAt).Seconds(), 10)

	// 3. Hot-reload: toggle registerIsEnable=false -> immediately blocks user 3 without restart.
	a.LockConfig()
	cfg.User.RegisterIsEnable = false
	a.SyncServiceConfigLocked()
	a.UnlockConfig()

	require.False(t, a.UserService.IsRegisterEnabled(ctx))
	_, err = a.UserService.Register(ctx, &dto.UserCreateRequest{
		Email:           "u3@example.com",
		Username:        "user3",
		Password:        "SecretPass123!",
		ConfirmPassword: "SecretPass123!",
	}, "127.0.0.1", "web", "ua")
	require.ErrorIs(t, err, code.ErrorUserRegisterIsDisable)
}
