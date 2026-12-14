package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type stubAuthTokenRepository struct {
	getByIDToken     *domain.AuthToken
	getByIDErr       error
	createdToken     *domain.AuthToken
	updatedToken     *domain.AuthToken
	updatedNonce     string
	listByUIDTokens  []*domain.AuthToken
	revokeAllUIDs    []int64
	nextID           int64
}

func (r *stubAuthTokenRepository) Create(ctx context.Context, token *domain.AuthToken) (*domain.AuthToken, error) {
	cp := *token
	if cp.ID == 0 {
		r.nextID++
		cp.ID = r.nextID
	}
	r.createdToken = &cp
	return &cp, nil
}

func (r *stubAuthTokenRepository) GetByID(ctx context.Context, id int64) (*domain.AuthToken, error) {
	return r.getByIDToken, r.getByIDErr
}

func (r *stubAuthTokenRepository) GetByTokenString(ctx context.Context, tokenString string) (*domain.AuthToken, error) {
	return nil, errors.New("not implemented")
}

func (r *stubAuthTokenRepository) ListByUID(ctx context.Context, uid int64) ([]*domain.AuthToken, error) {
	return r.listByUIDTokens, nil
}

func (r *stubAuthTokenRepository) Update(ctx context.Context, token *domain.AuthToken) error {
	cp := *token
	r.updatedToken = &cp
	return nil
}

func (r *stubAuthTokenRepository) UpdateScope(ctx context.Context, id int64, scope string) error {
	return nil
}

func (r *stubAuthTokenRepository) UpdateLastUsedAt(ctx context.Context, id int64) error {
	return errors.New("not implemented")
}

func (r *stubAuthTokenRepository) Revoke(ctx context.Context, id int64) error {
	return errors.New("not implemented")
}

func (r *stubAuthTokenRepository) RevokeAllByUID(ctx context.Context, uid int64) error {
	r.revokeAllUIDs = append(r.revokeAllUIDs, uid)
	return nil
}

func (r *stubAuthTokenRepository) RevokeExpiredByUID(ctx context.Context, uid int64, issueType int) error {
	return errors.New("not implemented")
}

func (r *stubAuthTokenRepository) UpdateTokenString(ctx context.Context, id int64, tokenString string) error {
	r.updatedNonce = tokenString
	return nil
}

func tokenErrorCode(t *testing.T, err error) int {
	t.Helper()
	require.Error(t, err)
	appErr, ok := err.(*code.Code)
	require.True(t, ok, "expected *code.Code, got %T", err)
	return appErr.Code()
}

func TestTokenService_GetActiveToken_RecordNotFoundIsSessionError(t *testing.T) {
	svc := NewTokenService(
		&stubAuthTokenRepository{getByIDErr: gorm.ErrRecordNotFound},
		nil,
		app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}),
		nil,
		TokenServiceConfig{},
	)

	token, err := svc.GetActiveToken(context.Background(), 1, 2)

	assert.Nil(t, token)
	assert.Equal(t, code.ErrorInvalidUserAuthToken.Code(), tokenErrorCode(t, err))
}

func TestTokenService_GetActiveToken_RevokedIsSessionError(t *testing.T) {
	svc := NewTokenService(
		&stubAuthTokenRepository{getByIDToken: &domain.AuthToken{
			ID:        2,
			UID:       1,
			Status:    0,
			ExpiredAt: time.Now().Add(time.Hour),
		}},
		nil,
		app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}),
		nil,
		TokenServiceConfig{},
	)

	token, err := svc.GetActiveToken(context.Background(), 1, 2)

	assert.Nil(t, token)
	assert.Equal(t, code.ErrorInvalidUserAuthToken.Code(), tokenErrorCode(t, err))
}

func TestTokenService_GetActiveToken_WrongUserIsSessionError(t *testing.T) {
	svc := NewTokenService(
		&stubAuthTokenRepository{getByIDToken: &domain.AuthToken{
			ID:        2,
			UID:       99,
			Status:    1,
			ExpiredAt: time.Now().Add(time.Hour),
		}},
		nil,
		app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}),
		nil,
		TokenServiceConfig{},
	)

	token, err := svc.GetActiveToken(context.Background(), 1, 2)

	assert.Nil(t, token)
	assert.Equal(t, code.ErrorInvalidUserAuthToken.Code(), tokenErrorCode(t, err))
}

