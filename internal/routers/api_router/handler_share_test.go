package api_router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	svcmocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func newShareTestContext(method, url, body string, uid int64) (*gin.Context, *httptest.ResponseRecorder) {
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

type mockTokenManager struct {
	mock.Mock
}

func (m *mockTokenManager) Generate(uid int64, nickname, ip string, tokenID int64, nonce string) (string, error) {
	args := m.Called(uid, nickname, ip, tokenID, nonce)
	return args.String(0), args.Error(1)
}
func (m *mockTokenManager) Parse(token string) (*pkgapp.UserEntity, error) {
	args := m.Called(token)
	return args.Get(0).(*pkgapp.UserEntity), args.Error(1)
}
func (m *mockTokenManager) ShareGenerate(shareID int64, uid int64, resources map[string][]string) (string, error) {
	args := m.Called(shareID, uid, resources)
	return args.String(0), args.Error(1)
}
func (m *mockTokenManager) ShareParse(token string) (*pkgapp.ShareEntity, error) {
	args := m.Called(token)
	return args.Get(0).(*pkgapp.ShareEntity), args.Error(1)
}
func (m *mockTokenManager) Validate(token string) error {
	return m.Called(token).Error(0)
}
func (m *mockTokenManager) GetSecretKey() string {
	return m.Called().String(0)
}

func newTestShareHandler(shareSvc *svcmocks.MockShareService, tm *mockTokenManager) *ShareHandler {
	testApp := app.NewTestApp(&app.Services{
		ShareService: shareSvc,
	})
	if tm != nil {
		testApp.TokenManager = tm
	}
	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	return NewShareHandler(testApp, wss)
}

func TestShareHandler_Create_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)

	mockData := &dto.ShareCreateResponse{
		ID:    1,
		Token: "share_token",
	}

	mockSvc.On("ShareGenerate", mock.Anything, int64(1), "main", "test.md", "hash_123", "", int64(0)).
		Return(mockData, nil)

	handler := newTestShareHandler(mockSvc, nil)
	body := `{"vault":"main", "path":"test.md", "pathHash":"hash_123", "password":""}`
	c, w := newShareTestContext("POST", "/api/share", body, 1)

	handler.Create(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	mockSvc.AssertExpectations(t)
}

func TestShareHandler_NoteGet_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)

	mockData := &dto.NoteDTO{
		ID:   1,
		Path: "test.md",
	}

	mockSvc.On("GetSharedNote", mock.Anything, "token_123", int64(1), "").
		Return(mockData, nil)

	handler := newTestShareHandler(mockSvc, nil)
	c, w := newShareTestContext("GET", "/api/share/note?id=1", "", 1)
	c.Set("share_token", "token_123")

	handler.NoteGet(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	mockSvc.AssertExpectations(t)
}

func TestShareHandler_Query_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)
	mockTM := new(mockTokenManager)

	shareData := &domain.UserShare{
		ID: 1,
		Resources: map[string][]string{
			"note": {"1"},
		},
	}

	mockSvc.On("GetShareByPath", mock.Anything, int64(1), "main", "hash_123").
		Return(shareData, nil)

	mockTM.On("ShareGenerate", int64(1), int64(1), map[string][]string{"note": {"1"}}).
		Return("generated_token_123", nil)

	handler := newTestShareHandler(mockSvc, mockTM)
	c, w := newShareTestContext("GET", "/api/share?vault=main&path=test.md&pathHash=hash_123", "", 1)

	handler.Query(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	mockSvc.AssertExpectations(t)
	mockTM.AssertExpectations(t)
}

func TestShareHandler_Cancel_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)

	mockSvc.On("StopShare", mock.Anything, int64(1), int64(1)).Return(nil)

	handler := newTestShareHandler(mockSvc, nil)
	body := `{"id":1, "vault":"main"}`
	c, w := newShareTestContext("DELETE", "/api/share", body, 1)

	handler.Cancel(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	mockSvc.AssertExpectations(t)
}

func TestShareHandler_UpdatePassword_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)

	mockSvc.On("UpdateSharePassword", mock.Anything, int64(1), "main", "test.md", "hash_123", "new_pwd", int64(0)).Return(nil)

	handler := newTestShareHandler(mockSvc, nil)
	body := `{"vault":"main", "path":"test.md", "pathHash":"hash_123", "password":"new_pwd"}`
	c, w := newShareTestContext("POST", "/api/share/password", body, 1)

	handler.UpdatePassword(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	mockSvc.AssertExpectations(t)
}

