package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/locales/en"
	"github.com/go-playground/locales/zh"
	ut "github.com/go-playground/universal-translator"
	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeMiddlewareUserRepo struct {
	users map[int64]*domain.User
	err   error
}

func (r *fakeMiddlewareUserRepo) GetByUID(ctx context.Context, uid int64, onlyActive bool) (*domain.User, error) {
	if r.err != nil {
		return nil, r.err
	}
	u, ok := r.users[uid]
	if !ok {
		return nil, errors.New("not found")
	}
	if onlyActive && u.IsDeleted {
		return nil, errors.New("user disabled")
	}
	return u, nil
}
func (r *fakeMiddlewareUserRepo) GetByEmail(ctx context.Context, email string) (*domain.User, error) {
	return nil, errors.New("not implemented")
}
func (r *fakeMiddlewareUserRepo) GetByUsername(ctx context.Context, username string) (*domain.User, error) {
	return nil, errors.New("not implemented")
}
func (r *fakeMiddlewareUserRepo) Create(ctx context.Context, user *domain.User) (*domain.User, error) {
	return nil, errors.New("not implemented")
}
func (r *fakeMiddlewareUserRepo) Update(ctx context.Context, user *domain.User) error {
	return errors.New("not implemented")
}
func (r *fakeMiddlewareUserRepo) UpdatePassword(ctx context.Context, password string, uid int64) error {
	return errors.New("not implemented")
}
func (r *fakeMiddlewareUserRepo) GetAllUIDs(ctx context.Context) ([]int64, error) {
	return nil, errors.New("not implemented")
}
func (r *fakeMiddlewareUserRepo) GetList(ctx context.Context, offset, limit int) ([]*domain.User, int64, error) {
	return nil, 0, errors.New("not implemented")
}

type recordingTokenService struct {
	fakeMiddlewareTokenService
	mu   sync.Mutex
	logs []*domain.AuthTokenLog
	done chan struct{}
}

func (s *recordingTokenService) RecordAccessLog(ctx context.Context, log *domain.AuthTokenLog) error {
	s.mu.Lock()
	s.logs = append(s.logs, log)
	s.mu.Unlock()
	if s.done != nil {
		select {
		case s.done <- struct{}{}:
		default:
		}
	}
	return nil
}