func TestTokenService_GetActiveToken_ExpiredRemainsExpired(t *testing.T) {
	svc := NewTokenService(
		&stubAuthTokenRepository{getByIDToken: &domain.AuthToken{
			ID:        2,
			UID:       1,
			Status:    1,
			ExpiredAt: time.Now().Add(-time.Hour),
		}},
		nil,
		app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}),
		nil,
		TokenServiceConfig{},
	)

	token, err := svc.GetActiveToken(context.Background(), 1, 2)

	assert.Nil(t, token)
	assert.Equal(t, code.ErrorTokenExpired.Code(), tokenErrorCode(t, err))
}

func TestTokenService_GetActiveToken_DBFailureRemainsDBError(t *testing.T) {
	svc := NewTokenService(
		&stubAuthTokenRepository{getByIDErr: errors.New("database offline")},
		nil,
		app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}),
		nil,
		TokenServiceConfig{},
	)

	token, err := svc.GetActiveToken(context.Background(), 1, 2)

	assert.Nil(t, token)
	assert.Equal(t, code.ErrorDBQuery.Code(), tokenErrorCode(t, err))
}

func TestTokenService_GetActiveToken_Valid(t *testing.T) {
	want := &domain.AuthToken{
		ID:        2,
		UID:       1,
		Status:    1,
		ExpiredAt: time.Now().Add(time.Hour),
	}
	svc := NewTokenService(
		&stubAuthTokenRepository{getByIDToken: want},
		nil,
		app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}),
		nil,
		TokenServiceConfig{},
	)

	got, err := svc.GetActiveToken(context.Background(), 1, 2)

	assert.NoError(t, err)
	assert.Same(t, want, got)
}

func TestTokenService_Update_ZeroExpiredDaysPreservesExpiredAt(t *testing.T) {
	originalExpiry := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Second)
	repo := &stubAuthTokenRepository{
		getByIDToken: &domain.AuthToken{
			ID:         10,
			UID:        1,
			IssueType:  2,
			Status:     1,
			Scope:      "p:rest c:* f:*",
			Vaults:     "Vault-A",
			ExpiredAt:  originalExpiry,
		},
	}
	svc := NewTokenService(repo, nil, app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"}), nil, TokenServiceConfig{})

	err := svc.Update(context.Background(), 1, 10, &dto.TokenUpdateRequest{
		Vaults:      "Vault-A",
		ExpiredDays: 0, // unchanged
	})
	require.NoError(t, err)
	require.NotNil(t, repo.updatedToken)
	assert.Equal(t, originalExpiry, repo.updatedToken.ExpiredAt, "ExpiredDays=0 must preserve original ExpiredAt")

	// Exceeding maxTokenExpiredDays is rejected
	err = svc.Update(context.Background(), 1, 10, &dto.TokenUpdateRequest{
		ExpiredDays: maxTokenExpiredDays + 1,
	})
	assert.Equal(t, code.ErrorInvalidParams.Code(), tokenErrorCode(t, err))

	// Positive ExpiredDays updates ExpiredAt
	err = svc.Update(context.Background(), 1, 10, &dto.TokenUpdateRequest{
		Vaults:      "Vault-A",
		ExpiredDays: 90,
	})
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(90*24*time.Hour), repo.updatedToken.ExpiredAt, 5*time.Second)
}

