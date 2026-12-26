package service_test

import (
	"context"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

func TestUserService_PasswordLoginDisabledBlocksLocalAuthButAllowsAdminCreate(t *testing.T) {
	ctx := context.Background()
	userRepo := new(domainmocks.MockUserRepository)
	cfg := &service.ServiceConfig{
		User: service.UserServiceConfig{
			PasswordLoginIsEnable: util.Ptr(false),
			RegisterIsEnable:      true,
			AdminUID:              1,
		},
	}

	svc := service.NewUserService(userRepo, nil, nil, zap.NewNop(), cfg)

	assert.False(t, svc.IsRegisterEnabled(ctx), "IsRegisterEnabled must be false when password login is disabled")

	_, err := svc.Login(ctx, &dto.UserLoginRequest{
		Credentials: "alice",
		Password:    "secret123",
	}, "127.0.0.1", "web", "ua")
	require.ErrorIs(t, err, code.ErrorUserPasswordLoginIsDisable)

	_, err = svc.Register(ctx, &dto.UserCreateRequest{
		Username:        "alice",
		Email:           "alice@example.com",
		Password:        "secret123",
		ConfirmPassword: "secret123",
	}, "127.0.0.1", "web", "ua")
	require.ErrorIs(t, err, code.ErrorUserPasswordLoginIsDisable)

	err = svc.ChangePassword(ctx, 1, &dto.UserChangePasswordRequest{
		OldPassword:     "old123",
		Password:        "new123",
		ConfirmPassword: "new123",
	})
	require.ErrorIs(t, err, code.ErrorUserPasswordLoginIsDisable)

	// No userRepo calls should have occurred for any disabled password-auth method
	userRepo.AssertExpectations(t)

	// Admin Create must remain allowed independent of password-login-is-enable
	userRepo.On("GetByEmail", mock.Anything, "bob@example.com").Return(nil, gorm.ErrRecordNotFound)
	userRepo.On("GetByUsername", mock.Anything, "bob").Return(nil, gorm.ErrRecordNotFound)
	userRepo.On("Create", mock.Anything, mock.AnythingOfType("*domain.User")).Return(&domain.User{
		UID:      2,
		Username: "bob",
		Email:    "bob@example.com",
	}, nil)

	created, err := svc.Create(ctx, &dto.UserCreateRequest{
		Username:        "bob",
		Email:           "bob@example.com",
		Password:        "secret123",
		ConfirmPassword: "secret123",
	})
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, int64(2), created.UID)
	userRepo.AssertExpectations(t)
}

func TestUserService_PasswordLoginHotReloadToggle(t *testing.T) {
	ctx := context.Background()
	userRepo := new(domainmocks.MockUserRepository)
	cfg := &service.ServiceConfig{
		User: service.UserServiceConfig{
			PasswordLoginIsEnable: nil, // omitted defaults to enabled
			RegisterIsEnable:      true,
			AdminUID:              1,
		},
	}

	svc := service.NewUserService(userRepo, nil, nil, zap.NewNop(), cfg)
	assert.True(t, svc.IsRegisterEnabled(ctx), "nil PasswordLoginIsEnable must default to enabled")

	// Live hot-reload disables password login
	cfg.Update(service.UserServiceConfig{
		PasswordLoginIsEnable: util.Ptr(false),
		RegisterIsEnable:      true,
		AdminUID:              1,
	}, service.AppServiceConfig{}, service.TokenServiceConfig{})
	assert.False(t, svc.IsRegisterEnabled(ctx))

	// Live hot-reload re-enables password login
	cfg.Update(service.UserServiceConfig{
		PasswordLoginIsEnable: util.Ptr(true),
		RegisterIsEnable:      true,
		AdminUID:              1,
	}, service.AppServiceConfig{}, service.TokenServiceConfig{})
	assert.True(t, svc.IsRegisterEnabled(ctx))
}
