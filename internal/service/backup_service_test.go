// Package service implements the business logic layer.
// Package service 实现业务逻辑层。
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin/binding"
	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgstorage "github.com/haierkeys/fast-note-sync-service/pkg/storage"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// backupStorageStub is a minimal StorageService stub for backup tests.
// backupStorageStub 是用于备份测试的最小 StorageService stub，避免循环导入。
// Note: service/mocks imports service, so it cannot be imported back in service package tests.
// 注意: service/mocks 包导入了 service，因此在 service 包测试中不能反向导入。
type backupStorageStub struct {
	storages map[int64]*dto.StorageDTO
}

func (s *backupStorageStub) Get(_ context.Context, _ int64, id int64) (*dto.StorageDTO, error) {
	if v, ok := s.storages[id]; ok {
		return v, nil
	}
	return nil, nil
}
func (s *backupStorageStub) CreateOrUpdate(_ context.Context, _ int64, _ int64, _ *dto.StoragePostRequest) (*dto.StorageDTO, error) {
	return nil, nil
}
func (s *backupStorageStub) List(_ context.Context, _ int64) ([]*dto.StorageDTO, error) {
	return nil, nil
}
func (s *backupStorageStub) Delete(_ context.Context, _ int64, _ int64) error { return nil }
func (s *backupStorageStub) GetEnabledTypes(_ int64) ([]string, error)        { return nil, nil }
func (s *backupStorageStub) Validate(_ context.Context, _ int64, _ *dto.StoragePostRequest) error {
	return nil
}

// --- BackupService constructor helper ---

// newBackupSvc builds a backupService with mock dependencies for testing.
// newBackupSvc 使用 mock 依赖构建用于测试的 backupService。
func newBackupSvc(
	backupRepo *domainmocks.MockBackupRepository,
	vaultRepo *domainmocks.MockVaultRepository,
	storageSvc *backupStorageStub,
) *backupService {
	ctx, cancel := context.WithCancel(context.Background())
	return &backupService{
		backupRepo:         backupRepo,
		noteRepo:           new(domainmocks.MockNoteRepository),
		folderRepo:         new(domainmocks.MockFolderRepository),
		fileRepo:           new(domainmocks.MockFileRepository),
		vaultRepo:          vaultRepo,
		storageService:     storageSvc,
		logger:             zap.NewNop(),
		syncTimers:         make(map[int64]*time.Timer),
		uidChangeVersion:   make(map[int64]uint64),
		configConsumedVer:  make(map[int64]uint64),
		configForcePending: make(map[int64]bool),
		runningTasks:       make(map[int64]runningBackupTask),
		ctx:                ctx,
		cancel:             cancel,
	}
}

// --- GetConfigs ---

// TestBackupService_GetConfigs_Success verifies that GetConfigs returns mapped DTOs.
// TestBackupService_GetConfigs_Success 验证 GetConfigs 正确返回映射后的 DTO 列表。
func TestBackupService_GetConfigs_Success(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	configs := []*domain.BackupConfig{
		{ID: 1, UID: 1, Type: "full", IsEnabled: true},
		{ID: 2, UID: 1, Type: "incremental", IsEnabled: false},
	}
	backupRepo.On("ListConfigs", mock.Anything, int64(1)).Return(configs, nil)

	// GetConfigs internally calls VaultRepo.GetByID for each config's VaultID
	// GetConfigs 内部会对每个 config 的 VaultID 调用 VaultRepo.GetByID
	vaultRepo.On("GetByID", mock.Anything, int64(0), int64(1)).Return(nil, nil).Maybe()

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	result, err := svc.GetConfigs(context.Background(), 1)

	assert.NoError(t, err)
	assert.Len(t, result, 2)
	assert.Equal(t, int64(1), result[0].ID)
	assert.Equal(t, int64(2), result[1].ID)
	backupRepo.AssertExpectations(t)
}

// TestBackupService_GetConfigs_Empty verifies that GetConfigs returns empty slice when no configs exist.
// TestBackupService_GetConfigs_Empty 验证没有备份配置时返回空列表。
func TestBackupService_GetConfigs_Empty(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	backupRepo.On("ListConfigs", mock.Anything, int64(1)).Return([]*domain.BackupConfig{}, nil)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	result, err := svc.GetConfigs(context.Background(), 1)

	assert.NoError(t, err)
	assert.Empty(t, result)
	backupRepo.AssertExpectations(t)
}

