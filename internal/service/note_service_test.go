// Package service_test contains black-box tests for the service layer.
// Package service_test 服务层的黑盒测试
package service_test

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	servicemocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// 回归测试：重命名（Rename）必须迁移 note_history 表的历史归属
// Regression: Rename must migrate note_history ownership from old note ID to new note ID
//
// 背景：noteService.Rename 会新建笔记记录（新 ID）并软删旧记录（Rename=1），
// 所有挂在旧 ID 上的关联数据（snapshot/version/share）都已迁移，唯独 note_history
// 表被遗漏，导致重命名后历史版本丢失。本次修复在 noteService.Migrate 中补充
// historyRepo.Migrate 调用。以下测试防止该迁移再次被遗漏。
// ---------------------------------------------------------------------------

func oldNoteFixture() *domain.Note {
	return &domain.Note{
		ID:                      137,
		VaultID:                 1,
		Action:                  domain.NoteActionDelete,
		Rename:                  1,
		FID:                     10,
		Path:                    "旧笔记.md",
		PathHash:                "oldpathhash",
		Content:                 "当前内容",
		ContentHash:             "currenthash",
		ContentLastSnapshot:     "上次快照",
		ContentLastSnapshotHash: "snapshothash",
		Version:                 5,
		ClientName:              "obsidian",
		ClientType:              "desktop",
		ClientVersion:           "2.4.0",
		Size:                    1024,
		Ctime:                   1000,
		Mtime:                   2000,
		UpdatedTimestamp:        3000,
	}
}

// newNoteSvc 构造 NoteService（vaultSvc/folderSvc 可为 nil，Migrate 级测试不需要它们）
func newNoteSvc(t *testing.T, noteRepo *domainmocks.MockNoteRepository, historyRepo *domainmocks.MockNoteHistoryRepository, vaultSvc service.VaultService, folderSvc service.FolderService) service.NoteService {
	t.Helper()
	var hr domain.NoteHistoryRepository
	if historyRepo != nil {
		hr = historyRepo
	}
	return service.NewNoteService(nil, noteRepo, nil, nil, nil, hr, vaultSvc, folderSvc, nil, nil, nil, nil)
}

// TestNoteService_Migrate_MigratesNoteHistory 验证 Migrate 会把旧笔记 ID 的历史迁移到新笔记 ID。
// 本次 bug 的直接回归测试：修复前 Migrate 从不调用 historyRepo.Migrate。
func TestNoteService_Migrate_MigratesNoteHistory(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	historyRepo := new(domainmocks.MockNoteHistoryRepository)

	oldNote := oldNoteFixture()

	noteRepo.On("GetMetaByID", mock.Anything, int64(137), int64(1)).Return(oldNote, nil)
	noteRepo.On("GetByID", mock.Anything, int64(137), int64(1)).Return(oldNote, nil)
	noteRepo.On("GetMetaByID", mock.Anything, int64(2048), int64(1)).Return(&domain.Note{ID: 2048, Version: 5}, nil)
	noteRepo.On("UpdateSnapshot", mock.Anything, oldNote.ContentLastSnapshot, oldNote.ContentLastSnapshotHash, oldNote.Version, int64(2048), int64(1)).Return(nil)
	// CountSizeSum 有 10 秒防抖 timer，测试窗口内不会触发，标记 Maybe
	noteRepo.On("CountSizeSum", mock.Anything, int64(1), int64(1)).Return(&domain.CountSizeResult{Count: 1, Size: 1024}, nil).Maybe()
	// 关键断言：历史迁移必须发生
	historyRepo.On("Migrate", mock.Anything, int64(137), int64(2048), int64(1)).Return(nil)

	svc := newNoteSvc(t, noteRepo, historyRepo, nil, nil)

	err := svc.Migrate(context.Background(), 137, 2048, 1)
	require.NoError(t, err)

	historyRepo.AssertCalled(t, "Migrate", mock.Anything, int64(137), int64(2048), int64(1))
	noteRepo.AssertCalled(t, "UpdateSnapshot", mock.Anything, oldNote.ContentLastSnapshot, oldNote.ContentLastSnapshotHash, oldNote.Version, int64(2048), int64(1))
	noteRepo.AssertNumberOfCalls(t, "UpdateDelete", 0)
	historyRepo.AssertExpectations(t)
	noteRepo.AssertExpectations(t)
}