func TestTokenService_CreateAndLogin_JWTExpAlignedWithDBExpiredAt(t *testing.T) {
	tm := app.NewTokenManager(app.TokenConfig{
		SecretKey: "test-secret",
		Expiry:    365 * 24 * time.Hour,
	})

	t.Run("ManualToken_LongExpiry730Days", func(t *testing.T) {
		repo := &stubAuthTokenRepository{}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})

		res, err := svc.Create(context.Background(), 1, &dto.TokenIssueRequest{
			ClientType:  "obsidian",
			Scope:       "ws,rest",
			ExpiredDays: 730,
		})
		require.NoError(t, err)
		claims, err := tm.Parse(res.TokenString)
		require.NoError(t, err)
		require.NotNil(t, claims.ExpiresAt)
		assert.WithinDuration(t, repo.createdToken.ExpiredAt, claims.ExpiresAt.Time, 3*time.Second)
	})

	t.Run("LoginToken_CustomExpiry48h", func(t *testing.T) {
		repo := &stubAuthTokenRepository{}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{
			WebGUILoginTokenExpiry: "48h",
		})

		tok, jwtStr, err := svc.CreateForLogin(context.Background(), 1, "webgui", "127.0.0.1", "ua")
		require.NoError(t, err)
		claims, err := tm.Parse(jwtStr)
		require.NoError(t, err)
		require.NotNil(t, claims.ExpiresAt)
		assert.WithinDuration(t, tok.ExpiredAt, claims.ExpiresAt.Time, 3*time.Second)
	})

	t.Run("Rotate_AlignsWithRemainingDBExpiredAt", func(t *testing.T) {
		targetExp := time.Now().Add(15 * 24 * time.Hour)
		repo := &stubAuthTokenRepository{
			getByIDToken: &domain.AuthToken{
				ID:        5,
				UID:       1,
				IssueType: 2,
				Status:    1,
				Scope:     "p:* c:* f:*",
				ExpiredAt: targetExp,
			},
		}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})

		res, err := svc.Rotate(context.Background(), 1, 5)
		require.NoError(t, err)
		claims, err := tm.Parse(res.TokenString)
		require.NoError(t, err)
		require.NotNil(t, claims.ExpiresAt)
		assert.WithinDuration(t, targetExp, claims.ExpiresAt.Time, 3*time.Second)
	})
}

func TestTokenService_Update_VaultsAndBoundIPSyncOrKick(t *testing.T) {
	tm := app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"})

	t.Run("VaultsChanged_KicksWhenNoPermissionsSyncHandler", func(t *testing.T) {
		repo := &stubAuthTokenRepository{
			getByIDToken: &domain.AuthToken{
				ID:        10,
				UID:       1,
				IssueType: 2,
				Status:    1,
				Scope:     "p:ws c:* f:*",
				Vaults:    "Vault-A,Vault-B",
				ExpiredAt: time.Now().Add(24 * time.Hour),
			},
		}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})
		var kicked bool
		svc.SetSyncHandler(func(uid int64, tokenID int64, scope string, kick bool) {
			kicked = kick
		})

		err := svc.Update(context.Background(), 1, 10, &dto.TokenUpdateRequest{
			Vaults: "Vault-A",
		})
		require.NoError(t, err)
		assert.True(t, kicked, "tightening vaults without PermissionsSyncHandler must kick WS")
	})

	t.Run("VaultsChanged_UpdatesLiveWhenPermissionsSyncHandlerWired", func(t *testing.T) {
		repo := &stubAuthTokenRepository{
			getByIDToken: &domain.AuthToken{
				ID:        10,
				UID:       1,
				IssueType: 2,
				Status:    1,
				Scope:     "p:ws c:* f:*",
				Vaults:    "Vault-A,Vault-B",
				ExpiredAt: time.Now().Add(24 * time.Hour),
			},
		}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})
		var syncedVaults string
		var kicked bool
		svc.SetSyncHandler(func(uid int64, tokenID int64, scope string, kick bool) {
			kicked = kick
		})
		svc.(TokenServiceWSSyncExt).SetPermissionsSyncHandler(func(uid int64, tokenID int64, scope string, vaults string) {
			syncedVaults = vaults
		})

		err := svc.Update(context.Background(), 1, 10, &dto.TokenUpdateRequest{
			Vaults: "Vault-A",
		})
		require.NoError(t, err)
		assert.False(t, kicked)
		assert.Equal(t, "Vault-A", syncedVaults)
	})

	t.Run("BoundIPChanged_AlwaysKicks", func(t *testing.T) {
		repo := &stubAuthTokenRepository{
			getByIDToken: &domain.AuthToken{
				ID:        10,
				UID:       1,
				IssueType: 2,
				Status:    1,
				Scope:     "p:ws c:* f:*",
				BoundIP:   "10.0.0.1",
				Vaults:    "Vault-A",
				ExpiredAt: time.Now().Add(24 * time.Hour),
			},
		}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})
		var kicked bool
		svc.SetSyncHandler(func(uid int64, tokenID int64, scope string, kick bool) {
			kicked = kick
		})

		err := svc.Update(context.Background(), 1, 10, &dto.TokenUpdateRequest{
			Vaults:  "Vault-A",
			BoundIP: "10.0.0.2",
		})
		require.NoError(t, err)
		assert.True(t, kicked, "changing BoundIP must kick active WS connections")
	})
}

