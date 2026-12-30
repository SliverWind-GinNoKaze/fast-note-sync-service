package routers

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRouterTokenService struct {
	activeToken *domain.AuthToken
}

func (f *fakeRouterTokenService) Create(ctx context.Context, uid int64, params *dto.TokenIssueRequest) (*dto.TokenCreateResponse, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeRouterTokenService) CreateForLogin(ctx context.Context, uid int64, clientType, ip, userAgent string) (*domain.AuthToken, string, error) {
	return nil, "", errors.New("not implemented")
}
func (f *fakeRouterTokenService) ListByUser(ctx context.Context, uid int64) ([]*dto.TokenResponse, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeRouterTokenService) Update(ctx context.Context, uid int64, tokenID int64, params *dto.TokenUpdateRequest) error {
	return errors.New("not implemented")
}
func (f *fakeRouterTokenService) Revoke(ctx context.Context, uid int64, tokenID int64) error {
	return errors.New("not implemented")
}
func (f *fakeRouterTokenService) Rotate(ctx context.Context, uid int64, tokenID int64) (*dto.TokenCreateResponse, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeRouterTokenService) RotateForLogin(ctx context.Context, uid int64, tokenID int64, ip, userAgent string) (*domain.AuthToken, string, error) {
	return nil, "", errors.New("not implemented")
}
func (f *fakeRouterTokenService) GetActiveToken(ctx context.Context, uid int64, tokenID int64) (*domain.AuthToken, error) {
	return f.activeToken, nil
}
func (f *fakeRouterTokenService) RecordAccessLog(ctx context.Context, log *domain.AuthTokenLog) error {
	return nil
}
func (f *fakeRouterTokenService) ListLogs(ctx context.Context, uid, tokenID int64, page, pageSize int) ([]*dto.TokenLogResponse, int64, error) {
	return nil, 0, errors.New("not implemented")
}
func (f *fakeRouterTokenService) UpdateLastUsedAt(ctx context.Context, tokenID int64) error {
	return nil
}
func (f *fakeRouterTokenService) SetSyncHandler(handler func(uid int64, tokenID int64, scope string, kick bool)) {
}
func (f *fakeRouterTokenService) GetRecentClients(ctx context.Context, uid int64, duration time.Duration) (map[int64][]string, error) {
	return nil, nil
}
func (f *fakeRouterTokenService) CleanExpired(ctx context.Context, uid int64, issueType int) error {
	return nil
}

func TestConfigureTrustedProxies_DefaultsToLoopbackOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	configureTrustedProxies(r, nil, nil)

	var gotIP string
	r.GET("/ip", func(c *gin.Context) {
		gotIP = c.ClientIP()
		c.Status(http.StatusOK)
	})

	// Untrusted external IP spoofing X-Forwarded-For must be ignored
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/ip", nil)
	reqUntrusted.RemoteAddr = "198.51.100.20:12345"
	reqUntrusted.Header.Set("X-Forwarded-For", "127.0.0.1")
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, reqUntrusted)
	assert.Equal(t, "198.51.100.20", gotIP)

	// Loopback proxy (127.0.0.1) forwarding X-Forwarded-For is trusted by default
	reqLoopback := httptest.NewRequest(http.MethodGet, "/ip", nil)
	reqLoopback.RemoteAddr = "127.0.0.1:12345"
	reqLoopback.Header.Set("X-Forwarded-For", "203.0.113.5")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, reqLoopback)
	assert.Equal(t, "203.0.113.5", gotIP)
}

func TestMethodLimiters_ActiveAndDeadPaths(t *testing.T) {
	// Active rules must have buckets
	for _, route := range []string{
		"/api/user/login",
		"/api/user/register",
		"/api/share/note",
		"/api/share/file",
		"/api/user/auth/oidc/start",
		"/api/user/auth/oidc/start/:providerID",
	} {
		_, ok := methodLimiters.GetBucket(route + "\x00192.0.2.1")
		assert.True(t, ok, "expected rate limiter bucket for %s", route)
	}

	// Dead paths must have been removed
	for _, dead := range []string{"/auth", "/api/share/verify"} {
		_, ok := methodLimiters.GetBucket(dead + "\x00192.0.2.1")
		assert.False(t, ok, "dead path %s must not remain in methodLimiters", dead)
	}
}