// TestBackupService_GetConfigs_ReconcilesStaleSuccess verifies that a stale
// last_status=Success (e.g. written by an older version that swallowed upload errors)
// is corrected to Failed from the latest run's history records, and the correction is
// persisted so the database self-heals.
// TestBackupService_GetConfigs_ReconcilesStaleSuccess 验证旧的错误"成功"状态会依据最近
// 一次运行的历史记录被纠正为"失败"，并将纠正结果回写数据库。
func TestBackupService_GetConfigs_ReconcilesStaleSuccess(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	runTime := time.Date(2026, 8, 1, 19, 33, 14, 0, time.Local)
	configs := []*domain.BackupConfig{
		{
			ID:          1,
			UID:         1,
			Type:        "full",
			IsEnabled:   true,
			LastRunTime: runTime,
			LastStatus:  domain.BackupStatusSuccess, // stale value written by old version
			LastMessage: "Backup completed successfully",
		},
	}
	backupRepo.On("ListConfigs", mock.Anything, int64(1)).Return(configs, nil)
	backupRepo.On("ListHistory", mock.Anything, int64(1), int64(1), int(1), int(100)).Return(
		[]*domain.BackupHistory{
			{
				ID:        2,
				ConfigID:  1,
				UID:       1,
				StorageID: 1,
				StartTime: runTime,
				Status:    domain.BackupStatusFailed,
				Message:   "Invalid R2 AccountID: AccountID is empty.",
			},
		}, int64(1), nil,
	)
	backupRepo.On("SaveConfig", mock.Anything, mock.MatchedBy(func(c *domain.BackupConfig) bool {
		return c.ID == 1 && c.LastStatus == domain.BackupStatusFailed &&
			c.LastMessage == "Backup failed: Invalid R2 AccountID: AccountID is empty."
	}), int64(1)).Return(configs[0], nil)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	result, err := svc.GetConfigs(context.Background(), 1)

	assert.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, domain.BackupStatusFailed, result[0].LastStatus)
	assert.Contains(t, result[0].LastMessage, "Invalid R2 AccountID")
	backupRepo.AssertExpectations(t)
}

// TestBackupService_GetConfigs_KeepsEarlyFailure verifies that when the current run
// failed before creating any history record, the persisted Failed status is kept instead
// of being overwritten by an older run's history.
// TestBackupService_GetConfigs_KeepsEarlyFailure 验证本次运行在产生历史记录前失败时，
// 保留 finishTask 写入的"失败"状态，不会被更早一次运行的历史覆盖。
func TestBackupService_GetConfigs_KeepsEarlyFailure(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	oldRunTime := time.Date(2026, 8, 1, 18, 0, 0, 0, time.Local)
	currentRunTime := time.Date(2026, 8, 1, 19, 0, 0, 0, time.Local)
	configs := []*domain.BackupConfig{
		{
			ID:          1,
			UID:         1,
			Type:        "full",
			IsEnabled:   true,
			LastRunTime: currentRunTime,
			LastStatus:  domain.BackupStatusFailed,
			LastMessage: "Backup failed: zip failed",
		},
	}
	backupRepo.On("ListConfigs", mock.Anything, int64(1)).Return(configs, nil)
	backupRepo.On("ListHistory", mock.Anything, int64(1), int64(1), int(1), int(100)).Return(
		[]*domain.BackupHistory{
			{
				ID:        1,
				ConfigID:  1,
				UID:       1,
				StorageID: 1,
				StartTime: oldRunTime,
				Status:    domain.BackupStatusSuccess,
				Message:   "Success",
			},
		}, int64(1), nil,
	)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	result, err := svc.GetConfigs(context.Background(), 1)

	assert.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, domain.BackupStatusFailed, result[0].LastStatus)
	assert.Equal(t, "Backup failed: zip failed", result[0].LastMessage)
	backupRepo.AssertExpectations(t)
}

// TestBackupService_GetConfigs_NoRewriteWhenConsistent verifies that when the persisted
// status already matches the latest history run, no correction write is performed.
// TestBackupService_GetConfigs_NoRewriteWhenConsistent 验证持久化状态与最新历史一致时，
// 不会执行任何纠正写入。
func TestBackupService_GetConfigs_NoRewriteWhenConsistent(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	runTime := time.Date(2026, 8, 1, 19, 33, 14, 0, time.Local)
	configs := []*domain.BackupConfig{
		{
			ID:          1,
			UID:         1,
			Type:        "full",
			IsEnabled:   true,
			LastRunTime: runTime,
			LastStatus:  domain.BackupStatusFailed,
			LastMessage: "Backup failed: archive errors",
		},
	}
	backupRepo.On("ListConfigs", mock.Anything, int64(1)).Return(configs, nil)
	backupRepo.On("ListHistory", mock.Anything, int64(1), int64(1), int(1), int(100)).Return(
		[]*domain.BackupHistory{
			{
				ID:        2,
				ConfigID:  1,
				UID:       1,
				StorageID: 1,
				StartTime: runTime,
				Status:    domain.BackupStatusFailed,
				Message:   "archive errors",
			},
		}, int64(1), nil,
	)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	result, err := svc.GetConfigs(context.Background(), 1)

	assert.NoError(t, err)
	assert.Len(t, result, 1)
	assert.Equal(t, domain.BackupStatusFailed, result[0].LastStatus)
	backupRepo.AssertExpectations(t)
}

// --- UpdateConfig ---

