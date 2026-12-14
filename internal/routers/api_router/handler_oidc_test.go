package api_router

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	appconfig "github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	internaloidc "github.com/haierkeys/fast-note-sync-service/internal/oidc"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newOIDCTestContext(method, url string) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, url, nil)
	return c, w
}

func newTestOIDCHandler() *OIDCHandler {
	testApp := app.NewTestApp(&app.Services{})
	cfg := testApp.Config()
	cfg.OIDC = appconfig.OIDCConfig{
		Enabled: true,
		Providers: []appconfig.OIDCProviderConfig{
			{
				ID:           "dex",
				DisplayName:  "Login with Dex",
				Issuer:       "https://dex.example.com",
				ClientID:     "fns-webgui",
				ClientSecret: "secret",
				RedirectURL:  "https://fns.example.com/api/user/auth/oidc/callback/dex",
			},
			{
				ID:           "keycloak",
				DisplayName:  "Login with Keycloak",
				Issuer:       "https://keycloak.example.com/realms/fns",
				ClientID:     "fns-webgui",
				ClientSecret: "secret",
				RedirectURL:  "https://fns.example.com/api/user/auth/oidc/callback/keycloak",
			},
		},
	}
	cfg.OIDC.Normalize()

	handler := NewOIDCHandler(testApp)
	handler.providerFactory = func(ctx context.Context, cfg internaloidc.ProviderConfig) (oidcProvider, error) {
		return &fakeOIDCProvider{issuer: cfg.Issuer}, nil
	}
	return handler
}

func TestOIDCHandlerConfigReturnsMultipleProviders(t *testing.T) {
	handler := newTestOIDCHandler()
	c, w := newOIDCTestContext("GET", "/api/user/auth/oidc/config")

	handler.Config(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())

	var resp struct {
		Data OIDCConfigResponse `json:"data"`
	}
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	assert.NoError(t, err)
	assert.True(t, resp.Data.Enabled)
	assert.Equal(t, "Login with Dex", resp.Data.DisplayName)
	assert.Equal(t, "/api/user/auth/oidc/start/dex", resp.Data.StartURL)
	assert.Equal(t, []OIDCProviderConfigResponse{
		{ID: "dex", DisplayName: "Login with Dex", StartURL: "/api/user/auth/oidc/start/dex"},
		{ID: "keycloak", DisplayName: "Login with Keycloak", StartURL: "/api/user/auth/oidc/start/keycloak"},
	}, resp.Data.Providers)
}

func TestOIDCHandlerStartRedirectsToSelectedProvider(t *testing.T) {
	handler := newTestOIDCHandler()
	c, w := newOIDCTestContext("GET", "/api/user/auth/oidc/start/keycloak?redirectTo=/webgui/")
	c.Params = gin.Params{{Key: "providerID", Value: "keycloak"}}

	handler.Start(c)

	assert.Equal(t, http.StatusFound, w.Code)
	location := w.Header().Get("Location")
	assert.True(t, strings.HasPrefix(location, "https://keycloak.example.com/realms/fns/auth?"))
	assert.Contains(t, location, "redirectTo=%2Fwebgui%2F")
}

type fakeOIDCProvider struct {
	issuer string
}

func (p *fakeOIDCProvider) AuthCodeURL(state, nonce, codeVerifier string) string {
	return p.issuer + "/auth?state=" + state + "&redirectTo=%2Fwebgui%2F"
}

func (p *fakeOIDCProvider) Exchange(ctx context.Context, code, codeVerifier, nonce string) (*internaloidc.Claims, error) {
	return &internaloidc.Claims{}, nil
}

type fakeOIDCService struct {
	user *dto.UserDTO
	err  error
}

func (f *fakeOIDCService) Authenticate(ctx context.Context, cfg service.OIDCServiceConfig, claims internaloidc.Claims, clientIP, clientType, userAgent string) (*dto.UserDTO, error) {
	return f.user, f.err
}

func TestNormalizeOIDCRedirect_BlocksOpenRedirectAndControlChars(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"", "/"},
		{"/webgui/", "/webgui/"},
		{"/webgui/#/notes?tab=1", "/webgui/#/notes?tab=1"},
		{`/\evil.com`, "/"},
		{`/\evil.com/path`, "/"},
		{"//evil.com", "/"},
		{"https://evil.com/phish", "/"},
		{"http://evil.com", "/"},
		{"javascript:alert(1)", "/"},
		{"relative/path", "/"},
		{"/ok\r\nX-Injected: 1", "/"},
		{"/ok\x00evil", "/"},
		{"/ok\tbad", "/"},
	}

	for _, tc := range cases {
		assert.Equal(t, tc.want, normalizeOIDCRedirect(tc.input), "input=%q", tc.input)
	}
}