func TestShareHandler_List_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)

	mockData := []*dto.ShareListItem{
		{ID: 1, VaultName: "main", NotePath: "test.md"},
	}

	mockSvc.On("ListShares", mock.Anything, int64(1), "created_at", "desc", mock.AnythingOfType("*app.Pager")).
		Return(mockData, 1, nil)

	handler := newTestShareHandler(mockSvc, nil)
	c, w := newShareTestContext("GET", "/api/shares?sort_by=created_at&sort_order=desc", "", 1)

	handler.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
	mockSvc.AssertExpectations(t)
}

func TestShareHandler_FileGet_SecurityHeaders(t *testing.T) {
	tmpDir := t.TempDir()
	svgPath := filepath.Join(tmpDir, "xss.svg")
	pngPath := filepath.Join(tmpDir, "pic.png")
	require.NoError(t, os.WriteFile(svgPath, []byte("<svg onload=alert(1)></svg>"), 0644))
	require.NoError(t, os.WriteFile(pngPath, []byte("PNGDATA"), 0644))

	t.Run("scriptable SVG gets nosniff, private cache, CSP sandbox, attachment", func(t *testing.T) {
		mockSvc := new(svcmocks.MockShareService)
		mockSvc.On("GetSharedFileInfo", mock.Anything, "tok1", int64(1), "").
			Return(svgPath, "image/svg+xml", time.Now().UnixMilli(), `"etag1"`, "xss.svg", nil)

		handler := newTestShareHandler(mockSvc, nil)
		c, w := newShareTestContext("GET", "/api/share/file?id=1", "", 0)
		c.Set("share_token", "tok1")

		handler.FileGet(c)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "private, no-cache", w.Header().Get("Cache-Control"))
		assert.Equal(t, "sandbox", w.Header().Get("Content-Security-Policy"))
		assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment")
	})

	t.Run("non-scriptable PNG gets nosniff and private cache without sandbox", func(t *testing.T) {
		mockSvc := new(svcmocks.MockShareService)
		mockSvc.On("GetSharedFileInfo", mock.Anything, "tok2", int64(2), "").
			Return(pngPath, "image/png", time.Now().UnixMilli(), `"etag2"`, "pic.png", nil)

		handler := newTestShareHandler(mockSvc, nil)
		c, w := newShareTestContext("GET", "/api/share/file?id=2", "", 0)
		c.Set("share_token", "tok2")

		handler.FileGet(c)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "private, no-cache", w.Header().Get("Cache-Control"))
		assert.Empty(t, w.Header().Get("Content-Security-Policy"))
		assert.Empty(t, w.Header().Get("Content-Disposition"))
	})
}

func TestShareHandler_ShareBaseUrl_WorksInSinglePortModeAndShortLink(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)
	handler := newTestShareHandler(mockSvc, nil)
	cfg := handler.App.Config()

	// Single-port mode (WebGuiPort and SharePort both empty) must still honor ShareBaseUrl!
	cfg.Server.WebGuiPort = ""
	cfg.Server.SharePort = ""
	cfg.Server.ShareBaseUrl = "https://share.example.com/"
	cfg.Server.ExtApiUrl = "https://api.example.com"

	c, _ := newShareTestContext("POST", "http://127.0.0.1:9000/api/share/short_link", "", 1)
	assert.Equal(t, "https://share.example.com", handler.getShareBaseUrl(c))

	// CreateShortLink reuses getShareBaseUrl
	mockSvc.On("CreateShortLink", mock.Anything, int64(1), "main", "a.md", "h1", "https://share.example.com", "", false).
		Return("https://s.example.com/abc", nil)

	c2, w2 := newShareTestContext("POST", "http://127.0.0.1:9000/api/share/short_link", `{"vault":"main","path":"a.md","pathHash":"h1"}`, 1)
	handler.CreateShortLink(c2)
	assert.Equal(t, http.StatusOK, w2.Code)
	assertResponseCode(t, w2, code.Success.Code())
	mockSvc.AssertExpectations(t)

	// Fallback to ExtApiUrl when ShareBaseUrl empty
	cfg.Server.ShareBaseUrl = ""
	assert.Equal(t, "https://api.example.com", handler.getShareBaseUrl(c))

	// Fallback to request origin when both empty
	cfg.Server.ExtApiUrl = ""
	assert.Equal(t, "http://127.0.0.1:9000", handler.getShareBaseUrl(c))
}