// TestNoteService_Migrate_HistoryErrorWarnNotFail 验证历史迁移失败只告警、不阻断整个迁移流程
// （与 share 迁移失败的处理保持一致）。
func TestNoteService_Migrate_HistoryErrorWarnNotFail(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	historyRepo := new(domainmocks.MockNoteHistoryRepository)

	oldNote := oldNoteFixture()

	noteRepo.On("GetMetaByID", mock.Anything, int64(137), int64(1)).Return(oldNote, nil)
	noteRepo.On("GetByID", mock.Anything, int64(137), int64(1)).Return(oldNote, nil)
	noteRepo.On("GetMetaByID", mock.Anything, int64(2048), int64(1)).Return(&domain.Note{ID: 2048, Version: 5}, nil)
	noteRepo.On("UpdateSnapshot", mock.Anything, oldNote.ContentLastSnapshot, oldNote.ContentLastSnapshotHash, oldNote.Version, int64(2048), int64(1)).Return(nil)
	noteRepo.On("CountSizeSum", mock.Anything, int64(1), int64(1)).Return(&domain.CountSizeResult{Count: 1, Size: 1024}, nil)
	historyRepo.On("Migrate", mock.Anything, int64(137), int64(2048), int64(1)).Return(assert.AnError)

	svc := newNoteSvc(t, noteRepo, historyRepo, nil, nil)

	err := svc.Migrate(context.Background(), 137, 2048, 1)
	require.NoError(t, err)
	historyRepo.AssertCalled(t, "Migrate", mock.Anything, int64(137), int64(2048), int64(1))
}

// TestNoteService_Rename_MigratesNoteHistory 端到端回归：Rename 完成后，
// 旧笔记 ID 的历史和出链必须在旧路径可重用前完成迁移。
func TestNoteService_Rename_MigratesNoteHistory(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	historyRepo := new(domainmocks.MockNoteHistoryRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	folderSvc := new(servicemocks.MockFolderService)

	oldNote := oldNoteFixture()
	newNote := &domain.Note{
		ID:          2048,
		VaultID:     1,
		Action:      domain.NoteActionCreate,
		Path:        "新笔记.md",
		PathHash:    "newpathhash",
		FID:         10,
		Content:     oldNote.Content,
		ContentHash: oldNote.ContentHash,
		Version:     oldNote.Version,
		Ctime:       oldNote.Ctime,
		Mtime:       oldNote.Mtime,
	}

	// Rename 主流程依赖
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "obsidian-vault").Return(int64(1), nil)
	noteRepo.On("GetAllByPathHash", mock.Anything, "newpathhash", int64(1), int64(1)).Return(nil, nil)
	noteRepo.On("GetByPathHash", mock.Anything, "oldpathhash", int64(1), int64(1)).Return(oldNote, nil)
	folderSvc.On("EnsurePathFID", mock.Anything, int64(1), int64(1), "").Return(int64(10), nil)
	noteRepo.On("Rename", mock.Anything, oldNote, mock.AnythingOfType("*domain.Note"), int64(1)).Return(newNote, nil)
	fidDone := make(chan struct{})
	folderSvc.On("SyncResourceFID", mock.Anything, int64(1), int64(1), mock.Anything, mock.Anything).Run(func(mock.Arguments) { close(fidDone) }).Return(nil).Once()
	folderSvc.On("CleanupEmptyAncestors", mock.Anything, int64(1), int64(1), "旧笔记.md").Return(nil)

	linkRepo := new(domainmocks.MockNoteLinkRepository)
	linkRepo.On("DeleteBySourceNoteID", mock.Anything, int64(137), int64(1)).Return(nil).Once()
	linkRepo.On("DeleteBySourceNoteID", mock.Anything, int64(2048), int64(1)).Return(nil).Once()
	noteRepo.On("UpdateSnapshot", mock.Anything, oldNote.ContentLastSnapshot, oldNote.ContentLastSnapshotHash, oldNote.Version, int64(2048), int64(1)).Return(nil)
	noteRepo.On("CountSizeSum", mock.Anything, int64(1), int64(1)).Return(&domain.CountSizeResult{Count: 1, Size: 1024}, nil).Maybe()
	historyRepo.On("Migrate", mock.Anything, int64(137), int64(2048), int64(1)).Return(nil).Once()

	svc := service.NewNoteService(nil, noteRepo, linkRepo, nil, nil, historyRepo, vaultSvc, folderSvc, nil, nil, nil, nil)

	_, _, err := svc.Rename(context.Background(), 1, &dto.NoteRenameRequest{
		Vault:       "obsidian-vault",
		Path:        "新笔记.md",
		PathHash:    "newpathhash",
		OldPath:     "旧笔记.md",
		OldPathHash: "oldpathhash",
	})
	require.NoError(t, err)

	historyRepo.AssertExpectations(t)
	linkRepo.AssertExpectations(t)
	// Simulate a delayed migration after recreation of the original path.
	// 延迟到达的迁移任务不能再删除重建后的记录、出链或迁走新历史。
	rebuilt := &domain.Note{ID: 137, Action: domain.NoteActionCreate, Path: oldNote.Path}
	noteRepo.On("GetMetaByID", mock.Anything, int64(137), int64(1)).Return(rebuilt, nil).Once()
	require.NoError(t, svc.Migrate(context.Background(), 137, 2048, 1))
	noteRepo.AssertNumberOfCalls(t, "UpdateDelete", 0)
	linkRepo.AssertNumberOfCalls(t, "DeleteBySourceNoteID", 2)
	historyRepo.AssertNumberOfCalls(t, "Migrate", 1)

	// 确认 Rename 主流程 stub 全部命中
	noteRepo.AssertExpectations(t)
	vaultSvc.AssertExpectations(t)
	select {
	case <-fidDone:
	case <-time.After(2 * time.Second):
		t.Fatal("folder sync did not complete")
	}
	folderSvc.AssertExpectations(t)
}