func TestUserAuthTokenWithConfig_PermissionMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token := newMiddlewareJWT(t, "test-secret", "nonce-ok")

	tests := []struct {
		name     string
		scope    string
		method   string
		path     string
		wantCode int
	}{
		{
			name:     "GET /api/shares allowed with note_r",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodGet,
			path:     "/api/shares",
			wantCode: code.Success.Code(),
		},
		{
			name:     "GET /api/share allowed with note_r",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodGet,
			path:     "/api/share",
			wantCode: code.Success.Code(),
		},
		{
			name:     "GET /api/shares denied with file_r",
			scope:    "p:rest c:ObsidianPlugin f:file_r",
			method:   http.MethodGet,
			path:     "/api/shares",
			wantCode: code.ErrorAuthTokenScopeRestricted.Code(),
		},
		{
			name:     "POST /api/share denied with note_r",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodPost,
			path:     "/api/share",
			wantCode: code.ErrorAuthTokenScopeRestricted.Code(),
		},
		{
			name:     "POST /api/share allowed with note_w",
			scope:    "p:rest c:ObsidianPlugin f:note_w",
			method:   http.MethodPost,
			path:     "/api/share",
			wantCode: code.Success.Code(),
		},
		{
			name:     "DELETE /api/share denied with note_r",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodDelete,
			path:     "/api/share",
			wantCode: code.ErrorAuthTokenScopeRestricted.Code(),
		},
		{
			name:     "DELETE /api/share allowed with note_w",
			scope:    "p:rest c:ObsidianPlugin f:note_w",
			method:   http.MethodDelete,
			path:     "/api/share",
			wantCode: code.Success.Code(),
		},
		{
			name:     "POST /api/share/password denied with note_r",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodPost,
			path:     "/api/share/password",
			wantCode: code.ErrorAuthTokenScopeRestricted.Code(),
		},
		{
			name:     "GET /api/vault allowed with vault_r",
			scope:    "p:rest c:ObsidianPlugin f:vault_r",
			method:   http.MethodGet,
			path:     "/api/vault",
			wantCode: code.Success.Code(),
		},
		{
			name:     "GET /api/vault allowed with note_r",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodGet,
			path:     "/api/vault",
			wantCode: code.Success.Code(),
		},
		{
			name:     "GET /api/vault denied with file_r",
			scope:    "p:rest c:ObsidianPlugin f:file_r",
			method:   http.MethodGet,
			path:     "/api/vault",
			wantCode: code.ErrorAuthTokenScopeRestricted.Code(),
		},
		{
			name:     "POST /api/unknown-write fails closed for note_w token",
			scope:    "p:rest c:ObsidianPlugin f:note_w",
			method:   http.MethodPost,
			path:     "/api/unknown-write",
			wantCode: code.ErrorAuthTokenScopeRestricted.Code(),
		},
		{
			name:     "POST /api/unknown-write allowed for wildcard config token",
			scope:    "p:rest c:ObsidianPlugin f:*",
			method:   http.MethodPost,
			path:     "/api/unknown-write",
			wantCode: code.Success.Code(),
		},
		{
			name:     "POST /api/auth/logout exempted for authenticated user",
			scope:    "p:rest c:ObsidianPlugin f:note_r",
			method:   http.MethodPost,
			path:     "/api/auth/logout",
			wantCode: code.Success.Code(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokenSvc := &fakeMiddlewareTokenService{activeToken: &domain.AuthToken{
				ID:          2,
				UID:         1,
				TokenString: "nonce-ok",
				Status:      1,
				Scope:       tt.scope,
				IssueType:   2,
				ExpiredAt:   time.Now().Add(time.Hour),
			}}

			router := gin.New()
			router.Use(UserAuthTokenWithConfig("test-secret", tokenSvc))
			okHandler := func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"code": code.Success.Code(), "status": true})
			}
			router.Any("/api/shares", okHandler)
			router.Any("/api/share", okHandler)
			router.Any("/api/share/password", okHandler)
			router.Any("/api/vault", okHandler)
			router.Any("/api/unknown-write", okHandler)
			router.Any("/api/auth/logout", okHandler)

			req := httptest.NewRequest(tt.method, tt.path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("x-client", "ObsidianPlugin")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			var res app.Res
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			assert.Equal(t, tt.wantCode, res.Code)
		})
	}
}

func TestUserAuthTokenWithConfig_JSONCaseBypassVaultCheckBlocked(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token := newMiddlewareJWT(t, "test-secret", "nonce-ok")

	tokenSvc := &fakeMiddlewareTokenService{activeToken: &domain.AuthToken{
		ID:          2,
		UID:         1,
		TokenString: "nonce-ok",
		Status:      1,
		Scope:       "p:rest c:ObsidianPlugin f:note_rw",
		Vaults:      "VaultA",
		IssueType:   2,
		ExpiredAt:   time.Now().Add(time.Hour),
	}}

	router := gin.New()
	router.Use(UserAuthTokenWithConfig("test-secret", tokenSvc))
	var ctxVaults string
	router.POST("/api/note", func(c *gin.Context) {
		ctxVaults, _ = c.Request.Context().Value("vaults").(string)
		c.JSON(http.StatusOK, gin.H{"code": code.Success.Code(), "status": true})
	})

	// Case-variant conflict bypass attempt: "vault":"VaultA", "Vault":"VaultB"
	req := httptest.NewRequest(http.MethodPost, "/api/note", strings.NewReader(`{"vault":"VaultA","Vault":"VaultB","path":"a.md"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-client", "ObsidianPlugin")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var res app.Res
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), res.Code)

	// Legitimate single vault succeeds and injects vaults into c.Request.Context()
	req2 := httptest.NewRequest(http.MethodPost, "/api/note", strings.NewReader(`{"vault":"VaultA","path":"a.md"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set("x-client", "ObsidianPlugin")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)

	var res2 app.Res
	require.NoError(t, json.Unmarshal(w2.Body.Bytes(), &res2))
	assert.Equal(t, code.Success.Code(), res2.Code)
	assert.Equal(t, "VaultA", ctxVaults)
}

func TestUserAuthTokenWithConfig_RejectsDisabledOrDeletedUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token := newMiddlewareJWT(t, "test-secret", "nonce-ok")

	tokenSvc := &fakeMiddlewareTokenService{activeToken: &domain.AuthToken{
		ID:          2,
		UID:         1,
		TokenString: "nonce-ok",
		Status:      1,
		Scope:       "p:rest c:ObsidianPlugin f:*",
		IssueType:   2,
		ExpiredAt:   time.Now().Add(time.Hour),
	}}

	disabledRepo := &fakeMiddlewareUserRepo{
		users: map[int64]*domain.User{
			1: {UID: 1, Username: "alice", IsDeleted: true},
		},
	}

	router := gin.New()
	router.Use(UserAuthTokenWithConfig("test-secret", tokenSvc, disabledRepo))
	router.GET("/api/note", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"code": code.Success.Code()})
	})

	req := httptest.NewRequest(http.MethodGet, "/api/note", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-client", "ObsidianPlugin")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	var res app.Res
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.Equal(t, code.ErrorInvalidUserAuthToken.Code(), res.Code)
	assert.Contains(t, res.Details, "disabled")
}