// TestBackupService_UpdateConfig_Success verifies config is saved with resolved vault ID.
// TestBackupService_UpdateConfig_Success 验证配置以解析后的 VaultID 保存。
func TestBackupService_UpdateConfig_Success(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{storages: map[int64]*dto.StorageDTO{
		200: {ID: 200, IsEnabled: true},
	}}

	vault := &domain.Vault{ID: 100, Name: "myvault"}
	vaultRepo.On("GetByName", mock.Anything, "myvault", int64(1)).Return(vault, nil)

	// storageSvc.Get is handled by backupStorageStub directly.
	// StorageService.Get 由 backupStorageStub 直接处理，无需 mock.On 配置。

	savedConfig := &domain.BackupConfig{ID: 1, VaultID: 100, Type: "full", IsEnabled: true}
	backupRepo.On("SaveConfig", mock.Anything, mock.MatchedBy(func(c *domain.BackupConfig) bool {
		return c.VaultID == 100 && c.Type == "full"
	}), int64(1)).Return(savedConfig, nil)

	// GetByID is called after save from configToDTO; the uid passed is config.UID (0 in this test fixture).
	// configToDTO 调用 GetByID 时传入的 uid 是 config.UID（本测试 fixture 为 0）。
	vaultRepo.On("GetByID", mock.Anything, int64(100), int64(0)).Return(vault, nil)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	req := &dto.BackupConfigRequest{
		Vault:      "myvault",
		StorageIds: "[200]",
		Type:       "full",
		IsEnabled:  true,
	}
	result, err := svc.UpdateConfig(context.Background(), 1, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, "myvault", result.Vault)
	backupRepo.AssertExpectations(t)
	vaultRepo.AssertExpectations(t)
}

// --- DeleteConfig ---

// TestBackupService_DeleteConfig_Success verifies existing config is deleted.
// TestBackupService_DeleteConfig_Success 验证成功删除已存在的备份配置。
func TestBackupService_DeleteConfig_Success(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	backupRepo.On("GetByID", mock.Anything, int64(1), int64(1)).Return(
		&domain.BackupConfig{ID: 1, UID: 1}, nil,
	)
	backupRepo.On("DeleteConfig", mock.Anything, int64(1), int64(1)).Return(nil)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	err := svc.DeleteConfig(context.Background(), 1, 1)

	assert.NoError(t, err)
	backupRepo.AssertExpectations(t)
}

// TestBackupService_DeleteConfig_NotFound verifies error when config does not exist.
// TestBackupService_DeleteConfig_NotFound 验证删除不存在的配置时返回错误。
func TestBackupService_DeleteConfig_NotFound(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	storageSvc := &backupStorageStub{}

	backupRepo.On("GetByID", mock.Anything, int64(999), int64(1)).Return(nil, nil)

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	err := svc.DeleteConfig(context.Background(), 1, 999)

	assert.Error(t, err)
	backupRepo.AssertExpectations(t)
}

// --- Regression tests for Batch 2B backup fixes ---

type fakeStorager struct {
	mu           sync.Mutex
	deletedKeys  []string
	sentFiles    []string
	deleteErrors map[string]error
	sendErr      error
}

func (f *fakeStorager) SendFile(pathKey string, r io.Reader, _ string, _ time.Time) (string, error) {
	_, _ = io.Copy(io.Discard, r)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return "", f.sendErr
	}
	f.sentFiles = append(f.sentFiles, pathKey)
	return pathKey, nil
}

func (f *fakeStorager) SendContent(pathKey string, _ []byte, _ time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return "", f.sendErr
	}
	f.sentFiles = append(f.sentFiles, pathKey)
	return pathKey, nil
}

func (f *fakeStorager) Delete(pathKey string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedKeys = append(f.deletedKeys, pathKey)
	if f.deleteErrors != nil {
		if err, ok := f.deleteErrors[pathKey]; ok {
			return err
		}
	}
	return nil
}

type mockBackupRepoWithByID struct {
	domainmocks.MockBackupRepository
	mu         sync.Mutex
	deletedIDs []int64
}

func (m *mockBackupRepoWithByID) DeleteHistoryByID(_ context.Context, id, _ int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedIDs = append(m.deletedIDs, id)
	return nil
}