func TestNoteService_ModifyOrCreate_SameMtimeAndHashReturnsNonNilDTO(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	path := "docs/hello.md"
	pathHash := util.EncodeHash32(path)
	existing := &domain.Note{
		ID:               42,
		VaultID:          10,
		Action:           domain.NoteActionModify,
		Path:             path,
		PathHash:         pathHash,
		Content:          "hello",
		ContentHash:      util.EncodeHash32("hello"),
		Mtime:            1700000000000,
		Ctime:            1699999000000,
		UpdatedTimestamp: 1700000001000,
	}
	noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(existing, nil)

	svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
	isNew, got, err := svc.ModifyOrCreate(context.Background(), 1, &dto.NoteModifyOrCreateRequest{
		Vault:       "v1",
		Path:        path,
		PathHash:    pathHash,
		Content:     "hello",
		ContentHash: existing.ContentHash,
		Mtime:       existing.Mtime,
		Ctime:       existing.Ctime,
	}, true)

	require.NoError(t, err)
	assert.False(t, isNew)
	require.NotNil(t, got, "identical mtime+contentHash must return non-nil DTO (#504)")
	assert.Equal(t, int64(42), got.ID)
	assert.Equal(t, existing.UpdatedTimestamp, got.UpdatedTimestamp)
	noteRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
}

