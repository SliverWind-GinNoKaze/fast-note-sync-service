package app

import (
	"path/filepath"

	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"go.uber.org/zap"
)

// Services encapsulates all business service instances
type Services struct {
	VaultService          service.VaultService
	NoteService           service.NoteService
	UserService           service.UserService
	TokenService          service.TokenService
	FileService           service.FileService
	SettingService        service.SettingService
	SettingHistoryService service.SettingHistoryService
	NoteHistoryService    service.NoteHistoryService
	ConflictService       service.ConflictService
	ShareService          service.ShareService
	NoteLinkService       service.NoteLinkService
	FolderService         service.FolderService
	StorageService        service.StorageService
	BackupService         service.BackupService
	GitSyncService        service.GitSyncService
	CloudflareService     service.CloudflareService
	SyncLogService        service.SyncLogService
	OIDCService           service.OIDCService
	HealthService         service.HealthService
	ServiceConfig         *service.ServiceConfig
}

// initServices initializes all services
func initServices(cfg *AppConfig, infra *Infra, repos *Repositories, logger *zap.Logger) *Services {
	userCfg, appCfg, tokenCfg := cfg.BuildServiceConfig()
	svcConfig := &service.ServiceConfig{
		User:  userCfg,
		App:   appCfg,
		Token: tokenCfg,
	}

	s := &Services{
		ServiceConfig: svcConfig,
	}
	s.VaultService = service.NewVaultService(
		repos.VaultRepo,
		repos.NoteRepo,
		repos.FileRepo,
		repos.FolderRepo,
		repos.SyncLogRepo,
		repos.NoteHistoryRepo,
		repos.NoteLinkRepo,
		repos.SettingRepo,
		repos.NoteFTSRepo,
		repos.ShareRepo,
		repos.GitSyncRepo,
		repos.BackupRepo,
		logger,
	)
	if hook, ok := s.VaultService.(service.VaultSettingHistoryHook); ok {
		hook.SetSettingHistoryRepository(repos.SettingHistoryRepo)
	}
	s.StorageService = service.NewStorageService(repos.StorageRepo, &cfg.Storage, &cfg.User)
	if binder, ok := s.StorageService.(service.ServiceConfigBinder); ok {
		binder.SetServiceConfig(svcConfig)
	}
	s.BackupService = service.NewBackupService(repos.BackupRepo, repos.NoteRepo, repos.FolderRepo, repos.FileRepo, repos.VaultRepo, s.StorageService, &cfg.Storage, cfg.App.TempPath, logger)
	s.GitSyncService = service.NewGitSyncService(repos.GitSyncRepo, repos.NoteRepo, repos.FolderRepo, repos.FileRepo, repos.VaultRepo, repos.SettingRepo, &cfg.Git, logger)

	// Initialize SyncLogService first, as NoteService/FileService/SettingService depend on it
	// SyncLogService 必须最先初始化，因为其他服务依赖它
	s.SyncLogService = service.NewSyncLogService(repos.SyncLogRepo, logger)

	s.FolderService = service.NewFolderService(repos.FolderRepo, repos.NoteRepo, repos.FileRepo, s.VaultService, s.BackupService, s.GitSyncService, s.SyncLogService, infra.workerPool, repos.NoteLinkRepo)
	s.NoteService = service.NewNoteService(repos.UserRepo, repos.NoteRepo, repos.NoteLinkRepo, repos.FileRepo, repos.ShareRepo, repos.NoteHistoryRepo, s.VaultService, s.FolderService, s.BackupService, s.GitSyncService, s.SyncLogService, svcConfig)
	s.TokenService = service.NewTokenService(repos.AuthTokenRepo, repos.AuthTokenLogRepo, infra.TokenManager, logger, tokenCfg)
	if binder, ok := s.TokenService.(service.ServiceConfigBinder); ok {
		binder.SetServiceConfig(svcConfig)
	}
	if validator, ok := s.TokenService.(service.TokenServiceUserValidator); ok {
		validator.SetUserRepo(repos.UserRepo)
	}
	s.UserService = service.NewUserService(repos.UserRepo, infra.TokenManager, s.TokenService, logger, svcConfig)
	s.OIDCService = service.NewOIDCService(repos.UserRepo, repos.OIDCIdentityRepo, s.TokenService)
	s.FileService = service.NewFileService(repos.UserRepo, repos.FileRepo, repos.NoteRepo, s.VaultService, s.FolderService, s.BackupService, s.GitSyncService, s.SyncLogService, svcConfig)
	s.SettingService = service.NewSettingService(repos.SettingRepo, s.VaultService, s.SyncLogService, svcConfig)
	if hook, ok := s.SettingService.(service.SettingHistoryHook); ok {
		hook.SetSettingHistoryRepository(repos.SettingHistoryRepo)
	}
	s.SettingHistoryService = service.NewSettingHistoryService(repos.SettingHistoryRepo, repos.SettingRepo, s.VaultService, s.SyncLogService, svcConfig)
	noteHistoryAppCfg := appCfg
	s.NoteHistoryService = service.NewNoteHistoryService(repos.NoteHistoryRepo, repos.NoteRepo, repos.UserRepo, s.VaultService, s.FolderService, s.NoteService, s.BackupService, s.GitSyncService, logger, &noteHistoryAppCfg)
	if binder, ok := s.NoteHistoryService.(service.ServiceConfigBinder); ok {
		binder.SetServiceConfig(svcConfig)
	}
	s.ConflictService = service.NewConflictService(repos.NoteRepo, s.VaultService, logger)
	s.ShareService = service.NewShareService(repos.ShareRepo, infra.TokenManager, repos.NoteRepo, repos.FileRepo, repos.VaultRepo, logger, svcConfig)
	s.NoteLinkService = service.NewNoteLinkService(repos.NoteLinkRepo, repos.NoteRepo, s.VaultService)
	s.CloudflareService = service.NewCloudflareService(logger)

	healthDBPath := cfg.Database.Path
	if healthDBPath == "" {
		healthDBPath = filepath.Join("storage", "database", "db.sqlite3")
	}
	s.HealthService = service.NewHealthService(filepath.Join(filepath.Dir(healthDBPath), "health"), Version, GitTag, logger)

	return s
}