func TestBackupService_FinishTask_WatermarkRules(t *testing.T) {
	prevRun := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	newRun := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

	t.Run("failure does not advance LastRunTime", func(t *testing.T) {
		backupRepo := new(domainmocks.MockBackupRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)
		svc := newBackupSvc(backupRepo, vaultRepo, &backupStorageStub{})

		cfg := &domain.BackupConfig{
			ID: 1, UID: 1, Type: "incremental", IsEnabled: true,
			CronStrategy: "daily", LastRunTime: prevRun,
		}
		backupRepo.On("SaveConfig", mock.Anything, mock.MatchedBy(func(c *domain.BackupConfig) bool {
			return c.LastRunTime.Equal(prevRun) && c.LastStatus == domain.BackupStatusFailed
		}), int64(1)).Return(cfg, nil).Once()

		err := svc.finishTask(context.Background(), cfg, errors.New("upload timeout"), 0, 0, newRun)
		assert.Error(t, err)
		assert.True(t, cfg.LastRunTime.Equal(prevRun))
		assert.Equal(t, domain.BackupStatusFailed, cfg.LastStatus)
		backupRepo.AssertExpectations(t)
	})

	t.Run("cancelled context does not advance LastRunTime", func(t *testing.T) {
		backupRepo := new(domainmocks.MockBackupRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)
		svc := newBackupSvc(backupRepo, vaultRepo, &backupStorageStub{})

		cancelledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		cfg := &domain.BackupConfig{
			ID: 2, UID: 1, Type: "sync", IsEnabled: true, LastRunTime: prevRun,
		}
		backupRepo.On("SaveConfig", mock.Anything, mock.MatchedBy(func(c *domain.BackupConfig) bool {
			return c.LastRunTime.Equal(prevRun) && c.LastStatus == domain.BackupStatusStopped
		}), int64(1)).Return(cfg, nil).Once()

		_ = svc.finishTask(cancelledCtx, cfg, nil, 0, 0, newRun)
		assert.True(t, cfg.LastRunTime.Equal(prevRun))
		assert.Equal(t, domain.BackupStatusStopped, cfg.LastStatus)
		backupRepo.AssertExpectations(t)
	})

	t.Run("success and errNoUpdates advance LastRunTime", func(t *testing.T) {
		backupRepo := new(domainmocks.MockBackupRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)
		svc := newBackupSvc(backupRepo, vaultRepo, &backupStorageStub{})

		cfg1 := &domain.BackupConfig{ID: 3, UID: 1, Type: "full", IsEnabled: true, CronStrategy: "daily", LastRunTime: prevRun}
		backupRepo.On("SaveConfig", mock.Anything, mock.MatchedBy(func(c *domain.BackupConfig) bool {
			return c.ID == 3 && c.LastRunTime.Equal(newRun) && c.LastStatus == domain.BackupStatusSuccess
		}), int64(1)).Return(cfg1, nil).Once()

		assert.NoError(t, svc.finishTask(context.Background(), cfg1, nil, 5, 100, newRun))
		assert.True(t, cfg1.LastRunTime.Equal(newRun))

		cfg2 := &domain.BackupConfig{ID: 4, UID: 1, Type: "incremental", IsEnabled: true, CronStrategy: "daily", LastRunTime: prevRun}
		backupRepo.On("SaveConfig", mock.Anything, mock.MatchedBy(func(c *domain.BackupConfig) bool {
			return c.ID == 4 && c.LastRunTime.Equal(newRun) && c.LastStatus == domain.BackupStatusNoUpdate
		}), int64(1)).Return(cfg2, nil).Once()

		assert.NoError(t, svc.finishTask(context.Background(), cfg2, errNoUpdates, 0, 0, newRun))
		assert.True(t, cfg2.LastRunTime.Equal(newRun))
		backupRepo.AssertExpectations(t)
	})

	t.Run("GetConfigs preserves early failure when LastRunTime was not advanced", func(t *testing.T) {
		backupRepo := new(domainmocks.MockBackupRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)
		svc := newBackupSvc(backupRepo, vaultRepo, &backupStorageStub{})

		cfg := &domain.BackupConfig{
			ID: 5, UID: 1, Type: "full", IsEnabled: true,
			LastRunTime: prevRun, LastStatus: domain.BackupStatusFailed, LastMessage: "Backup failed: db error",
		}
		backupRepo.On("ListConfigs", mock.Anything, int64(1)).Return([]*domain.BackupConfig{cfg}, nil)
		backupRepo.On("ListHistory", mock.Anything, int64(1), int64(5), 1, 100).Return([]*domain.BackupHistory{
			{ID: 10, ConfigID: 5, UID: 1, StorageID: 1, StartTime: prevRun, Status: domain.BackupStatusSuccess, Message: "Success"},
		}, int64(1), nil)

		res, err := svc.GetConfigs(context.Background(), 1)
		require.NoError(t, err)
		require.Len(t, res, 1)
		assert.Equal(t, domain.BackupStatusFailed, res[0].LastStatus)
		backupRepo.AssertNotCalled(t, "SaveConfig", mock.Anything, mock.Anything, mock.Anything)
	})
}