func TestNoteService_ModifyOrCreate_TombstoneArbitrationAndMtimeOnlyDeleteGuard(t *testing.T) {
	path := "deleted.md"
	pathHash := util.EncodeHash32(path)
	contentHash := util.EncodeHash32("same content")

	t.Run("stale client rejected on UpdateCheck and ModifyOrCreate", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		tombstone := &domain.Note{
			ID:               7,
			VaultID:          10,
			Action:           domain.NoteActionDelete,
			Path:             path,
			PathHash:         pathHash,
			ContentHash:      contentHash,
			Mtime:            1700000000000,
			Ctime:            1700000000000,
			UpdatedTimestamp: 1700000500000, // deleted AFTER client's mtime/ctime
		}
		noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(tombstone, nil)

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)

		mode, checkDTO, err := svc.UpdateCheck(context.Background(), 1, &dto.NoteUpdateCheckRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			ContentHash: contentHash,
			Mtime:       1700000100000,
			Ctime:       1700000000000,
		})
		require.NoError(t, err)
		assert.Equal(t, "Delete", mode)
		require.NotNil(t, checkDTO)
		assert.Equal(t, string(domain.NoteActionDelete), checkDTO.Action)

		// Also verify mtime > tombstone.Mtime (same contentHash) does NOT enter mtime-only branch!
		isNew, resDTO, err := svc.ModifyOrCreate(context.Background(), 1, &dto.NoteModifyOrCreateRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			Content:     "same content",
			ContentHash: contentHash,
			Mtime:       1700000100000, // > tombstone.Mtime but <= tombstone.UpdatedTimestamp
			Ctime:       1700000000000,
		}, true)
		require.NoError(t, err)
		assert.False(t, isNew)
		require.NotNil(t, resDTO)
		assert.Equal(t, string(domain.NoteActionDelete), resDTO.Action)
		noteRepo.AssertNotCalled(t, "UpdateActionMtime", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		noteRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("double-zero client timestamps are explicitly rejected as stale", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(&domain.Note{
			ID: 7, Path: path, Action: domain.NoteActionDelete, UpdatedTimestamp: 1700000500000,
		}, nil)
		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		mode, checkDTO, err := svc.UpdateCheck(context.Background(), 1, &dto.NoteUpdateCheckRequest{
			Vault: "v1", Path: path, ContentHash: contentHash,
		})
		require.NoError(t, err)
		assert.Equal(t, "Delete", mode)
		require.NotNil(t, checkDTO)
		assert.Equal(t, string(domain.NoteActionDelete), checkDTO.Action)
	})

	t.Run("5-minute clock-skew tolerance allows slow-clock recreate within window and rejects older", func(t *testing.T) {
		deletedAt := int64(1700000500000)
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(&domain.Note{
			ID: 7, Path: path, Action: domain.NoteActionDelete, UpdatedTimestamp: deletedAt,
		}, nil)
		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)

		// 3 minutes before deletion -> within 5m tolerance -> allowed to revive
		modeWithin, _, err := svc.UpdateCheck(context.Background(), 1, &dto.NoteUpdateCheckRequest{
			Vault: "v1", Path: path, ContentHash: contentHash,
			Mtime: deletedAt - 3*60*1000,
			Ctime: deletedAt - 10*60*1000,
		})
		require.NoError(t, err)
		assert.Equal(t, "Create", modeWithin)

		// 6 minutes before deletion (both mtime & ctime) -> outside 5m tolerance -> rejected
		modeOutside, outsideDTO, err := svc.UpdateCheck(context.Background(), 1, &dto.NoteUpdateCheckRequest{
			Vault: "v1", Path: path, ContentHash: contentHash,
			Mtime: deletedAt - 6*60*1000,
			Ctime: deletedAt - 6*60*1000,
		})
		require.NoError(t, err)
		assert.Equal(t, "Delete", modeOutside)
		require.NotNil(t, outsideDTO)
	})

	t.Run("missing tombstone timestamp does not block create", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(&domain.Note{
			ID: 7, Path: path, Action: domain.NoteActionDelete, UpdatedTimestamp: 0,
		}, nil)
		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		mode, _, err := svc.UpdateCheck(context.Background(), 1, &dto.NoteUpdateCheckRequest{
			Vault: "v1", Path: path, ContentHash: contentHash,
		})
		require.NoError(t, err)
		assert.Equal(t, "Create", mode)
	})

	t.Run("recreate after delete with newer mtime succeeds and does not hit mtime-only", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		tombstone := &domain.Note{
			ID:               7,
			VaultID:          10,
			Action:           domain.NoteActionDelete,
			Path:             path,
			PathHash:         pathHash,
			ContentHash:      contentHash,
			Mtime:            1700000000000,
			UpdatedTimestamp: 1700000500000,
		}
		noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(tombstone, nil)
		noteRepo.On("Update", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
			return n.ID == 7 && n.Action == domain.NoteActionCreate && n.Mtime == 1700000900000
		}), int64(1)).Return(&domain.Note{ID: 7, Action: domain.NoteActionCreate, Path: path, PathHash: pathHash, Mtime: 1700000900000}, nil)
		noteRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		_, resDTO, err := svc.ModifyOrCreate(context.Background(), 1, &dto.NoteModifyOrCreateRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			Content:     "same content",
			ContentHash: contentHash,
			Mtime:       1700000900000, // newer than tombstone.UpdatedTimestamp
			Ctime:       1700000900000,
		}, true)
		require.NoError(t, err)
		require.NotNil(t, resDTO)
		assert.Equal(t, string(domain.NoteActionCreate), resDTO.Action)
		noteRepo.AssertNotCalled(t, "UpdateActionMtime", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		noteRepo.AssertExpectations(t)
	})

	t.Run("REST explicit recreate (mtimeCheck=false) always succeeds", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		tombstone := &domain.Note{
			ID:               7,
			VaultID:          10,
			Action:           domain.NoteActionDelete,
			Path:             path,
			PathHash:         pathHash,
			UpdatedTimestamp: 1700000500000,
		}
		noteRepo.On("GetAllByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(tombstone, nil)
		noteRepo.On("Update", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
			return n.ID == 7 && n.Action == domain.NoteActionCreate
		}), int64(1)).Return(&domain.Note{ID: 7, Action: domain.NoteActionCreate, Path: path, PathHash: pathHash}, nil)
		noteRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		_, resDTO, err := svc.ModifyOrCreate(context.Background(), 1, &dto.NoteModifyOrCreateRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			Content:     "recreated",
			ContentHash: util.EncodeHash32("recreated"),
			Mtime:       1700000100000, // older than tombstone, but mtimeCheck=false
			Ctime:       1700000100000,
		}, false)
		require.NoError(t, err)
		require.NotNil(t, resDTO)
		assert.Equal(t, string(domain.NoteActionCreate), resDTO.Action)
		noteRepo.AssertExpectations(t)
	})
}