func TestShareHandler_Query_UsesShareGenerateWithExpiry(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)
	realTM := pkgapp.NewTokenManager(pkgapp.TokenConfig{
		SecretKey:     "secret",
		ShareTokenKey: "share-secret",
		ShareExpiry:   30 * 24 * time.Hour,
	})

	// Permanent share (ExpiresAt zero) must produce a token whose parsed ExpiresAt is zero (#434)
	shareData := &domain.UserShare{
		ID:        55,
		UID:       1,
		ExpiresAt: time.Time{},
		Resources: map[string][]string{"note": {"10"}},
	}
	mockSvc.On("GetShareByPath", mock.Anything, int64(1), "main", "hash_perm").Return(shareData, nil)

	testApp := app.NewTestApp(&app.Services{ShareService: mockSvc})
	testApp.TokenManager = realTM
	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	handler := NewShareHandler(testApp, wss)

	c, w := newShareTestContext("GET", "/api/share?vault=main&path=test.md&pathHash=hash_perm", "", 1)
	handler.Query(c)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Code int                     `json:"code"`
		Data dto.ShareCreateResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, code.Success.Code(), resp.Code)
	parsed, err := realTM.ShareParse(resp.Data.Token)
	require.NoError(t, err)
	assert.True(t, parsed.ExpiresAt.IsZero(), "permanent share token must have zero ExpiresAt")
}

func TestShareHandler_Cancel_VaultRestrictedRejectsCrossVaultShareID(t *testing.T) {
	mockShareSvc := new(svcmocks.MockShareService)
	mockShareRepo := new(domainmocks.MockUserShareRepository)
	mockNoteRepo := new(domainmocks.MockNoteRepository)
	mockVaultRepo := new(domainmocks.MockVaultRepository)

	mockShareRepo.On("GetByID", mock.Anything, int64(1), int64(77)).Return(&domain.UserShare{
		ID:      77,
		UID:     1,
		ResType: "note",
		ResID:   500,
	}, nil)
	mockNoteRepo.On("GetByID", mock.Anything, int64(500), int64(1)).Return(&domain.Note{
		ID:      500,
		VaultID: 10,
	}, nil)
	mockVaultRepo.On("GetByID", mock.Anything, int64(10), int64(1)).Return(&domain.Vault{
		ID:   10,
		Name: "VaultA",
	}, nil)

	testApp := app.NewTestApp(&app.Services{ShareService: mockShareSvc})
	testApp.Repositories = &app.Repositories{
		ShareRepo: mockShareRepo,
		NoteRepo:  mockNoteRepo,
		VaultRepo: mockVaultRepo,
	}
	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	handler := NewShareHandler(testApp, wss)

	c, w := newShareTestContext("DELETE", "/api/share", `{"vault":"VaultB","id":77}`, 1)
	c.Set("vaults", "VaultB")
	handler.Cancel(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.ErrorAuthTokenScopeRestricted.Code())
	mockShareSvc.AssertNotCalled(t, "StopShare", mock.Anything, mock.Anything, mock.Anything)
}

func TestShareHandler_List_PropagatesAndFiltersVaults(t *testing.T) {
	mockSvc := new(svcmocks.MockShareService)
	mockSvc.On("ListShares", mock.MatchedBy(func(ctx context.Context) bool {
		v, _ := ctx.Value("vaults").(string)
		return v == "VaultA"
	}), int64(1), "", "", mock.AnythingOfType("*app.Pager")).Return([]*dto.ShareListItem{
		{ID: 1, VaultName: "VaultA", NotePath: "a.md"},
		{ID: 2, VaultName: "VaultB", NotePath: "b.md"},
	}, 2, nil)

	handler := newTestShareHandler(mockSvc, nil)
	c, w := newShareTestContext("GET", "/api/shares", "", 1)
	c.Set("vaults", "VaultA")
	handler.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	var resp struct {
		Code int `json:"code"`
		Data struct {
			List  []dto.ShareListItem `json:"list"`
			Pager pkgapp.Pager        `json:"pager"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, code.Success.Code(), resp.Code)
	require.Len(t, resp.Data.List, 1)
	assert.Equal(t, "VaultA", resp.Data.List[0].VaultName)
	assert.Equal(t, 1, resp.Data.Pager.TotalRows)
}
