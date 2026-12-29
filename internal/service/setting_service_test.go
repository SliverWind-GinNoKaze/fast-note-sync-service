package service_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	servicemocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type statefulSettingRepoStub struct {
	*domainmocks.MockSettingRepository
	normPath string
	normHash string
	writes   int32
	active   int32
	overlap  int32
	badInput int32
}

func (r *statefulSettingRepoStub) GetByPathHash(ctx context.Context, ph string, vid, uid int64) (*domain.Setting, error) {
	if ph != r.normHash {
		atomic.StoreInt32(&r.badInput, 1)
	}
	if atomic.AddInt32(&r.active, 1) > 1 {
		atomic.StoreInt32(&r.overlap, 1)
	}
	time.Sleep(15 * time.Millisecond)
	return &domain.Setting{
		ID:          1,
		VaultID:     vid,
		Action:      domain.SettingActionModify,
		Path:        r.normPath,
		PathHash:    r.normHash,
		ContentHash: "old",
	}, nil
}

func (r *statefulSettingRepoStub) Update(ctx context.Context, s *domain.Setting, uid int64) (*domain.Setting, error) {
	if s.Path != r.normPath || s.PathHash != r.normHash || s.Mtime < 1700000000000 {
		atomic.StoreInt32(&r.badInput, 1)
	}
	atomic.AddInt32(&r.writes, 1)
	atomic.AddInt32(&r.active, -1)
	cp := *s
	return &cp, nil
}

func TestSettingService_ModifyOrCreate_SerializedByKeyedMutexAndNormalizes(t *testing.T) {
	ctx := context.Background()
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	normPath := ".obsidian/app.json"
	normHash := util.EncodeHash32(normPath)

	stubRepo := &statefulSettingRepoStub{
		MockSettingRepository: new(domainmocks.MockSettingRepository),
		normPath:              normPath,
		normHash:              normHash,
	}

	svc := service.NewSettingService(stubRepo, vaultSvc, nil, nil).WithClient("desktop", "Obsidian", "2.4.1")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _, err := svc.ModifyOrCreate(ctx, 1, &dto.SettingModifyOrCreateRequest{
			Vault:       "v1",
			Path:        ".obsidian\\app.json",
			Content:     `{"a":1}`,
			ContentHash: "h1",
			Mtime:       1700000001, // 10-digit seconds -> normalized to millis
			Ctime:       1700000000,
		}, true)
		assert.NoError(t, err)
	}()
	go func() {
		defer wg.Done()
		_, _, err := svc.ModifyOrCreate(ctx, 1, &dto.SettingModifyOrCreateRequest{
			Vault:       "v1",
			Path:        "/.obsidian/app.json",
			Content:     `{"a":2}`,
			ContentHash: "h2",
			Mtime:       1700000002,
			Ctime:       1700000000,
		}, true)
		assert.NoError(t, err)
	}()
	wg.Wait()

	assert.Zero(t, atomic.LoadInt32(&stubRepo.badInput), "path and timestamps must be normalized")
	assert.Equal(t, int32(2), atomic.LoadInt32(&stubRepo.writes), "both concurrent writes must execute (no singleflight drop)")
	assert.Zero(t, atomic.LoadInt32(&stubRepo.overlap), "same-key writes must serialize via KeyedMutex")
}