func TestTokenService_RevokeAllByUID_KicksConnections(t *testing.T) {
	tm := app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"})

	t.Run("FallsBackToSyncHandlerPerToken", func(t *testing.T) {
		repo := &stubAuthTokenRepository{
			listByUIDTokens: []*domain.AuthToken{{ID: 101}, {ID: 102}},
		}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})
		var kickedIDs []int64
		svc.SetSyncHandler(func(uid int64, tokenID int64, scope string, kick bool) {
			if kick {
				kickedIDs = append(kickedIDs, tokenID)
			}
		})

		err := svc.(TokenRevokerAll).RevokeAllByUID(context.Background(), 7)
		require.NoError(t, err)
		assert.Equal(t, []int64{7}, repo.revokeAllUIDs)
		assert.Equal(t, []int64{101, 102}, kickedIDs)
	})

	t.Run("UsesUserKickHandlerWhenWired", func(t *testing.T) {
		repo := &stubAuthTokenRepository{}
		svc := NewTokenService(repo, nil, tm, nil, TokenServiceConfig{})
		var kickedUID int64
		svc.(TokenServiceWSSyncExt).SetUserKickHandler(func(uid int64) {
			kickedUID = uid
		})

		err := svc.(TokenRevokerAll).RevokeAllByUID(context.Background(), 8)
		require.NoError(t, err)
		assert.Equal(t, []int64{8}, repo.revokeAllUIDs)
		assert.Equal(t, int64(8), kickedUID)
	})
}

func TestTokenService_GetActiveToken_RejectsDeletedUser(t *testing.T) {
	tm := app.NewTokenManager(app.TokenConfig{SecretKey: "test-secret"})
	activeToken := &domain.AuthToken{
		ID:        2,
		UID:       1,
		Status:    1,
		ExpiredAt: time.Now().Add(time.Hour),
	}

	t.Run("SoftDeletedUserRejected", func(t *testing.T) {
		userRepo := new(domainmocks.MockUserRepository)
		userRepo.On("GetByUID", mock.Anything, int64(1)).Return(nil, gorm.ErrRecordNotFound)

		svc := NewTokenService(&stubAuthTokenRepository{getByIDToken: activeToken}, nil, tm, nil, TokenServiceConfig{})
		svc.(TokenServiceUserValidator).SetUserRepo(userRepo)

		tok, err := svc.GetActiveToken(context.Background(), 1, 2)
		assert.Nil(t, tok)
		assert.Equal(t, code.ErrorInvalidUserAuthToken.Code(), tokenErrorCode(t, err))
		userRepo.AssertExpectations(t)
	})

	t.Run("ActiveUserAllowed", func(t *testing.T) {
		userRepo := new(domainmocks.MockUserRepository)
		userRepo.On("GetByUID", mock.Anything, int64(1)).Return(&domain.User{UID: 1, IsDeleted: false}, nil)

		svc := NewTokenService(&stubAuthTokenRepository{getByIDToken: activeToken}, nil, tm, nil, TokenServiceConfig{})
		svc.(TokenServiceUserValidator).SetUserRepo(userRepo)

		tok, err := svc.GetActiveToken(context.Background(), 1, 2)
		assert.NoError(t, err)
		assert.Same(t, activeToken, tok)
		userRepo.AssertExpectations(t)
	})
}