func TestUserAuthTokenWithConfig_AsyncLogNoContextRaceAndPostStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	token := newMiddlewareJWT(t, "test-secret", "nonce-ok")

	recSvc := &recordingTokenService{
		fakeMiddlewareTokenService: fakeMiddlewareTokenService{
			activeToken: &domain.AuthToken{
				ID:          2,
				UID:         1,
				TokenString: "nonce-ok",
				Status:      1,
				Scope:       "p:rest c:ObsidianPlugin f:*",
				IssueType:   2,
				ExpiredAt:   time.Now().Add(time.Hour),
			},
		},
		done: make(chan struct{}, 32),
	}

	router := gin.New()
	router.Use(UserAuthTokenWithConfig("test-secret", recSvc))
	router.GET("/api/note", func(c *gin.Context) {
		c.Status(http.StatusCreated)
	})

	const concurrency = 20
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/note", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("x-client", "ObsidianPlugin")
			req.Header.Set("x-client-name", "My%20Obsidian")
			req.Header.Set("x-client-version", "2.4.1")
			req.Header.Set("User-Agent", "Obsidian/2.4.1")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			assert.Equal(t, http.StatusCreated, w.Code)
		}()
	}
	wg.Wait()

	for i := 0; i < concurrency; i++ {
		select {
		case <-recSvc.done:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for access log %d", i)
		}
	}

	recSvc.mu.Lock()
	defer recSvc.mu.Unlock()
	require.Len(t, recSvc.logs, concurrency)
	for _, entry := range recSvc.logs {
		assert.Equal(t, int64(http.StatusCreated), entry.StatusCode)
		assert.Equal(t, "My Obsidian", entry.ClientName)
		assert.Equal(t, "2.4.1", entry.ClientVersion)
	}
}

type fakeShareService struct {
	entity *app.ShareEntity
	err    error
}

func (f *fakeShareService) VerifyShare(ctx context.Context, token, rid, rtp, password string) (*app.ShareEntity, error) {
	return f.entity, f.err
}
func (f *fakeShareService) ShareGenerate(ctx context.Context, uid int64, vaultName, path, pathHash, password string, expireAt int64) (*dto.ShareCreateResponse, error) {
	return nil, nil
}
func (f *fakeShareService) GetSharedNote(ctx context.Context, shareToken string, noteID int64, password string) (*dto.NoteDTO, error) {
	return nil, nil
}
func (f *fakeShareService) GetSharedFile(ctx context.Context, shareToken string, fileID int64, password string) ([]byte, string, int64, string, string, error) {
	return nil, "", 0, "", "", nil
}
func (f *fakeShareService) GetSharedFileInfo(ctx context.Context, shareToken string, fileID int64, password string) (string, string, int64, string, string, error) {
	return "", "", 0, "", "", nil
}
func (f *fakeShareService) RecordView(uid int64, id int64)                         {}
func (f *fakeShareService) StopShare(ctx context.Context, uid int64, id int64) error { return nil }
func (f *fakeShareService) UpdateSharePassword(ctx context.Context, uid int64, vaultName, path, pathHash, password string, expireAt int64) error {
	return nil
}
func (f *fakeShareService) CreateShortLink(ctx context.Context, uid int64, vaultName, path, pathHash, baseURL, longURL string, isForce bool) (string, error) {
	return "", nil
}
func (f *fakeShareService) ListShares(ctx context.Context, uid int64, sortBy, sortOrder string, pager *app.Pager) ([]*dto.ShareListItem, int, error) {
	return nil, 0, nil
}
func (f *fakeShareService) GetShareByPath(ctx context.Context, uid int64, vaultName, pathHash string) (*domain.UserShare, error) {
	return nil, nil
}
func (f *fakeShareService) StopShareByPath(ctx context.Context, uid int64, vaultName, pathHash string) error {
	return nil
}
func (f *fakeShareService) GetActiveNotePathsByVault(ctx context.Context, uid int64, vaultName string) ([]string, error) {
	return nil, nil
}
func (f *fakeShareService) Shutdown(ctx context.Context) error { return nil }