func TestSettingService_ModifyOrCreate_MtimeOnlyDoesNotBypassDelete(t *testing.T) {
	ctx := context.Background()
	settingRepo := new(domainmocks.MockSettingRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	path := ".obsidian/hotkeys.json"
	pathHash := util.EncodeHash32(path)
	settingRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(&domain.Setting{
		ID:          2,
		VaultID:     10,
		Action:      domain.SettingActionDelete,
		Path:        path,
		PathHash:    pathHash,
		ContentHash: "same",
		Mtime:       1700000000000,
	}, nil)
	settingRepo.On("Update", mock.Anything, mock.MatchedBy(func(s *domain.Setting) bool {
		return s.ID == 2 && s.Action == domain.SettingActionCreate && s.Mtime == 1700000005000
	}), int64(1)).Return(&domain.Setting{ID: 2, Action: domain.SettingActionCreate, Path: path, PathHash: pathHash}, nil)

	svc := service.NewSettingService(settingRepo, vaultSvc, nil, nil)
	_, got, err := svc.ModifyOrCreate(ctx, 1, &dto.SettingModifyOrCreateRequest{
		Vault:       "v1",
		Path:        path,
		PathHash:    pathHash,
		Content:     "{}",
		ContentHash: "same",
		Mtime:       1700000005000,
		Ctime:       1700000005000,
	}, true)
	require.NoError(t, err)
	assert.Equal(t, string(domain.SettingActionCreate), got.Action)
	settingRepo.AssertNotCalled(t, "UpdateActionMtime", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	settingRepo.AssertExpectations(t)
}

func TestSettingService_Rename_RejectsDeleted(t *testing.T) {
	ctx := context.Background()
	settingRepo := new(domainmocks.MockSettingRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	oldHash := util.EncodeHash32(".obsidian/old.json")
	settingRepo.On("GetByPathHash", mock.Anything, oldHash, int64(10), int64(1)).Return(&domain.Setting{
		ID:       3,
		Action:   domain.SettingActionDelete,
		Path:     ".obsidian/old.json",
		PathHash: oldHash,
	}, nil)

	svc := service.NewSettingService(settingRepo, vaultSvc, nil, nil)
	_, err := svc.Rename(ctx, 1, &dto.SettingRenameRequest{
		Vault:   "v1",
		OldPath: ".obsidian\\old.json",
		NewPath: ".obsidian\\new.json",
	})
	assert.ErrorIs(t, err, code.ErrorSettingNotFound)
}

func TestSettingService_CleanDuplicateSettings_ComparesCreateVsModify(t *testing.T) {
	ctx := context.Background()
	settingRepo := new(domainmocks.MockSettingRepository)

	settingRepo.On("ListByUpdatedTimestamp", mock.Anything, int64(0), int64(10), int64(1)).Return([]*domain.Setting{
		{ID: 1, PathHash: "h1", Action: domain.SettingActionModify, UpdatedTimestamp: 1000},
		{ID: 2, PathHash: "h1", Action: domain.SettingActionCreate, UpdatedTimestamp: 3000},
		{ID: 3, PathHash: "h1", Action: domain.SettingActionDelete, UpdatedTimestamp: 9000},
	}, nil)
	settingRepo.On("Delete", mock.Anything, int64(1), int64(1)).Return(nil)
	settingRepo.On("Delete", mock.Anything, int64(3), int64(1)).Return(nil)

	svc := service.NewSettingService(settingRepo, nil, nil, nil)
	err := svc.CleanDuplicateSettings(ctx, 1, 10)
	require.NoError(t, err)
	settingRepo.AssertExpectations(t)
}

func TestSettingService_UpdateCheck_MatchesUTF8AndUTF16NonASCIIHashes(t *testing.T) {
	ctx := context.Background()
	settingRepo := new(domainmocks.MockSettingRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	path := ".obsidian/plugins/demo/data.json"
	pathHash := util.EncodeHash32(path)
	content := `{"名称":"中文配置"}`
	utf16Hash := util.EncodeHash32(content)
	utf8Hash := util.EncodeHash32Bytes([]byte(content))
	require.NotEqual(t, utf16Hash, utf8Hash)

	settingRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(&domain.Setting{
		ID:          7,
		Action:      domain.SettingActionModify,
		Path:        path,
		PathHash:    pathHash,
		Content:     content,
		ContentHash: utf16Hash,
		Mtime:       1700000000000,
	}, nil)

	svc := service.NewSettingService(settingRepo, vaultSvc, nil, nil)
	mode, _, err := svc.UpdateCheck(ctx, 1, &dto.SettingUpdateCheckRequest{
		Vault:       "v1",
		Path:        path,
		PathHash:    pathHash,
		ContentHash: utf8Hash,
		Mtime:       1700000000000,
	})
	require.NoError(t, err)
	assert.Equal(t, "", mode, "UTF-8 byte hash of identical non-ASCII config must not trigger UpdateContent")
	settingRepo.AssertExpectations(t)
}