func TestRenderOIDCCallbackSuccessHTML_EscapesScriptBreakout(t *testing.T) {
	user := &dto.UserDTO{
		UID:      1,
		TokenID:  2,
		Token:    `tok</script><script>alert("t")</script>`,
		Username: `alice</script><img src=x onerror=alert(1)>`,
	}
	maliciousRedirect := `/webgui/?next=</script><script>alert(1)</script>`
	rendered := renderOIDCCallbackSuccessHTML(user, maliciousRedirect)

	// Must not contain literal </script> inside the inline script payload
	assert.Equal(t, 1, strings.Count(strings.ToLower(rendered), "</script>"), "only the closing script tag should exist, got:\n%s", rendered)
	assert.Contains(t, rendered, `\u003c/script\u003e`)
	assert.NotContains(t, rendered, `window.location.replace("/webgui/?next=</script>`)
}

func TestOIDCHandlerStartAndCallback_StateCookieCSRFProtection(t *testing.T) {
	handler := newTestOIDCHandler()
	handler.App.OIDCService = &fakeOIDCService{
		user: &dto.UserDTO{UID: 10, TokenID: 20, Token: "jwt-123", Username: "bob"},
	}

	// 1. Start over HTTPS sets HttpOnly, SameSite=Lax, Secure cookie
	cStart, wStart := newOIDCTestContext(http.MethodGet, "/api/user/auth/oidc/start/keycloak?redirectTo=/webgui/")
	cStart.Params = gin.Params{{Key: "providerID", Value: "keycloak"}}
	cStart.Request.TLS = &tls.ConnectionState{}
	handler.Start(cStart)

	require.Equal(t, http.StatusFound, wStart.Code)
	cookies := wStart.Result().Cookies()
	var stateCookie *http.Cookie
	for _, ck := range cookies {
		if ck.Name == oidcStateCookieName {
			stateCookie = ck
			break
		}
	}
	require.NotNil(t, stateCookie, "Start must set OIDC state cookie")
	assert.True(t, stateCookie.HttpOnly)
	assert.True(t, stateCookie.Secure)
	assert.Equal(t, http.SameSiteLaxMode, stateCookie.SameSite)
	assert.Equal(t, oidcStateCookieMaxAge, stateCookie.MaxAge)

	locURL, err := url.Parse(wStart.Header().Get("Location"))
	require.NoError(t, err)
	stateParam := locURL.Query().Get("state")
	require.NotEmpty(t, stateParam)
	assert.Equal(t, stateParam, stateCookie.Value)

	// 2. Callback WITHOUT state cookie is rejected (Login-CSRF blocked) and must NOT consume valid state
	cNoCookie, wNoCookie := newOIDCTestContext(http.MethodGet, "/api/user/auth/oidc/callback/keycloak?state="+stateParam+"&code=abc")
	cNoCookie.Params = gin.Params{{Key: "providerID", Value: "keycloak"}}
	handler.Callback(cNoCookie)
	assert.Equal(t, http.StatusBadRequest, wNoCookie.Code)

	// 3. Callback WITH mismatched cookie is rejected
	cBadCookie, wBadCookie := newOIDCTestContext(http.MethodGet, "/api/user/auth/oidc/callback/keycloak?state="+stateParam+"&code=abc")
	cBadCookie.Params = gin.Params{{Key: "providerID", Value: "keycloak"}}
	cBadCookie.Request.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: "attacker-state"})
	handler.Callback(cBadCookie)
	assert.Equal(t, http.StatusBadRequest, wBadCookie.Code)

	// 4. Callback WITH matching cookie succeeds because failed attempts did not consume the state
	cGood, wGood := newOIDCTestContext(http.MethodGet, "/api/user/auth/oidc/callback/keycloak?state="+stateParam+"&code=abc")
	cGood.Params = gin.Params{{Key: "providerID", Value: "keycloak"}}
	cGood.Request.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: stateParam})
	handler.Callback(cGood)
	assert.Equal(t, http.StatusOK, wGood.Code)
	assert.Contains(t, wGood.Body.String(), `"jwt-123"`)
	assert.Contains(t, wGood.Body.String(), `window.location.replace("/webgui/");`)
}