func TestNoteService_Delete_IdempotentAndGhostNoteAndCleansLinks(t *testing.T) {
	path := "dir\\ghost.md"
	normPath := "dir/ghost.md"
	normHash := util.EncodeHash32(normPath)

	t.Run("not found returns idempotent deleted DTO", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		noteRepo.On("GetMetaByPathHash", mock.Anything, normHash, int64(10), int64(1), true).Return(nil, gorm.ErrRecordNotFound)

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		got, err := svc.Delete(context.Background(), 1, &dto.NoteDeleteRequest{Vault: "v1", Path: path})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, string(domain.NoteActionDelete), got.Action)
		assert.Equal(t, normPath, got.Path)
		assert.Equal(t, normHash, got.PathHash)
	})

	t.Run("already deleted returns idempotent deleted DTO without UpdateDelete", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		noteRepo.On("GetMetaByPathHash", mock.Anything, normHash, int64(10), int64(1), true).Return(&domain.Note{
			ID:               9,
			Action:           domain.NoteActionDelete,
			Path:             normPath,
			PathHash:         normHash,
			UpdatedTimestamp: 1700000123000,
		}, nil)

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		got, err := svc.Delete(context.Background(), 1, &dto.NoteDeleteRequest{Vault: "v1", Path: normPath, PathHash: normHash})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, string(domain.NoteActionDelete), got.Action)
		assert.Equal(t, int64(1700000123000), got.UpdatedTimestamp)
		noteRepo.AssertNotCalled(t, "UpdateDelete", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("active ghost note deleted via Meta and cleans note links", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		linkRepo := new(domainmocks.MockNoteLinkRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		noteRepo.On("GetMetaByPathHash", mock.Anything, normHash, int64(10), int64(1), true).Return(&domain.Note{
			ID:       99,
			VaultID:  10,
			Action:   domain.NoteActionCreate,
			Path:     normPath,
			PathHash: normHash,
		}, nil)
		noteRepo.On("UpdateDelete", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
			return n.ID == 99 && n.Action == domain.NoteActionDelete
		}), int64(1)).Return(nil)
		linkRepo.On("DeleteBySourceNoteID", mock.Anything, int64(99), int64(1)).Return(nil)

		svc := service.NewNoteService(nil, noteRepo, linkRepo, nil, nil, nil, vaultSvc, nil, nil, nil, nil, nil)
		got, err := svc.Delete(context.Background(), 1, &dto.NoteDeleteRequest{Vault: "v1", Path: path})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, string(domain.NoteActionDelete), got.Action)
		linkRepo.AssertCalled(t, "DeleteBySourceNoteID", mock.Anything, int64(99), int64(1))
		noteRepo.AssertExpectations(t)
	})
}