func TestBackupService_PendingSyncs_NoCrossTaskPreemption(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	storageSvc := &backupStorageStub{storages: map[int64]*dto.StorageDTO{
		1: {ID: 1, Type: pkgstorage.LOCAL, IsEnabled: true},
	}}

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	svc.noteRepo = noteRepo
	svc.fileRepo = fileRepo
	svc.tempPath = t.TempDir()

	now := time.Now()
	prevRun := now.Add(-2 * time.Hour)

	// Config 1: full (NOT due yet) — must NOT consume UID's pending notification
	// Config 2: sync #1 (due only via pending notification)
	// Config 3: sync #2 (due only via pending notification, same UID!)
	// Config 4: incremental (due on schedule, NO pending flag) — must run DB query, not get skipped by memory flag
	configs := []*domain.BackupConfig{
		{ID: 1, UID: 10, VaultID: 1, Type: "full", StorageIds: "[1]", IsEnabled: true, CronStrategy: "daily", NextRunTime: now.Add(time.Hour)},
		{ID: 2, UID: 10, VaultID: 1, Type: "sync", StorageIds: "[1]", IsEnabled: true, LastRunTime: prevRun, NextRunTime: now.Add(time.Hour)},
		{ID: 3, UID: 10, VaultID: 1, Type: "sync", StorageIds: "[1]", IsEnabled: true, LastRunTime: prevRun, NextRunTime: now.Add(time.Hour)},
		{ID: 4, UID: 10, VaultID: 1, Type: "incremental", StorageIds: "[1]", IsEnabled: true, CronStrategy: "daily", LastRunTime: prevRun, NextRunTime: now.Add(-time.Minute)},
	}

	backupRepo.On("ListEnabledConfigs", mock.Anything).Return(configs, nil)
	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(10)).Return(&domain.Vault{ID: 1, Name: "v1"}, nil)
	noteRepo.On("ListByUpdatedTimestampPage", mock.Anything, prevRun.UnixMilli(), int64(1), int64(10), 0, backupResourcePageSize).Return([]*domain.Note{}, nil)
	fileRepo.On("ListByUpdatedTimestampPage", mock.Anything, prevRun.UnixMilli(), int64(1), int64(10), 0, backupResourcePageSize).Return([]*domain.File{}, nil)

	var savedMu sync.Mutex
	savedByConfig := make(map[int64]int)
	var doneTasks sync.WaitGroup
	doneTasks.Add(3) // Expect configs #2, #3, #4 to finish
	backupRepo.On("SaveConfig", mock.Anything, mock.Anything, int64(10)).Run(func(args mock.Arguments) {
		c := args.Get(1).(*domain.BackupConfig)
		savedMu.Lock()
		prev := savedByConfig[c.ID]
		savedByConfig[c.ID] = c.LastStatus
		savedMu.Unlock()
		if prev != domain.BackupStatusNoUpdate && c.LastStatus == domain.BackupStatusNoUpdate {
			doneTasks.Done()
		}
	}).Return(&domain.BackupConfig{}, nil)
	backupRepo.On("CreateHistory", mock.Anything, mock.Anything, int64(10)).Return(&domain.BackupHistory{}, nil)

	// Mark UID 10 pending once
	svc.markUIDPending(10)

	err := svc.ExecuteTaskBackups(context.Background())
	require.NoError(t, err)

	// Wait for the 3 triggered tasks to complete before shutting down
	doneCh := make(chan struct{})
	go func() {
		doneTasks.Wait()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for expected backup tasks to finish")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, svc.Shutdown(shutdownCtx))

	savedMu.Lock()
	defer savedMu.Unlock()
	_, fullRan := savedByConfig[1]
	assert.False(t, fullRan, "non-due full backup should not have run")
	assert.Equal(t, domain.BackupStatusNoUpdate, savedByConfig[2], "sync config #2 should have triggered independently")
	assert.Equal(t, domain.BackupStatusNoUpdate, savedByConfig[3], "sync config #3 should have triggered independently")
	assert.Equal(t, domain.BackupStatusNoUpdate, savedByConfig[4], "scheduled incremental should have checked DB directly")
	// Verify incremental queried DB rather than short-circuiting on memory flag
	noteRepo.AssertCalled(t, "ListByUpdatedTimestampPage", mock.Anything, prevRun.UnixMilli(), int64(1), int64(10), 0, backupResourcePageSize)
}

