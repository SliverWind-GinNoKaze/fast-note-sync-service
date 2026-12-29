package api_router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func newAdminTestContext(method, url, body string, uid int64) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, url, nil)
	}

	c, _ := gin.CreateTestContext(w)
	c.Request = req
	if uid > 0 {
		c.Set("user_token", &pkgapp.UserEntity{UID: uid})
	}
	return c, w
}

func newTestAdminHandler() (*AdminControlHandler, *app.App, *mocks.MockUserService) {
	mockUserSvc := new(mocks.MockUserService)
	svcs := &app.Services{
		UserService: mockUserSvc,
	}
	testApp := app.NewTestApp(svcs)
	// Set mock config values
	cfg := testApp.Config()
	cfg.User.AdminUID = 1
	cfg.WebGUI.FontSet = "Inter"

	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	return NewAdminControlHandler(testApp, wss), testApp, mockUserSvc
}

func TestAdminControlHandler_Config_Success(t *testing.T) {
	handler, _, mockUserSvc := newTestAdminHandler()
	c, w := newAdminTestContext("GET", "/api/webgui/config", "", 0)

	mockUserSvc.On("IsRegisterEnabled", mock.Anything).Return(true)

	handler.Config(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())

	var resp struct {
		Data dto.AdminWebGUIConfig `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	assert.Equal(t, "Inter", resp.Data.FontSet)
	assert.True(t, resp.Data.RegisterIsEnable)

	mockUserSvc.AssertExpectations(t)
}

func TestAdminControlHandler_Config_RegisterDisabled(t *testing.T) {
	handler, _, mockUserSvc := newTestAdminHandler()
	c, w := newAdminTestContext("GET", "/api/webgui/config", "", 0)

	mockUserSvc.On("IsRegisterEnabled", mock.Anything).Return(false)

	handler.Config(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())

	var resp struct {
		Data dto.AdminWebGUIConfig `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	assert.False(t, resp.Data.RegisterIsEnable)

	mockUserSvc.AssertExpectations(t)
}

func TestAdminControlHandler_GetConfig_Success(t *testing.T) {
	handler, _, _ := newTestAdminHandler()
	c, w := newAdminTestContext("GET", "/api/admin/config", "", 1) // UID 1 is admin

	handler.GetConfig(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
}

func TestAdminControlHandler_GetConfig_Forbidden(t *testing.T) {
	handler, _, _ := newTestAdminHandler()
	c, w := newAdminTestContext("GET", "/api/admin/config", "", 2) // UID 2 is not admin

	handler.GetConfig(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.ErrorUserIsNotAdmin.Code())
}

func TestAdminControlHandler_GetSystemInfo_Success(t *testing.T) {
	handler, _, _ := newTestAdminHandler()
	c, w := newAdminTestContext("GET", "/api/admin/system/info", "", 1)

	handler.GetSystemInfo(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	assert.Contains(t, w.Body.String(), `"uptime"`)
}

func TestAdminControlHandler_GC_Success(t *testing.T) {
	handler, _, _ := newTestAdminHandler()
	c, w := newAdminTestContext("GET", "/api/admin/gc", "", 1)

	handler.GC(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	assert.Contains(t, w.Body.String(), "Manual GC completed")
}

func TestAdminControlHandler_Upgrade_InvalidVersion(t *testing.T) {
	handler, _, _ := newTestAdminHandler()
	// Test with invalid version format
	c, w := newAdminTestContext("GET", "/api/admin/upgrade?version=../../invalid", "", 1)

	handler.Upgrade(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.ErrorInvalidParams.Code())
	assert.Contains(t, w.Body.String(), "invalid version format")
}

func TestAdminControlHandler_GetConfig_WithSecurityFields(t *testing.T) {
	handler, testApp, _ := newTestAdminHandler()
	cfg := testApp.Config()
	cfg.Security.WebGUILoginTokenExpiry = "14d"
	bindIP := false
	cfg.Security.WebGUILoginTokenBindIP = &bindIP
	cfg.Server.CustomResponseHeaders = map[string]string{
		"X-Test-Get": "GetValue",
	}

	c, w := newAdminTestContext("GET", "/api/admin/config", "", 1)
	handler.GetConfig(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())

	var resp struct {
		Data dto.AdminConfig `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	assert.Equal(t, "14d", *resp.Data.WebGUILoginTokenExpiry)
	assert.Equal(t, false, *resp.Data.WebGUILoginTokenBindIP)
	assert.NotNil(t, resp.Data.CustomResponseHeaders)
	assert.Equal(t, "GetValue", (*resp.Data.CustomResponseHeaders)["X-Test-Get"])
}

func TestAdminControlHandler_UpdateConfig_Success(t *testing.T) {
	handler, testApp, _ := newTestAdminHandler()
	cfg := testApp.Config()

	// Create mock config file for Save() to succeed
	tempFile, err := os.CreateTemp("", "config_test_*.yaml")
	assert.NoError(t, err)
	defer os.Remove(tempFile.Name())
	cfg.File = tempFile.Name()

	reqBody := `{"webguiLoginTokenExpiry":"30d","webguiLoginTokenBindIp":false,"customResponseHeaders":{"X-Test-Update":"UpdateValue"}}`
	c, w := newAdminTestContext("POST", "/api/admin/config", reqBody, 1)

	handler.UpdateConfig(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	assert.Equal(t, "30d", cfg.Security.WebGUILoginTokenExpiry)
	assert.Equal(t, false, *cfg.Security.WebGUILoginTokenBindIP)
	assert.Equal(t, "UpdateValue", cfg.Server.CustomResponseHeaders["X-Test-Update"])
}

func TestAdminControlHandler_UpdateConfig_InvalidExpiry(t *testing.T) {
	handler, _, _ := newTestAdminHandler()

	reqBody := `{"webguiLoginTokenExpiry":"invalid_duration"}`
	c, w := newAdminTestContext("POST", "/api/admin/config", reqBody, 1)

	handler.UpdateConfig(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.ErrorInvalidParams.Code())
	assert.Contains(t, w.Body.String(), "webguiLoginTokenExpiry format invalid")
}

func TestAdminControlHandler_UpdateConfig_RejectsInvalidTokenAndShareExpiry(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantMsg string
	}{
		{
			name:    "overflow tokenExpiry",
			body:    `{"tokenExpiry":"999999999d"}`,
			wantMsg: "tokenExpiry format invalid",
		},
		{
			name:    "negative tokenExpiry",
			body:    `{"tokenExpiry":"-10d"}`,
			wantMsg: "tokenExpiry format invalid",
		},
		{
			name:    "zero tokenExpiry",
			body:    `{"tokenExpiry":"0d"}`,
			wantMsg: "tokenExpiry format invalid",
		},
		{
			name:    "garbage tokenExpiry",
			body:    `{"tokenExpiry":"not-a-duration"}`,
			wantMsg: "tokenExpiry format invalid",
		},
		{
			name:    "overflow shareTokenExpiry",
			body:    `{"shareTokenExpiry":"999999999d"}`,
			wantMsg: "shareTokenExpiry format invalid",
		},
		{
			name:    "negative shareTokenExpiry",
			body:    `{"shareTokenExpiry":"-5h"}`,
			wantMsg: "shareTokenExpiry format invalid",
		},
		{
			name:    "zero shareTokenExpiry",
			body:    `{"shareTokenExpiry":"0"}`,
			wantMsg: "shareTokenExpiry format invalid",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, _, _ := newTestAdminHandler()
			c, w := newAdminTestContext("POST", "/api/admin/config", tc.body, 1)
			handler.UpdateConfig(c)
			assert.Equal(t, http.StatusOK, w.Code)
			assertResponseCode(t, w, code.ErrorInvalidParams.Code())
			assert.Contains(t, w.Body.String(), tc.wantMsg)
		})
	}
}

type stubHotReloadUserRepo struct {
	domain.UserRepository
	mu   sync.RWMutex
	uids []int64
}

func (r *stubHotReloadUserRepo) GetAllUIDs(_ context.Context) ([]int64, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]int64, len(r.uids))
	copy(out, r.uids)
	return out, nil
}

func (r *stubHotReloadUserRepo) setUIDs(uids []int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uids = uids
}

type stubHotReloadAuthTokenRepo struct {
	domain.AuthTokenRepository
	nextID atomic.Int64
}

func (r *stubHotReloadAuthTokenRepo) Create(_ context.Context, token *domain.AuthToken) (*domain.AuthToken, error) {
	cp := *token
	cp.ID = r.nextID.Add(1)
	return &cp, nil
}

func (r *stubHotReloadAuthTokenRepo) UpdateTokenString(_ context.Context, _ int64, _ string) error {
	return nil
}

func TestAdminControlHandler_UpdateConfig_HotReloadsRegistrationAndServices(t *testing.T) {
	userRepo := &stubHotReloadUserRepo{}
	tokenRepo := &stubHotReloadAuthTokenRepo{}
	tm := pkgapp.NewTokenManager(pkgapp.TokenConfig{
		SecretKey:     "test-secret",
		ShareTokenKey: "test-share-secret",
		Expiry:        365 * 24 * time.Hour,
		ShareExpiry:   30 * 24 * time.Hour,
	})

	svcCfg := &service.ServiceConfig{
		User: service.UserServiceConfig{
			RegisterIsEnable: true,
			AdminUID:         0,
		},
		Token: service.TokenServiceConfig{
			WebGUILoginTokenExpiry: "7d",
			WebGUILoginTokenBindIP: true,
		},
		App: service.AppServiceConfig{
			SoftDeleteRetentionTime: "90d",
			HistoryKeepVersions:     util.Ptr(100),
			HistorySaveDelay:        "10s",
			ShareTokenExpiry:        "30d",
		},
	}

	tokenSvc := service.NewTokenService(tokenRepo, nil, tm, zap.NewNop(), svcCfg.Token)
	tokenSvc.(service.ServiceConfigBinder).SetServiceConfig(svcCfg)
	userSvc := service.NewUserService(userRepo, tm, tokenSvc, zap.NewNop(), svcCfg)

	testApp := app.NewTestApp(&app.Services{
		UserService:   userSvc,
		TokenService:  tokenSvc,
		ServiceConfig: svcCfg,
	})
	testApp.Infra.TokenManager = tm
	cfg := testApp.Config()
	cfg.File = filepath.Join(t.TempDir(), "config.yaml")
	cfg.User.RegisterIsEnable = true
	cfg.User.AdminUID = 0
	cfg.Security.WebGUILoginTokenExpiry = "7d"
	cfg.Security.WebGUILoginTokenBindIP = util.Ptr(true)
	cfg.App.SoftDeleteRetentionTime = "90d"
	cfg.App.HistoryKeepVersions = util.Ptr(100)
	cfg.App.HistorySaveDelay = "10s"
	cfg.Security.ShareTokenExpiry = "30d"

	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	handler := NewAdminControlHandler(testApp, wss)

	queryWebGUIRegister := func() bool {
		c, w := newAdminTestContext("GET", "/api/webgui/config", "", 0)
		handler.Config(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct {
			Data dto.AdminWebGUIConfig `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp.Data.RegisterIsEnable
	}

	// 1. With registerIsEnable=true, adminUid=0 and 0 users, registration is open.
	require.True(t, queryWebGUIRegister())

	// 2. Once user 1 registers, adminUid=0 closes registration automatically.
	userRepo.setUIDs([]int64{1})
	require.False(t, queryWebGUIRegister())
	require.False(t, userSvc.IsRegisterEnabled(context.Background()))

	// 3. Admin updates adminUid=1, registerIsEnable=true and runtime service settings via POST /api/admin/config.
	updateBody := `{
		"adminUid": 1,
		"registerIsEnable": true,
		"softDeleteRetentionTime": "14d",
		"historyKeepVersions": 200,
		"settingHistoryEnabled": false,
		"settingHistoryKeepVersions": 8,
		"historySaveDelay": "20s",
		"shareTokenExpiry": "15d",
		"webguiLoginTokenExpiry": "48h",
		"webguiLoginTokenBindIp": false
	}`
	cUpd, wUpd := newAdminTestContext("POST", "/api/admin/config", updateBody, 1)
	handler.UpdateConfig(cUpd)
	require.Equal(t, http.StatusOK, wUpd.Code)
	assertResponseCode(t, wUpd, code.Success.Code())

	// Registration immediately opens without restart.
	require.True(t, queryWebGUIRegister())
	require.True(t, userSvc.IsRegisterEnabled(context.Background()))

	// Running ServiceConfig and TokenService immediately observe updated values.
	appCfg := svcCfg.AppConfig()
	assert.Equal(t, "14d", appCfg.SoftDeleteRetentionTime)
	require.NotNil(t, appCfg.HistoryKeepVersions)
	assert.Equal(t, 200, *appCfg.HistoryKeepVersions)
	require.NotNil(t, appCfg.SettingHistoryEnabled)
	assert.False(t, *appCfg.SettingHistoryEnabled)
	require.NotNil(t, appCfg.SettingHistoryKeepVersions)
	assert.Equal(t, 8, *appCfg.SettingHistoryKeepVersions)
	assert.Equal(t, "20s", appCfg.HistorySaveDelay)
	assert.Equal(t, "15d", appCfg.ShareTokenExpiry)

	tok, _, err := tokenSvc.CreateForLogin(context.Background(), 1, "web", "203.0.113.10", "ua")
	require.NoError(t, err)
	assert.Empty(t, tok.BoundIP, "webguiLoginTokenBindIp=false must take effect immediately")
	assert.InDelta(t, (48 * time.Hour).Seconds(), time.Until(tok.ExpiredAt).Seconds(), 10)

	// 4. Toggling registerIsEnable=false immediately closes registration without restart.
	cClose, wClose := newAdminTestContext("POST", "/api/admin/config", `{"registerIsEnable":false}`, 1)
	handler.UpdateConfig(cClose)
	require.Equal(t, http.StatusOK, wClose.Code)
	assertResponseCode(t, wClose, code.Success.Code())
	require.False(t, queryWebGUIRegister())
	require.False(t, userSvc.IsRegisterEnabled(context.Background()))

	// 5. Concurrent reads and writes under -race must be completely race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				body := `{"registerIsEnable":true,"webguiLoginTokenExpiry":"24h","webguiLoginTokenBindIp":true}`
				if (id+j)%2 == 0 {
					body = `{"registerIsEnable":false,"webguiLoginTokenExpiry":"48h","webguiLoginTokenBindIp":false}`
				}
				c, _ := newAdminTestContext("POST", "/api/admin/config", body, 1)
				handler.UpdateConfig(c)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				_ = userSvc.IsRegisterEnabled(context.Background())
				_, _, _ = tokenSvc.CreateForLogin(context.Background(), 1, "web", "127.0.0.1", "ua")
				c1, _ := newAdminTestContext("GET", "/api/webgui/config", "", 0)
				handler.Config(c1)
				c2, _ := newAdminTestContext("GET", "/api/admin/config", "", 1)
				handler.GetConfig(c2)
			}
		}()
	}
	wg.Wait()
}

func TestAdminControlHandler_PasswordLoginHotReloadAndEnforcement(t *testing.T) {
	userRepo := &stubHotReloadUserRepo{}
	svcCfg := &service.ServiceConfig{
		User: service.UserServiceConfig{
			PasswordLoginIsEnable: util.Ptr(true),
			RegisterIsEnable:      true,
			AdminUID:              1,
		},
	}
	userSvc := service.NewUserService(userRepo, nil, nil, zap.NewNop(), svcCfg)

	testApp := app.NewTestApp(&app.Services{
		UserService:   userSvc,
		ServiceConfig: svcCfg,
	})
	cfg := testApp.Config()
	cfg.File = filepath.Join(t.TempDir(), "config.yaml")
	cfg.User.PasswordLoginIsEnable = util.Ptr(true)
	cfg.User.RegisterIsEnable = true
	cfg.User.AdminUID = 1

	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	adminHandler := NewAdminControlHandler(testApp, wss)
	userHandler := NewUserHandler(testApp)

	readWebGUIConfig := func() dto.AdminWebGUIConfig {
		c, w := newAdminTestContext("GET", "/api/webgui/config", "", 0)
		adminHandler.Config(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct {
			Data dto.AdminWebGUIConfig `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp.Data
	}

	readAdminConfig := func() dto.AdminConfig {
		c, w := newAdminTestContext("GET", "/api/admin/config", "", 1)
		adminHandler.GetConfig(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct {
			Data dto.AdminConfig `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp.Data
	}

	// Initially enabled in both /api/webgui/config and /api/admin/config
	webCfg := readWebGUIConfig()
	assert.True(t, webCfg.PasswordLoginIsEnable)
	assert.True(t, webCfg.RegisterIsEnable)
	adminCfg := readAdminConfig()
	require.NotNil(t, adminCfg.PasswordLoginIsEnable)
	assert.True(t, *adminCfg.PasswordLoginIsEnable)

	// Disable password login via POST /api/admin/config -> takes effect immediately without restart
	cDis, wDis := newAdminTestContext("POST", "/api/admin/config", `{"passwordLoginIsEnable":false}`, 1)
	adminHandler.UpdateConfig(cDis)
	require.Equal(t, http.StatusOK, wDis.Code)
	assertResponseCode(t, wDis, code.Success.Code())

	webCfg = readWebGUIConfig()
	assert.False(t, webCfg.PasswordLoginIsEnable)
	assert.False(t, webCfg.RegisterIsEnable, "registerIsEnable must become false when password login is disabled")
	adminCfg = readAdminConfig()
	require.NotNil(t, adminCfg.PasswordLoginIsEnable)
	assert.False(t, *adminCfg.PasswordLoginIsEnable)

	// Login, Register, and ChangePassword all reject immediately with code 415 even on empty body
	for _, tc := range []struct {
		name   string
		path   string
		invoke func(*gin.Context)
	}{
		{"login", "/api/user/login", userHandler.Login},
		{"register", "/api/user/register", userHandler.Register},
		{"change_password", "/api/user/change_password", userHandler.UserChangePassword},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newAdminTestContext("POST", tc.path, `{}`, 1)
			tc.invoke(c)
			assert.Equal(t, http.StatusOK, w.Code)
			assertResponseCode(t, w, code.ErrorUserPasswordLoginIsDisable.Code())
		})
	}

	// Re-enable via POST /api/admin/config -> immediately restores password login & registration
	cEn, wEn := newAdminTestContext("POST", "/api/admin/config", `{"passwordLoginIsEnable":true}`, 1)
	adminHandler.UpdateConfig(cEn)
	require.Equal(t, http.StatusOK, wEn.Code)
	assertResponseCode(t, wEn, code.Success.Code())

	webCfg = readWebGUIConfig()
	assert.True(t, webCfg.PasswordLoginIsEnable)
	assert.True(t, webCfg.RegisterIsEnable)

	// Concurrent toggle + user handler checks must be race-free
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				body := `{"passwordLoginIsEnable":false}`
				if (id+j)%2 == 0 {
					body = `{"passwordLoginIsEnable":true}`
				}
				c, _ := newAdminTestContext("POST", "/api/admin/config", body, 1)
				adminHandler.UpdateConfig(c)
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				c1, _ := newAdminTestContext("POST", "/api/user/login", `{}`, 0)
				userHandler.Login(c1)
				c2, _ := newAdminTestContext("GET", "/api/webgui/config", "", 0)
				adminHandler.Config(c2)
			}
		}()
	}
	wg.Wait()
}