func TestNoteService_Rename_SetsSizeCtimeAndPreservesHigherVersionAndMigratesLinks(t *testing.T) {
	t.Run("rename reuse deleted sets Size and Ctime", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		folderSvc := new(servicemocks.MockFolderService)

		oldPath := "a\\old.md"
		newPath := "b\\new.md"
		oldNorm := "a/old.md"
		newNorm := "b/new.md"
		oldHash := util.EncodeHash32(oldNorm)
		newHash := util.EncodeHash32(newNorm)

		oldNote := &domain.Note{
			ID:          10,
			VaultID:     1,
			Action:      domain.NoteActionModify,
			Path:        oldNorm,
			PathHash:    oldHash,
			Content:     "hello world!", // 12 bytes
			ContentHash: util.EncodeHash32("hello world!"),
			Ctime:       1700000000000,
			Mtime:       1700000005000,
			Version:     3,
		}
		deletedTarget := &domain.Note{
			ID:       20,
			VaultID:  1,
			Action:   domain.NoteActionDelete,
			Path:     newNorm,
			PathHash: newHash,
			Size:     0,
			Ctime:    0,
		}

		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(1), nil)
		noteRepo.On("GetAllByPathHash", mock.Anything, newHash, int64(1), int64(1)).Return(deletedTarget, nil)
		noteRepo.On("GetByPathHash", mock.Anything, oldHash, int64(1), int64(1)).Return(oldNote, nil)
		folderSvc.On("EnsurePathFID", mock.Anything, int64(1), int64(1), "b").Return(int64(5), nil)
		noteRepo.On("Rename", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
			return n.ID == 10 && n.Action == domain.NoteActionDelete && n.Rename == 1
		}), mock.MatchedBy(func(n *domain.Note) bool {
			return n.ID == 20 && n.Action == domain.NoteActionCreate && n.Size == 12 && n.Ctime == 1700000000000 && n.Path == newNorm
		}), int64(1)).Return(&domain.Note{
			ID:       20,
			Action:   domain.NoteActionCreate,
			Path:     newNorm,
			PathHash: newHash,
			Size:     12,
			Ctime:    1700000000000,
			Mtime:    1700000005000,
		}, nil)
		folderSvc.On("SyncResourceFID", mock.Anything, int64(1), int64(1), mock.Anything, mock.Anything).Return(nil).Maybe()
		folderSvc.On("CleanupEmptyAncestors", mock.Anything, int64(1), int64(1), oldNorm).Return(nil)
		noteRepo.On("UpdateSnapshot", mock.Anything, mock.Anything, mock.Anything, int64(3), int64(20), int64(1)).Return(nil).Once()

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, folderSvc)
		_, newDTO, err := svc.Rename(context.Background(), 1, &dto.NoteRenameRequest{
			Vault:   "v1",
			OldPath: oldPath,
			Path:    newPath,
		})
		require.NoError(t, err)
		require.NotNil(t, newDTO)
		assert.Equal(t, int64(12), newDTO.Size)
		assert.Equal(t, int64(1700000000000), newDTO.Ctime)
		assert.Equal(t, newNorm, newDTO.Path)
		noteRepo.AssertExpectations(t)
	})

	t.Run("Migrate preserves higher newNote version and syncs note links", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		linkRepo := new(domainmocks.MockNoteLinkRepository)

		oldNote := oldNoteFixture()
		oldNote.Content = "See [[TargetNote]]"
		oldNote.ContentHash = util.EncodeHash32(oldNote.Content)
		oldNote.Version = 5

		noteRepo.On("GetMetaByID", mock.Anything, int64(137), int64(1)).Return(oldNote, nil)
		noteRepo.On("GetByID", mock.Anything, int64(137), int64(1)).Return(oldNote, nil)
		noteRepo.On("GetMetaByID", mock.Anything, int64(2048), int64(1)).Return(&domain.Note{
			ID:          2048,
			Version:     8, // incremented concurrently after rename!
			ContentHash: oldNote.ContentHash,
		}, nil)
		// Must preserve version 8 instead of regressing to oldNote.Version (5)
		noteRepo.On("UpdateSnapshot", mock.Anything, oldNote.ContentLastSnapshot, oldNote.ContentLastSnapshotHash, int64(8), int64(2048), int64(1)).Return(nil)
		linkRepo.On("DeleteBySourceNoteID", mock.Anything, int64(2048), int64(1)).Return(nil)
		linkRepo.On("CreateBatch", mock.Anything, mock.MatchedBy(func(links []*domain.NoteLink) bool {
			return len(links) == 1 && links[0].SourceNoteID == 2048 && links[0].TargetPath == "TargetNote"
		}), int64(1)).Return(nil)

		svc := service.NewNoteService(nil, noteRepo, linkRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		err := svc.Migrate(context.Background(), 137, 2048, 1)
		require.NoError(t, err)
		noteRepo.AssertExpectations(t)
		linkRepo.AssertExpectations(t)
	})
}

type statefulNoteRepoStub struct {
	*domainmocks.MockNoteRepository
	mu              sync.Mutex
	storedContent   string
	activeWriters   int32
	overlapDetected int32
}