func TestBackupService_RetentionCleanup(t *testing.T) {
	cutoff := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	t.Run("aborts cleanup when ListOldHistory fails", func(t *testing.T) {
		backupRepo := new(domainmocks.MockBackupRepository)
		svc := newBackupSvc(backupRepo, new(domainmocks.MockVaultRepository), &backupStorageStub{})

		backupRepo.On("ListOldHistory", mock.Anything, int64(1), int64(10), cutoff).
			Return(nil, errors.New("db offline")).Once()

		svc.cleanupOldHistory(context.Background(), &domain.BackupConfig{ID: 10, UID: 1}, cutoff)

		backupRepo.AssertNotCalled(t, "DeleteOldHistory", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		backupRepo.AssertExpectations(t)
	})

	t.Run("per-record deletion keeps failed records and handles CustomPath snapshot + legacy bare filename", func(t *testing.T) {
		repo := &mockBackupRepoWithByID{}
		storageSvc := &backupStorageStub{storages: map[int64]*dto.StorageDTO{
			1: {ID: 1, Type: pkgstorage.S3, CustomPath: "new-prefix", IsEnabled: true},
		}}
		svc := newBackupSvc(&repo.MockBackupRepository, new(domainmocks.MockVaultRepository), storageSvc)
		svc.backupRepo = repo

		var clientMu sync.Mutex
		var capturedCustomPaths []string
		fakeClient := &fakeStorager{
			deleteErrors: map[string]error{
				"old-prefix/fail.zip": errors.New("network timeout"),
				"old-prefix/gone.zip": os.ErrNotExist,
			},
		}
		svc.storageClientFactory = func(_ context.Context, _ int64, stDTO *dto.StorageDTO) (pkgstorage.Storager, error) {
			clientMu.Lock()
			capturedCustomPaths = append(capturedCustomPaths, stDTO.CustomPath)
			clientMu.Unlock()
			return fakeClient, nil
		}

		oldHistories := []*domain.BackupHistory{
			{ID: 101, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "old-prefix/ok.zip", CreatedAt: cutoff.Add(-3 * time.Hour)},
			{ID: 102, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "old-prefix/fail.zip", CreatedAt: cutoff.Add(-2 * time.Hour)},
			{ID: 103, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "old-prefix/gone.zip", CreatedAt: cutoff.Add(-time.Hour)},
			{ID: 104, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "legacy.zip", CreatedAt: cutoff.Add(-30 * time.Minute)},
		}
		repo.On("ListOldHistory", mock.Anything, int64(1), int64(10), cutoff).Return(oldHistories, nil).Once()

		svc.cleanupOldHistory(context.Background(), &domain.BackupConfig{ID: 10, UID: 1}, cutoff)

		// IDs 101 (ok), 103 (not found -> safe), 104 (legacy ok) deleted; 102 (network error) KEPT for retry
		assert.Equal(t, []int64{101, 103, 104}, repo.deletedIDs)
		assert.Equal(t, []string{"old-prefix/ok.zip", "old-prefix/fail.zip", "old-prefix/gone.zip", "legacy.zip"}, fakeClient.deletedKeys)
		// Snapshot paths cleared CustomPath (""); legacy bare filename preserved current CustomPath ("new-prefix")
		assert.Equal(t, []string{"", "", "", "new-prefix"}, capturedCustomPaths)
	})

	t.Run("fallback cutoff deletion never deletes failed record", func(t *testing.T) {
		backupRepo := new(domainmocks.MockBackupRepository)
		storageSvc := &backupStorageStub{storages: map[int64]*dto.StorageDTO{
			1: {ID: 1, Type: pkgstorage.S3, IsEnabled: true},
		}}
		svc := newBackupSvc(backupRepo, new(domainmocks.MockVaultRepository), storageSvc)
		svc.storageClientFactory = func(_ context.Context, _ int64, _ *dto.StorageDTO) (pkgstorage.Storager, error) {
			return &fakeStorager{
				deleteErrors: map[string]error{"h2.zip": errors.New("503 unavailable")},
			}, nil
		}

		t1 := cutoff.Add(-3 * time.Hour)
		t2 := cutoff.Add(-2 * time.Hour)
		t3 := cutoff.Add(-1 * time.Hour)
		backupRepo.On("ListOldHistory", mock.Anything, int64(1), int64(10), cutoff).Return([]*domain.BackupHistory{
			{ID: 1, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "h1.zip", CreatedAt: t1},
			{ID: 2, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "h2.zip", CreatedAt: t2},
			{ID: 3, UID: 1, ConfigID: 10, StorageID: 1, Type: "full", FilePath: "h3.zip", CreatedAt: t3},
		}, nil).Once()
		// Must only delete records strictly older than t2 (so h2 is preserved!)
		backupRepo.On("DeleteOldHistory", mock.Anything, int64(1), int64(10), t2).Return(nil).Once()

		svc.cleanupOldHistory(context.Background(), &domain.BackupConfig{ID: 10, UID: 1}, cutoff)
		backupRepo.AssertExpectations(t)
	})
}

func TestBackupService_ExportArchiveFiles_PreservesMtimeExtensionsAndPaginates(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	svc := newBackupSvc(backupRepo, vaultRepo, &backupStorageStub{})
	svc.noteRepo = noteRepo
	svc.fileRepo = fileRepo

	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(7)).Return(&domain.Vault{ID: 1, Name: "main"}, nil)

	noteMtime := time.Date(2025, 3, 15, 8, 30, 0, 0, time.UTC)
	attMtime := time.Date(2024, 11, 20, 14, 0, 0, 0, time.UTC)

	// Build 205 notes across 2 pages (200 + 5) to verify pagination
	page1 := make([]*domain.Note, backupResourcePageSize)
	for i := 0; i < backupResourcePageSize; i++ {
		page1[i] = &domain.Note{
			ID:      int64(i + 1),
			Path:    fmt.Sprintf("notes/n_%03d", i), // extensionless -> should get .md
			Content: "hello",
			Mtime:   noteMtime.UnixMilli(),
		}
	}
	page2 := []*domain.Note{
		{ID: 201, Path: "boards/diagram.canvas", Content: `{"nodes":[]}`, Mtime: noteMtime.UnixMilli()},
		{ID: 202, Path: "readme.txt", Content: "plain text", Mtime: noteMtime.UnixMilli()},
		{ID: 203, Path: "doc.md", Content: "# md", Mtime: noteMtime.UnixMilli()},
	}

	noteRepo.On("List", mock.Anything, int64(1), 1, backupResourcePageSize, int64(7), "", false, "", false, "", "", []string(nil)).Return(page1, nil).Once()
	noteRepo.On("List", mock.Anything, int64(1), 2, backupResourcePageSize, int64(7), "", false, "", false, "", "", []string(nil)).Return(page2, nil).Once()

	srcDir := t.TempDir()
	attSrc := filepath.Join(srcDir, "pic.png")
	require.NoError(t, os.WriteFile(attSrc, []byte("PNGDATA"), 0o644))

	fileRepo.On("List", mock.Anything, int64(1), 1, backupResourcePageSize, int64(7), "", false, "", "").Return([]*domain.File{
		{ID: 1, Path: "assets/pic.png", SavePath: attSrc, Mtime: attMtime.UnixMilli()},
	}, nil).Once()

	targetDir := t.TempDir()
	count, _, err := svc.exportArchiveFiles(context.Background(), 7, 1, targetDir, false, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, int64(backupResourcePageSize+3+1), count)

	// Verify extensions were NOT corrupted (.canvas stays .canvas, .txt stays .txt, extensionless gets .md)
	assert.FileExists(t, filepath.Join(targetDir, "notes/n_000.md"))
	assert.FileExists(t, filepath.Join(targetDir, "boards/diagram.canvas"))
	assert.NoFileExists(t, filepath.Join(targetDir, "boards/diagram.canvas.md"))
	assert.FileExists(t, filepath.Join(targetDir, "readme.txt"))
	assert.NoFileExists(t, filepath.Join(targetDir, "readme.txt.md"))
	assert.FileExists(t, filepath.Join(targetDir, "doc.md"))
	assert.FileExists(t, filepath.Join(targetDir, "assets/pic.png"))

	// Verify source mtime preserved on both notes and attachments
	canvasInfo, err := os.Stat(filepath.Join(targetDir, "boards/diagram.canvas"))
	require.NoError(t, err)
	assert.Equal(t, noteMtime.Unix(), canvasInfo.ModTime().Unix())

	attInfo, err := os.Stat(filepath.Join(targetDir, "assets/pic.png"))
	require.NoError(t, err)
	assert.Equal(t, attMtime.Unix(), attInfo.ModTime().Unix())

	noteRepo.AssertExpectations(t)
	fileRepo.AssertExpectations(t)
}