func TestShareAuthToken_InjectsEntityIntoRequestContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	expected := &app.ShareEntity{
		SID:       99,
		UID:       7,
		Resources: map[string][]string{"note": {"123"}},
	}

	var gotCtxEntity *app.ShareEntity
	router := gin.New()
	router.Use(ShareAuthToken(&fakeShareService{entity: expected}))
	router.GET("/api/share/note", func(c *gin.Context) {
		gotCtxEntity, _ = c.Request.Context().Value("share_entity").(*app.ShareEntity)
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/share/note?id=123", nil)
	req.Header.Set("Share-Token", "tok-abc")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, expected, gotCtxEntity)
}

func TestNoFound_ReturnsHTTP404WithJSONBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.NoRoute(NoFound())

	req := httptest.NewRequest(http.MethodGet, "/api/does-not-exist", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusNotFound, w.Code)
	var res app.Res
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.Equal(t, code.ErrorNotFoundAPI.Code(), res.Code)
	assert.False(t, res.Status)
}

func TestProxy_IPv6CFConnectingIPAndTrustedProxyMarker(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("loopback proxy sets trusted_proxy and handles IPv6 CF-Connecting-IP when enabled", func(t *testing.T) {
		router := gin.New()
		require.NoError(t, router.SetTrustedProxies([]string{"127.0.0.1", "::1"}))
		router.Use(Proxy(nil, true))

		var gotRemoteAddr, gotClientIP string
		var gotGinTrusted, gotCtxTrusted bool
		router.GET("/test", func(c *gin.Context) {
			gotRemoteAddr = c.Request.RemoteAddr
			gotClientIP = c.ClientIP()
			gotGinTrusted = c.GetBool(TrustedProxyContextKey)
			gotCtxTrusted, _ = c.Request.Context().Value(TrustedProxyContextKey).(bool)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("CF-Connecting-IP", "2001:db8::1")
		req.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "[2001:db8::1]:0", gotRemoteAddr)
		assert.Equal(t, "2001:db8::1", gotClientIP)
		assert.True(t, gotGinTrusted)
		assert.True(t, gotCtxTrusted)
	})

	t.Run("loopback proxy ignores CF-Connecting-IP when cloudflare trust is disabled", func(t *testing.T) {
		router := gin.New()
		require.NoError(t, router.SetTrustedProxies([]string{"127.0.0.1", "::1"}))
		router.Use(Proxy(nil, false))

		var gotRemoteAddr, gotClientIP string
		router.GET("/test", func(c *gin.Context) {
			gotRemoteAddr = c.Request.RemoteAddr
			gotClientIP = c.ClientIP()
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("CF-Connecting-IP", "8.8.8.8")
		req.Header.Set("X-Forwarded-For", "198.51.100.7")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "127.0.0.1:54321", gotRemoteAddr)
		assert.Equal(t, "198.51.100.7", gotClientIP)
	})

	t.Run("untrusted remote does not set trusted_proxy or accept CF-Connecting-IP", func(t *testing.T) {
		router := gin.New()
		require.NoError(t, router.SetTrustedProxies([]string{"127.0.0.1", "::1"}))
		router.Use(Proxy(nil))

		var gotRemoteAddr string
		var gotGinTrusted, gotCtxTrusted bool
		router.GET("/test", func(c *gin.Context) {
			gotRemoteAddr = c.Request.RemoteAddr
			gotGinTrusted = c.GetBool(TrustedProxyContextKey)
			gotCtxTrusted, _ = c.Request.Context().Value(TrustedProxyContextKey).(bool)
			c.Status(http.StatusOK)
		})

		req := httptest.NewRequest(http.MethodGet, "/test", nil)
		req.RemoteAddr = "203.0.113.10:54321"
		req.Header.Set("CF-Connecting-IP", "2001:db8::99")
		req.Header.Set("X-Forwarded-Host", "evil.example.com")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "203.0.113.10:54321", gotRemoteAddr)
		assert.False(t, gotGinTrusted)
		assert.False(t, gotCtxTrusted)
	})
}

func TestLangWithTranslator_ConcurrentRaceFreeNoCrossRequestPollution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	uni := ut.New(en.New(), en.New(), zh.New())

	router := gin.New()
	router.Use(LangWithTranslator(uni))
	router.GET("/msg", func(c *gin.Context) {
		app.NewResponse(c).ToResponse(code.ErrorInvalidParams)
	})

	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		lang := "en"
		if i%2 == 1 {
			lang = "zh-CN"
		}
		go func(l string) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/msg?lang="+l, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			var res app.Res
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			expectedLang := strings.ToLower(strings.ReplaceAll(l, "-", "_"))
			assert.Equal(t, code.ErrorInvalidParams.MsgIn(expectedLang), res.Message)
		}(lang)
	}
	wg.Wait()
}

