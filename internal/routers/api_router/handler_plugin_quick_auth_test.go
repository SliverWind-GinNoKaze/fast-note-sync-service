package api_router

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
)

type stubQuickAuthUserService struct {
	service.UserService
	verifyFn func(ctx context.Context, credentials string, password string) (*dto.UserDTO, error)
}

func (s *stubQuickAuthUserService) VerifyPassword(ctx context.Context, credentials string, password string) (*dto.UserDTO, error) {
	return s.verifyFn(ctx, credentials, password)
}

type stubQuickAuthTokenService struct {
	service.TokenService
	lastUID int64
	lastReq *dto.TokenIssueRequest
}

func (s *stubQuickAuthTokenService) Create(ctx context.Context, uid int64, params *dto.TokenIssueRequest) (*dto.TokenCreateResponse, error) {
	s.lastUID = uid
	s.lastReq = params
	return &dto.TokenCreateResponse{
		TokenResponse: dto.TokenResponse{
			ID:         42,
			ClientType: params.ClientType,
			Scope:      "p:rest,ws c:ObsidianPlugin f:*",
			IssueType:  2,
			ExpiredAt:  timex.Time(time.Now().Add(365 * 24 * time.Hour)),
		},
		TokenString: "issued-device-jwt",
	}, nil
}

var _ domain.AuthToken

func TestPluginQuickAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)

	makeHandler := func(passwordEnabled bool, verifyErr error) (*PluginTokenHandler, *stubQuickAuthTokenService) {
		tokSvc := &stubQuickAuthTokenService{}
		userSvc := &stubQuickAuthUserService{
			verifyFn: func(_ context.Context, credentials, password string) (*dto.UserDTO, error) {
				if verifyErr != nil {
					return nil, verifyErr
				}
				return &dto.UserDTO{UID: 7, Username: credentials, Email: "u@example.com"}, nil
			},
		}
		testApp := app.NewTestApp(&app.Services{
			UserService:  userSvc,
			TokenService: tokSvc,
		})
		testApp.Config().User.PasswordLoginIsEnable = &passwordEnabled
		return NewPluginTokenHandler(testApp, nil), tokSvc
	}

	t.Run("success issues dedicated ObsidianPlugin token", func(t *testing.T) {
		h, tokSvc := makeHandler(true, nil)
		body, _ := json.Marshal(map[string]any{
			"credentials": "alice",
			"password":    "secret123",
			"clientName":  "N12Turbo Android",
		})
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/plugin/quick-auth", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h.QuickAuth(c)

		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var resp struct {
			Code   int `json:"code"`
			Status bool `json:"status"`
			Data   struct {
				Token   string `json:"token"`
				TokenID int64  `json:"tokenId"`
				UID     int64  `json:"uid"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !resp.Status || resp.Data.Token != "issued-device-jwt" || resp.Data.UID != 7 {
			t.Fatalf("unexpected response: %+v", resp)
		}
		if tokSvc.lastUID != 7 || tokSvc.lastReq == nil || tokSvc.lastReq.Client != "ObsidianPlugin" || tokSvc.lastReq.Protocol != "rest,ws" {
			t.Fatalf("unexpected token request: uid=%d req=%+v", tokSvc.lastUID, tokSvc.lastReq)
		}
	})

	t.Run("password login disabled returns error", func(t *testing.T) {
		h, _ := makeHandler(false, nil)
		body := []byte(`{"credentials":"alice","password":"secret123"}`)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/plugin/quick-auth", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h.QuickAuth(c)

		if !bytes.Contains(w.Body.Bytes(), []byte(`"status":false`)) {
			t.Fatalf("expected failure when password login disabled, got: %s", w.Body.String())
		}
	})

	t.Run("invalid password returns auth error", func(t *testing.T) {
		h, _ := makeHandler(true, code.ErrorUserLoginPasswordFailed)
		body := []byte(`{"credentials":"alice","password":"wrong"}`)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/plugin/quick-auth", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h.QuickAuth(c)

		if !bytes.Contains(w.Body.Bytes(), []byte(`"code":402`)) {
			t.Fatalf("expected error code 402 on wrong password, got: %s", w.Body.String())
		}
	})
	_ = util.PressureNormal
}