func TestBackupService_ExecuteUserBackup_DecoupledFromHTTPContext(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	storageSvc := &backupStorageStub{storages: map[int64]*dto.StorageDTO{
		1: {ID: 1, Type: pkgstorage.LOCAL, CustomPath: "archive-snap", IsEnabled: true},
	}}

	svc := newBackupSvc(backupRepo, vaultRepo, storageSvc)
	svc.noteRepo = noteRepo
	svc.fileRepo = fileRepo
	svc.tempPath = t.TempDir()
	svc.storageConfig = &config.StorageConfig{LocalFS: config.StorageLocalFSConfig{IsEnabled: true, SavePath: t.TempDir()}}

	fakeClient := &fakeStorager{}
	svc.storageClientFactory = func(_ context.Context, _ int64, _ *dto.StorageDTO) (pkgstorage.Storager, error) {
		return fakeClient, nil
	}

	cfg := &domain.BackupConfig{
		ID: 42, UID: 1, VaultID: 2, Type: "full", StorageIds: "[1]", IsEnabled: true, CronStrategy: "daily",
	}
	backupRepo.On("GetByID", mock.Anything, int64(42), int64(1)).Return(cfg, nil).Once()
	vaultRepo.On("GetByID", mock.Anything, int64(2), int64(1)).Return(&domain.Vault{ID: 2, Name: "myvault"}, nil)

	httpCtxCancelled := make(chan struct{})
	noteRepo.On("List", mock.Anything, int64(2), 1, backupResourcePageSize, int64(1), "", false, "", false, "", "", []string(nil)).Run(func(_ mock.Arguments) {
		// Wait until HTTP request context is already cancelled before continuing backup
		<-httpCtxCancelled
	}).Return([]*domain.Note{
		{ID: 1, Path: "hello.md", Content: "world", Mtime: time.Now().UnixMilli()},
	}, nil)
	fileRepo.On("List", mock.Anything, int64(2), 1, backupResourcePageSize, int64(1), "", false, "", "").Return([]*domain.File{}, nil)

	doneCh := make(chan int, 1)
	var historyPaths []string
	var histMu sync.Mutex
	backupRepo.On("CreateHistory", mock.Anything, mock.Anything, int64(1)).Run(func(args mock.Arguments) {
		h := args.Get(1).(*domain.BackupHistory)
		histMu.Lock()
		historyPaths = append(historyPaths, h.FilePath)
		histMu.Unlock()
	}).Return(&domain.BackupHistory{ID: 1, UID: 1}, nil)
	backupRepo.On("SaveConfig", mock.Anything, mock.Anything, int64(1)).Run(func(args mock.Arguments) {
		c := args.Get(1).(*domain.BackupConfig)
		if c.LastStatus == domain.BackupStatusSuccess || c.LastStatus == domain.BackupStatusFailed || c.LastStatus == domain.BackupStatusStopped {
			select {
			case doneCh <- c.LastStatus:
			default:
			}
		}
	}).Return(cfg, nil)

	reqCtx, cancelReq := context.WithCancel(context.Background())
	require.NoError(t, svc.ExecuteUserBackup(reqCtx, 1, 42))

	// Immediately cancel HTTP request context (simulating 60s HTTP timeout)
	cancelReq()
	close(httpCtxCancelled)

	select {
	case status := <-doneCh:
		assert.Equal(t, domain.BackupStatusSuccess, status)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for background manual backup to finish")
	}

	histMu.Lock()
	require.NotEmpty(t, historyPaths)
	assert.Contains(t, historyPaths[0], "archive-snap/backup_full_1_myvault_")
	histMu.Unlock()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	require.NoError(t, svc.Shutdown(shutdownCtx))
}