func TestSimpleAuthTokenWithConfig_StripsBearerPrefix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(SimpleAuthTokenWithConfig("s3cr3t"))
	router.GET("/metrics", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"code": code.Success.Code()})
	})

	for _, hdr := range []string{"Bearer s3cr3t", "bearer s3cr3t", "s3cr3t"} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", hdr)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var res app.Res
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		assert.Equal(t, code.Success.Code(), res.Code, "header=%q", hdr)
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong")
	wBad := httptest.NewRecorder()
	router.ServeHTTP(wBad, reqBad)
	var resBad app.Res
	require.NoError(t, json.Unmarshal(wBad.Body.Bytes(), &resBad))
	assert.Equal(t, code.ErrorInvalidAuthToken.Code(), resBad.Code)
}

func TestMCPMixedAuthWithConfig_NonOAuthReturns401And403WithWWWAuthenticate(t *testing.T) {
	t.Run("missing token returns 401 with valid WWW-Authenticate", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", nil)
		rec := runMCPMixedAuthMiddleware(t, config.OAuthConfig{Enabled: false}, validMCPStaticTokenService(), nil, req)

		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, `Bearer error="invalid_token"`, rec.Header().Get("WWW-Authenticate"))
	})

	t.Run("scope restricted token returns 403 with WWW-Authenticate", func(t *testing.T) {
		token := newMiddlewareJWT(t, "test-secret", "nonce-ok")
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Client", "ObsidianPlugin")

		restOnlySvc := &fakeMiddlewareTokenService{activeToken: &domain.AuthToken{
			ID:          2,
			UID:         1,
			TokenString: "nonce-ok",
			Status:      1,
			Scope:       "p:rest c:ObsidianPlugin f:*",
			IssueType:   2,
			ExpiredAt:   time.Now().Add(time.Hour),
		}}
		rec := runMCPMixedAuthMiddleware(t, config.OAuthConfig{Enabled: false}, restOnlySvc, nil, req)

		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, `Bearer error="insufficient_scope"`, rec.Header().Get("WWW-Authenticate"))
	})

	t.Run("OAuth challenge separates resource_metadata and resource with comma", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/mcp", nil)
		rec := runMCPMixedAuthMiddleware(t, config.OAuthConfig{
			Enabled:  true,
			Resource: "https://example.test/api/mcp",
		}, validMCPStaticTokenService(), nil, req)

		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(
			t,
			`Bearer resource_metadata="https://example.test/.well-known/oauth-protected-resource/api/mcp", resource="https://example.test/api/mcp", error="invalid_token"`,
			rec.Header().Get("WWW-Authenticate"),
		)
	})
}