func (r *statefulNoteRepoStub) GetByPathHash(ctx context.Context, pathHash string, vaultID, uid int64) (*domain.Note, error) {
	if atomic.AddInt32(&r.activeWriters, 1) > 1 {
		atomic.StoreInt32(&r.overlapDetected, 1)
	}
	time.Sleep(10 * time.Millisecond)
	r.mu.Lock()
	c := r.storedContent
	r.mu.Unlock()
	return &domain.Note{ID: 1, VaultID: vaultID, Action: domain.NoteActionModify, Path: "note.md", PathHash: pathHash, Content: c}, nil
}

func (r *statefulNoteRepoStub) Update(ctx context.Context, n *domain.Note, uid int64) (*domain.Note, error) {
	r.mu.Lock()
	r.storedContent = n.Content
	r.mu.Unlock()
	atomic.AddInt32(&r.activeWriters, -1)
	cp := *n
	return &cp, nil
}

func TestNoteService_PatchFrontmatterAndPrependContent_PreservingAndConcurrentSafe(t *testing.T) {
	path := "note.md"
	pathHash := util.EncodeHash32(path)
	rawContent := "---\r\n# header comment\r\nz_key: \"keep\" # inline\r\na_key: [one, two]\r\n---\r\nBody line\r\n"

	t.Run("PrependContent preserves frontmatter bytes verbatim", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		note := &domain.Note{ID: 1, VaultID: 10, Action: domain.NoteActionCreate, Path: path, PathHash: pathHash, Content: rawContent, Ctime: 1000}
		noteRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(note, nil)
		expectedContent := "---\r\n# header comment\r\nz_key: \"keep\" # inline\r\na_key: [one, two]\r\n---\r\nPrepended\r\nBody line\r\n"
		noteRepo.On("Update", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
			return n.Content == expectedContent
		}), int64(1)).Return(&domain.Note{ID: 1, Content: expectedContent}, nil)
		noteRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		got, err := svc.PrependContent(context.Background(), 1, &dto.NotePrependRequest{
			Vault:   "v1",
			Path:    path,
			Content: "Prepended\r\n",
		})
		require.NoError(t, err)
		assert.Equal(t, expectedContent, got.Content)
		noteRepo.AssertExpectations(t)
	})

	t.Run("PatchFrontmatter short-circuits when unchanged", func(t *testing.T) {
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		note := &domain.Note{ID: 1, VaultID: 10, Action: domain.NoteActionCreate, Path: path, PathHash: pathHash, Content: rawContent, Ctime: 1000}
		noteRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(note, nil)

		svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
		got, err := svc.PatchFrontmatter(context.Background(), 1, &dto.NotePatchFrontmatterRequest{
			Vault:   "v1",
			Path:    path,
			Updates: map[string]interface{}{"z_key": "keep"},
		})
		require.NoError(t, err)
		assert.Equal(t, rawContent, got.Content)
		noteRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("Concurrent AppendContent serialized by kmu without lost updates", func(t *testing.T) {
		baseMock := new(domainmocks.MockNoteRepository)
		baseMock.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()
		stubRepo := &statefulNoteRepoStub{
			MockNoteRepository: baseMock,
			storedContent:      "start",
		}
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		svc := service.NewNoteService(nil, stubRepo, nil, nil, nil, nil, vaultSvc, nil, nil, nil, nil, nil)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := svc.AppendContent(context.Background(), 1, &dto.NoteAppendRequest{Vault: "v1", Path: path, Content: "-A"})
			assert.NoError(t, err)
		}()
		go func() {
			defer wg.Done()
			_, err := svc.AppendContent(context.Background(), 1, &dto.NoteAppendRequest{Vault: "v1", Path: path, Content: "-B"})
			assert.NoError(t, err)
		}()
		wg.Wait()

		assert.Zero(t, atomic.LoadInt32(&stubRepo.overlapDetected), "concurrent AppendContent must be serialized by s.kmu")
		stubRepo.mu.Lock()
		finalContent := stubRepo.storedContent
		stubRepo.mu.Unlock()
		assert.Contains(t, finalContent, "-A")
		assert.Contains(t, finalContent, "-B")
	})
}