func TestBackupConfigRequest_CronStrategyAcceptsCron(t *testing.T) {
	req := &dto.BackupConfigRequest{
		Vault:          "main",
		Type:           "full",
		StorageIds:     "[1]",
		CronStrategy:   "cron",
		CronExpression: "0 3 * * *",
	}
	err := binding.Validator.ValidateStruct(req)
	assert.NoError(t, err)
}

func TestBackupService_ExportArchiveFiles_RejectsPathTraversal(t *testing.T) {
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	storageSvc := &backupStorageStub{}

	vault := &domain.Vault{ID: 10, Name: "notes"}
	vaultRepo.On("GetByID", mock.Anything, int64(10), int64(1)).Return(vault, nil)
	noteRepo.On("List", mock.Anything, int64(10), 1, backupResourcePageSize, int64(1), "", false, "", false, "", "", mock.Anything).
		Return([]*domain.Note{
			{ID: 1, Path: "../../../../outside_pwned.md", Content: "evil", Mtime: 1000},
		}, nil)

	svc := &backupService{
		backupRepo:     backupRepo,
		noteRepo:       noteRepo,
		folderRepo:     new(domainmocks.MockFolderRepository),
		fileRepo:       fileRepo,
		vaultRepo:      vaultRepo,
		storageService: storageSvc,
		logger:         zap.NewNop(),
		syncTimers:     make(map[int64]*time.Timer),
		runningTasks:   make(map[int64]runningBackupTask),
	}

	parent := t.TempDir()
	targetDir := filepath.Join(parent, "work")
	require.NoError(t, os.MkdirAll(targetDir, 0o755))

	_, _, err := svc.exportArchiveFiles(context.Background(), 1, 10, targetDir, false, time.Time{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsafe backup path")

	_, statErr := os.Stat(filepath.Join(parent, "outside_pwned.md"))
	assert.True(t, os.IsNotExist(statErr), "escaped file must not be written outside targetDir")
}

func TestBackupService_ScopeLocalFSStorage_And_RunArchiveVaultSanitization(t *testing.T) {
	_, err := scopeLocalFSStorage(1, 2, &dto.StorageDTO{
		ID:         1,
		Type:       pkgstorage.LOCAL,
		CustomPath: "../../../../../../root/.ssh/authorized_keys",
	})
	require.Error(t, err)

	scoped, err := scopeLocalFSStorage(7, 9, &dto.StorageDTO{
		ID:         1,
		Type:       pkgstorage.LOCAL,
		CustomPath: "my-backups",
	})
	require.NoError(t, err)
	assert.Equal(t, "7/9/my-backups", scoped.CustomPath)

	// Verify runArchive sanitizes vaultName when building zipPath inside staging dir
	backupRepo := new(domainmocks.MockBackupRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)

	parent := t.TempDir()
	saveDir := filepath.Join(parent, "uploads")
	tempRoot := filepath.Join(parent, "temp")
	storageSvc := &backupStorageStub{
		storages: map[int64]*dto.StorageDTO{
			1: {ID: 1, Type: pkgstorage.LOCAL, CustomPath: "arc", IsEnabled: true},
		},
	}

	vault := &domain.Vault{ID: 10, Name: "../../evil_vault"}
	vaultRepo.On("GetByID", mock.Anything, int64(10), int64(1)).Return(vault, nil)
	noteRepo.On("List", mock.Anything, int64(10), 1, backupResourcePageSize, int64(1), "", false, "", false, "", "", mock.Anything).
		Return([]*domain.Note{
			{ID: 1, Path: "hello.md", Content: "hi", Mtime: 1000},
		}, nil)
	fileRepo.On("List", mock.Anything, int64(10), 1, backupResourcePageSize, int64(1), "", false, "", "").
		Return([]*domain.File{}, nil)
	backupRepo.On("CreateHistory", mock.Anything, mock.AnythingOfType("*domain.BackupHistory"), int64(1)).
		Return(&domain.BackupHistory{ID: 1, UID: 1}, nil)

	svc := &backupService{
		backupRepo:     backupRepo,
		noteRepo:       noteRepo,
		folderRepo:     new(domainmocks.MockFolderRepository),
		fileRepo:       fileRepo,
		vaultRepo:      vaultRepo,
		storageService: storageSvc,
		storageConfig: &config.StorageConfig{
			LocalFS: config.StorageLocalFSConfig{IsEnabled: true, SavePath: saveDir},
		},
		tempPath:     tempRoot,
		logger:       zap.NewNop(),
		syncTimers:   make(map[int64]*time.Timer),
		runningTasks: make(map[int64]runningBackupTask),
	}

	workDir := filepath.Join(tempRoot, "work")
	require.NoError(t, os.MkdirAll(workDir, 0o755))

	count, _, err := svc.runArchive(context.Background(), &domain.BackupConfig{
		ID:         1,
		UID:        1,
		VaultID:    10,
		Type:       "full",
		StorageIds: "[1]",
	}, workDir, time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC), time.Time{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)

	// Confirm the sanitized name was used and uploaded under scoped localfs directory
	expectedPrefix := util.SanitizeFilenameComponent("../../evil_vault")
	entries, err := os.ReadDir(filepath.Join(saveDir, "1", "10", "arc"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Contains(t, entries[0].Name(), expectedPrefix)
}