func TestRegisterAPIRoutes_WebGUIRestrictedAdminAndStytchRoutesRejectManualToken(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mockTokenSvc := &fakeRouterTokenService{
		activeToken: &domain.AuthToken{
			ID:          99,
			UID:         1,
			TokenString: "nonce-manual",
			Status:      1,
			Scope:       "p:rest c:webgui f:*",
			ClientType:  "webgui",
			IssueType:   2, // Manual API token (NOT WebGUI login token IssueType=1)
			ExpiredAt:   time.Now().Add(time.Hour),
		},
	}

	testApp := app.NewTestApp(&app.Services{
		TokenService: mockTokenSvc,
	})
	cfg := testApp.Config()
	cfg.Security.AuthTokenKey = "router-secret"
	falseVal := false
	zeroVal := 0
	cfg.Tracer.Enabled = &falseVal
	cfg.App.WebSocketCheckUtf8Enabled = &falseVal
	cfg.App.WebSocketParallelEnabled = &falseVal
	cfg.App.WebSocketCompressionEnabled = &falseVal
	cfg.App.WebSocketWriteTimeout = &zeroVal
	cfg.Storage.LocalFS.HttpfsIsEnable = &falseVal
	cfg.App.DefaultContextTimeout = 10

	var emptyFS embed.FS
	engine := NewRouter(emptyFS, testApp, nil)

	jwtTok, err := pkgapp.NewTokenManager(pkgapp.TokenConfig{
		SecretKey: "router-secret",
		Expiry:    time.Hour,
	}).Generate(1, "alice", "", 99, "nonce-manual")
	require.NoError(t, err)

	protectedRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/admin/ws_clients"},
		{http.MethodDelete, "/api/admin/ws_client/trace-1"},
		{http.MethodPost, "/api/oauth/stytch/authorize/start"},
		{http.MethodPost, "/api/oauth/stytch/authorize/submit"},
	}

	for _, rt := range protectedRoutes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			req := httptest.NewRequest(rt.method, rt.path, nil)
			req.Header.Set("Authorization", "Bearer "+jwtTok)
			req.Header.Set("x-client", "webgui") // Even with spoofed webgui header, manual token must fail RequireWebGUI
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			var res pkgapp.Res
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			assert.Equal(t, code.ErrorAuthTokenClientRestricted.Code(), res.Code)
		})
	}

	t.Run("progress and cancellation enforce the upgrade token policy", func(t *testing.T) {
		defer func() { mockTokenSvc.activeToken.Vaults = "" }()
		for _, test := range []struct {
			method, path, vaults string
			want                 int
		}{
			{http.MethodGet, "/api/admin/upgrade/status", "", code.Success.Code()},
			{http.MethodPost, "/api/admin/upgrade/cancel?id=stale", "", code.Failed.Code()},
			{http.MethodGet, "/api/admin/upgrade/status", "vault-a", code.ErrorAuthTokenScopeRestricted.Code()},
			{http.MethodPost, "/api/admin/upgrade/cancel?id=stale", "vault-a", code.ErrorAuthTokenScopeRestricted.Code()},
		} {
			mockTokenSvc.activeToken.Vaults = test.vaults
			req := httptest.NewRequest(test.method, test.path, nil)
			req.Header.Set("Authorization", "Bearer "+jwtTok)
			req.Header.Set("x-client", "webgui")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)
			var result pkgapp.Res
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			assert.Equal(t, test.want, result.Code)
		}
	})

	t.Run("full-scope manual admin token can call /api/admin/upgrade and check reports direct upgrade", func(t *testing.T) {
		checkReq := httptest.NewRequest(http.MethodGet, "/api/admin/check", nil)
		checkReq.Header.Set("Authorization", "Bearer "+jwtTok)
		checkReq.Header.Set("x-client", "webgui")
		checkW := httptest.NewRecorder()
		engine.ServeHTTP(checkW, checkReq)

		var checkRes struct {
			Code int `json:"code"`
			Data struct {
				IsAdmin              bool `json:"isAdmin"`
				UpgradeViaWebGUIOnly bool `json:"upgradeViaWebGUIOnly"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(checkW.Body.Bytes(), &checkRes))
		assert.Equal(t, code.Success.Code(), checkRes.Code)
		assert.True(t, checkRes.Data.IsAdmin)
		assert.False(t, checkRes.Data.UpgradeViaWebGUIOnly)

		// Invalid version verifies auth passed and reached Upgrade handler validation without triggering network download
		upgReq := httptest.NewRequest(http.MethodGet, "/api/admin/upgrade?version=../../invalid", nil)
		upgReq.Header.Set("Authorization", "Bearer "+jwtTok)
		upgReq.Header.Set("x-client", "webgui")
		upgW := httptest.NewRecorder()
		engine.ServeHTTP(upgW, upgReq)

		var upgRes pkgapp.Res
		require.NoError(t, json.Unmarshal(upgW.Body.Bytes(), &upgRes))
		assert.Equal(t, code.ErrorInvalidParams.Code(), upgRes.Code)
	})

	t.Run("vault-restricted manual admin token is blocked from /api/admin/upgrade and check reports WebGUI-only", func(t *testing.T) {
		mockTokenSvc.activeToken.Vaults = "vault-a"
		defer func() { mockTokenSvc.activeToken.Vaults = "" }()

		checkReq := httptest.NewRequest(http.MethodGet, "/api/admin/check", nil)
		checkReq.Header.Set("Authorization", "Bearer "+jwtTok)
		checkReq.Header.Set("x-client", "webgui")
		checkW := httptest.NewRecorder()
		engine.ServeHTTP(checkW, checkReq)

		var checkRes struct {
			Code int `json:"code"`
			Data struct {
				IsAdmin              bool `json:"isAdmin"`
				UpgradeViaWebGUIOnly bool `json:"upgradeViaWebGUIOnly"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(checkW.Body.Bytes(), &checkRes))
		assert.Equal(t, code.Success.Code(), checkRes.Code)
		assert.True(t, checkRes.Data.IsAdmin)
		assert.True(t, checkRes.Data.UpgradeViaWebGUIOnly)

		upgReq := httptest.NewRequest(http.MethodGet, "/api/admin/upgrade?version=2.0.0", nil)
		upgReq.Header.Set("Authorization", "Bearer "+jwtTok)
		upgReq.Header.Set("x-client", "webgui")
		upgW := httptest.NewRecorder()
		engine.ServeHTTP(upgW, upgReq)

		var upgRes pkgapp.Res
		require.NoError(t, json.Unmarshal(upgW.Body.Bytes(), &upgRes))
		assert.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), upgRes.Code)
	})
}

func TestOpenAPIRoute_ReadsSwaggerJSONSource(t *testing.T) {
	// Verify docs/swagger.json exists and is valid JSON, and router_openapi.go reads docs/swagger.json
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "swagger.json"))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc), "docs/swagger.json must be valid JSON")

	src, err := os.ReadFile("router_openapi.go")
	require.NoError(t, err)
	assert.Contains(t, string(src), `frontendFiles.ReadFile("docs/swagger.json")`)
}