func TestNoteService_CleanDuplicateNotes_UsesMetaAndComparesCreateVsModify(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	userRepo := new(domainmocks.MockUserRepository)
	vaultSvc := new(servicemocks.MockVaultService)

	// delete (ts=5000) is strictly newer than create (ts=3000) and modify (ts=1000) -> must keep delete (ID=3) so deleted notes are not resurrected
	notes := []*domain.Note{
		{ID: 1, Path: "dup.md", PathHash: "h1", Action: domain.NoteActionModify, UpdatedTimestamp: 1000},
		{ID: 2, Path: "dup.md", PathHash: "h1", Action: domain.NoteActionCreate, UpdatedTimestamp: 3000},
		{ID: 3, Path: "dup.md", PathHash: "h1", Action: domain.NoteActionDelete, UpdatedTimestamp: 5000},
	}

	userRepo.On("GetAllUIDs", mock.Anything).Return([]int64{1}, nil)
	vaultSvc.On("List", mock.Anything, int64(1)).Return([]*dto.VaultDTO{{ID: 10}}, nil)
	noteRepo.On("ListByUpdatedTimestampMeta", mock.Anything, int64(0), int64(10), int64(1)).Return(notes, nil)
	noteRepo.On("Delete", mock.Anything, int64(1), int64(10), int64(1)).Return(nil)
	noteRepo.On("Delete", mock.Anything, int64(2), int64(10), int64(1)).Return(nil)

	// Also verify WithClient preserves userRepo (no nil panic on CleanDuplicateNotesAll!)
	svc := service.NewNoteService(userRepo, noteRepo, nil, nil, nil, nil, vaultSvc, nil, nil, nil, nil, nil).
		WithClient("web", "browser", "1.0")

	err := svc.CleanDuplicateNotesAll(context.Background())
	require.NoError(t, err)
	noteRepo.AssertExpectations(t)
	userRepo.AssertExpectations(t)
}

func TestNoteService_List_UsesListMetaAndNormalization(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	noteRepo.On("ListMeta", mock.Anything, int64(10), 1, 20, int64(1), "", false, "", false, "", "").
		Return([]*domain.Note{{ID: 1, Path: "ghost.md", Size: 10}}, nil)
	noteRepo.On("ListCount", mock.Anything, int64(10), int64(1), "", false, "", false, []string(nil)).
		Return(int64(1), nil)

	svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
	list, count, err := svc.List(context.Background(), 1, &dto.NoteListRequest{Vault: "v1"}, &app.Pager{Page: 1, PageSize: 20})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	require.Len(t, list, 1)
	assert.Equal(t, "ghost.md", list[0].Path)
	noteRepo.AssertNotCalled(t, "List", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	noteRepo.AssertExpectations(t)
}

func TestNoteService_Normalization_PathAndSecondsTimestamp(t *testing.T) {
	noteRepo := new(domainmocks.MockNoteRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	normPath := "folder/sub/note.md"
	normHash := util.EncodeHash32(normPath)
	// Simulate ghost note lookup fallback on non-NotFound error
	noteRepo.On("GetAllByPathHash", mock.Anything, normHash, int64(10), int64(1)).Return(nil, os.ErrNotExist)
	noteRepo.On("GetMetaByPathHash", mock.Anything, normHash, int64(10), int64(1), true).Return(nil, gorm.ErrRecordNotFound)
	noteRepo.On("Create", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
		return n.Path == normPath && n.PathHash == normHash && n.Mtime == 1700000000000 && n.Ctime == 1699999000000
	}), int64(1)).Return(&domain.Note{ID: 1, Path: normPath, PathHash: normHash, Mtime: 1700000000000, Ctime: 1699999000000}, nil)
	noteRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

	svc := newNoteSvc(t, noteRepo, nil, vaultSvc, nil)
	isNew, got, err := svc.ModifyOrCreate(context.Background(), 1, &dto.NoteModifyOrCreateRequest{
		Vault:       "v1",
		Path:        "/folder\\sub//note.md",
		PathHash:    "wrong-old-hash",
		Content:     "abc",
		ContentHash: util.EncodeHash32("abc"),
		Mtime:       1700000000, // 10-digit seconds -> normalized to millis
		Ctime:       1699999000, // 10-digit seconds -> normalized to millis
	}, true)
	require.NoError(t, err)
	assert.True(t, isNew)
	assert.Equal(t, normPath, got.Path)
	assert.Equal(t, int64(1700000000000), got.Mtime)
	assert.Equal(t, int64(1699999000000), got.Ctime)
	noteRepo.AssertExpectations(t)

	// Verify code import used
	_ = code.ErrorNoteNotFound
}
