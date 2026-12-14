package service_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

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
	"gorm.io/gorm"
)

func TestFileService_Delete_IdempotentAndUsesUpdateDelete(t *testing.T) {
	ctx := context.Background()
	rawPath := "assets\\missing.png"
	normPath := "assets/missing.png"
	normHash := util.EncodeHash32(normPath)

	t.Run("not found returns idempotent deleted DTO", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		fileRepo.On("GetByPathHash", mock.Anything, normHash, int64(10), int64(1)).Return(nil, gorm.ErrRecordNotFound)

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
		got, err := svc.Delete(ctx, 1, &dto.FileDeleteRequest{Vault: "v1", Path: rawPath})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, string(domain.FileActionDelete), got.Action)
		assert.Equal(t, normPath, got.Path)
		assert.Equal(t, normHash, got.PathHash)
	})

	t.Run("already deleted returns idempotent deleted DTO", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		fileRepo.On("GetByPathHash", mock.Anything, normHash, int64(10), int64(1)).Return(&domain.File{
			ID:               5,
			Action:           domain.FileActionDelete,
			Path:             normPath,
			PathHash:         normHash,
			UpdatedTimestamp: 1700000111000,
		}, nil)

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
		got, err := svc.Delete(ctx, 1, &dto.FileDeleteRequest{Vault: "v1", Path: normPath, PathHash: normHash})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, string(domain.FileActionDelete), got.Action)
		assert.Equal(t, int64(1700000111000), got.UpdatedTimestamp)
		fileRepo.AssertNotCalled(t, "UpdateDelete", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("active file with missing file.dat uses UpdateDelete without ENOENT", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		fileRepo.On("GetByPathHash", mock.Anything, normHash, int64(10), int64(1)).Return(&domain.File{
			ID:       5,
			VaultID:  10,
			Action:   domain.FileActionCreate,
			Path:     normPath,
			PathHash: normHash,
			SavePath: "/nonexistent/f_5/file.dat",
		}, nil)
		fileRepo.On("UpdateDelete", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
			return f.ID == 5 && f.Action == domain.FileActionDelete && f.Rename == 0
		}), int64(1)).Return(nil)
		fileRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
		got, err := svc.Delete(ctx, 1, &dto.FileDeleteRequest{Vault: "v1", Path: rawPath})
		require.NoError(t, err)
		assert.Equal(t, string(domain.FileActionDelete), got.Action)
		fileRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
		fileRepo.AssertExpectations(t)
	})
}

func TestFileService_Restore_UsesUpdateMeta(t *testing.T) {
	ctx := context.Background()
	fileRepo := new(domainmocks.MockFileRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	path := "assets/pic.png"
	pathHash := util.EncodeHash32(path)
	deleted := &domain.File{
		ID:       8,
		VaultID:  10,
		Action:   domain.FileActionDelete,
		Path:     path,
		PathHash: pathHash,
		SavePath: "/nonexistent/f_8/file.dat",
	}
	fileRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(deleted, nil)
	fileRepo.On("UpdateMeta", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
		return f.ID == 8 && f.Action == domain.FileActionModify && f.Rename == 0
	}), int64(1)).Return(&domain.File{ID: 8, Action: domain.FileActionModify, Path: path, PathHash: pathHash}, nil)
	fileRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

	svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
	got, err := svc.Restore(ctx, 1, &dto.FileRestoreRequest{Vault: "v1", Path: "assets\\pic.png"})
	require.NoError(t, err)
	assert.Equal(t, string(domain.FileActionModify), got.Action)
	fileRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
	fileRepo.AssertExpectations(t)
}

func TestFileService_UpdateCheckAndUpdateOrCreate_TombstoneAndMtimeOnlyGuard(t *testing.T) {
	ctx := context.Background()
	path := "img.png"
	pathHash := util.EncodeHash32(path)
	contentHash := "hash123"

	t.Run("stale client blocked by tombstone in UpdateCheck and UpdateOrCreate", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		tombstone := &domain.File{
			ID:               3,
			VaultID:          10,
			Action:           domain.FileActionDelete,
			Path:             path,
			PathHash:         pathHash,
			ContentHash:      contentHash,
			Mtime:            1700000000000,
			Ctime:            1700000000000,
			UpdatedTimestamp: 1700000500000,
		}
		fileRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(tombstone, nil)

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)

		mode, checkDTO, err := svc.UpdateCheck(ctx, 1, &dto.FileUpdateCheckRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			ContentHash: contentHash,
			Mtime:       1700000100, // 10-digit seconds -> 1700000100000 <= tombstone
			Ctime:       1700000000, // 10-digit seconds -> 1700000000000 <= tombstone
		})
		require.NoError(t, err)
		assert.Equal(t, "Delete", mode)
		require.NotNil(t, checkDTO)
		assert.Equal(t, string(domain.FileActionDelete), checkDTO.Action)

		isNew, resDTO, err := svc.UpdateOrCreate(ctx, 1, &dto.FileUpdateRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			ContentHash: contentHash,
			Mtime:       1700000100000, // > tombstone.Mtime but <= tombstone.UpdatedTimestamp
			Ctime:       1700000000000,
		}, true)
		require.NoError(t, err)
		assert.False(t, isNew)
		require.NotNil(t, resDTO)
		assert.Equal(t, string(domain.FileActionDelete), resDTO.Action)
		fileRepo.AssertNotCalled(t, "UpdateActionMtime", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		fileRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("recreate after delete with newer mtime does not hit mtime-only", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		folderSvc := new(servicemocks.MockFolderService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)
		folderSvc.On("SyncResourceFID", mock.Anything, int64(1), int64(10), mock.Anything, mock.Anything).Return(nil).Maybe()

		tombstone := &domain.File{
			ID:               3,
			VaultID:          10,
			Action:           domain.FileActionDelete,
			Path:             path,
			PathHash:         pathHash,
			ContentHash:      contentHash,
			Mtime:            1700000000000,
			UpdatedTimestamp: 1700000500000,
		}
		fileRepo.On("GetByPathHash", mock.Anything, pathHash, int64(10), int64(1)).Return(tombstone, nil)
		fileRepo.On("Update", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
			return f.ID == 3 && f.Action == domain.FileActionCreate && f.Mtime == 1700000900000
		}), int64(1)).Return(&domain.File{ID: 3, Action: domain.FileActionCreate, Path: path, PathHash: pathHash, Mtime: 1700000900000}, nil)
		fileRepo.On("CountSizeSum", mock.Anything, int64(10), int64(1)).Return(&domain.CountSizeResult{}, nil).Maybe()

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, folderSvc, nil, nil, nil, nil)
		_, resDTO, err := svc.UpdateOrCreate(ctx, 1, &dto.FileUpdateRequest{
			Vault:       "v1",
			Path:        path,
			PathHash:    pathHash,
			ContentHash: contentHash,
			Mtime:       1700000900000,
			Ctime:       1700000900000,
		}, true)
		require.NoError(t, err)
		assert.Equal(t, string(domain.FileActionCreate), resDTO.Action)
		fileRepo.AssertNotCalled(t, "UpdateActionMtime", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
		fileRepo.AssertExpectations(t)
	})
}

func TestFileService_Rename_RejectsDeletedAndPreservesCtimeAndHandlesMissingDiskFile(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects renaming deleted file (#395)", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		oldHash := util.EncodeHash32("old.png")
		newHash := util.EncodeHash32("new.png")
		fileRepo.On("GetByPathHash", mock.Anything, newHash, int64(10), int64(1)).Return(nil, gorm.ErrRecordNotFound)
		fileRepo.On("GetByPathHash", mock.Anything, oldHash, int64(10), int64(1)).Return(&domain.File{
			ID:       1,
			Action:   domain.FileActionDelete,
			Path:     "old.png",
			PathHash: oldHash,
		}, nil)

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
		_, _, err := svc.Rename(ctx, 1, &dto.FileRenameRequest{Vault: "v1", OldPath: "old.png", Path: "new.png"})
		assert.ErrorIs(t, err, code.ErrorFileNotFound)
	})

	t.Run("ghost attachment rename reusing deleted target uses UpdateDelete + UpdateMeta and sets Ctime", func(t *testing.T) {
		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		folderSvc := new(servicemocks.MockFolderService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		oldHash := util.EncodeHash32("a/old.png")
		newHash := util.EncodeHash32("b/new.png")
		oldFile := &domain.File{
			ID:          1,
			VaultID:     10,
			Action:      domain.FileActionCreate,
			Path:        "a/old.png",
			PathHash:    oldHash,
			ContentHash: "ch1",
			SavePath:    "/does/not/exist/file.dat",
			Size:        4096,
			Ctime:       1690000000000,
			Mtime:       1700000000000,
		}
		deletedTarget := &domain.File{
			ID:       2,
			VaultID:  10,
			Action:   domain.FileActionDelete,
			Path:     "b/new.png",
			PathHash: newHash,
			Ctime:    0,
		}
		fileRepo.On("GetByPathHash", mock.Anything, newHash, int64(10), int64(1)).Return(deletedTarget, nil)
		fileRepo.On("GetByPathHash", mock.Anything, oldHash, int64(10), int64(1)).Return(oldFile, nil)
		fileRepo.On("UpdateDelete", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
			return f.ID == 1 && f.Action == domain.FileActionDelete && f.Rename == 1
		}), int64(1)).Return(nil)
		folderSvc.On("EnsurePathFID", mock.Anything, int64(1), int64(10), "b").Return(int64(7), nil)
		fileRepo.On("UpdateMeta", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
			return f.ID == 2 && f.Action == domain.FileActionCreate && f.Ctime == 1690000000000 && f.Size == 4096
		}), int64(1)).Return(&domain.File{ID: 2, Action: domain.FileActionCreate, Path: "b/new.png", PathHash: newHash, Ctime: 1690000000000, Size: 4096}, nil)
		folderSvc.On("SyncResourceFID", mock.Anything, int64(1), int64(10), mock.Anything, mock.Anything).Return(nil).Maybe()
		folderSvc.On("CleanupEmptyAncestors", mock.Anything, int64(1), int64(10), "a/old.png").Return(nil)

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, folderSvc, nil, nil, nil, nil)
		gotOld, gotNew, err := svc.Rename(ctx, 1, &dto.FileRenameRequest{Vault: "v1", OldPath: "a\\old.png", Path: "b\\new.png"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), gotOld.ID)
		assert.Equal(t, int64(2), gotNew.ID)
		assert.Equal(t, int64(1690000000000), gotNew.Ctime)
		fileRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
		fileRepo.AssertExpectations(t)
	})

	t.Run("real disk file rename passes SavePath to Create", func(t *testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "file.dat")
		require.NoError(t, os.WriteFile(tmpFile, []byte("binary"), 0644))

		fileRepo := new(domainmocks.MockFileRepository)
		vaultSvc := new(servicemocks.MockVaultService)
		vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

		oldHash := util.EncodeHash32("old.png")
		newHash := util.EncodeHash32("new.png")
		fileRepo.On("GetByPathHash", mock.Anything, newHash, int64(10), int64(1)).Return(nil, gorm.ErrRecordNotFound)
		fileRepo.On("GetByPathHash", mock.Anything, oldHash, int64(10), int64(1)).Return(&domain.File{
			ID:       1,
			VaultID:  10,
			Action:   domain.FileActionCreate,
			Path:     "old.png",
			PathHash: oldHash,
			SavePath: tmpFile,
			Size:     6,
			Ctime:    1000,
			Mtime:    2000,
		}, nil)
		fileRepo.On("UpdateDelete", mock.Anything, mock.Anything, int64(1)).Return(nil)
		fileRepo.On("Create", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
			return f.SavePath == tmpFile && f.Path == "new.png" && f.Ctime == 1000
		}), int64(1)).Return(&domain.File{ID: 2, Action: domain.FileActionCreate, Path: "new.png", PathHash: newHash}, nil)

		svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
		_, gotNew, err := svc.Rename(ctx, 1, &dto.FileRenameRequest{Vault: "v1", OldPath: "old.png", Path: "new.png"})
		require.NoError(t, err)
		assert.Equal(t, "new.png", gotNew.Path)
		fileRepo.AssertExpectations(t)
	})
}

func TestFileService_ResolveEmbedLinks_UnescapesPercentEncodedFilenameFallback(t *testing.T) {
	ctx := context.Background()
	fileRepo := new(domainmocks.MockFileRepository)
	vaultSvc := new(servicemocks.MockVaultService)
	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	// Direct path candidates miss because the image lives in "assets/my photo 1.png"
	fileRepo.On("GetByPath", mock.Anything, "notes/my photo 1.png", int64(10), int64(1)).Return(nil, gorm.ErrRecordNotFound)
	// Fallback GetByPathLike must receive unescaped "my photo 1.png", NOT "my%20photo%201.png" (#501)
	fileRepo.On("GetByPathLike", mock.Anything, "my photo 1.png", int64(10), int64(1)).Return(&domain.File{
		ID:     12,
		Action: domain.FileActionCreate,
		Path:   "assets/my photo 1.png",
	}, nil)

	svc := service.NewFileService(nil, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil)
	resolved, err := svc.ResolveEmbedLinks(ctx, 1, "v1", "notes/doc.md", "![alt](my%20photo%201.png)")
	require.NoError(t, err)
	assert.Equal(t, "assets/my photo 1.png", resolved["my%20photo%201.png"])
	fileRepo.AssertExpectations(t)
}

func TestFileService_CleanDuplicateFiles_CreateVsModifyAndWithClientUserRepo(t *testing.T) {
	ctx := context.Background()
	fileRepo := new(domainmocks.MockFileRepository)
	userRepo := new(domainmocks.MockUserRepository)
	vaultSvc := new(servicemocks.MockVaultService)

	files := []*domain.File{
		{ID: 1, Path: "a.png", PathHash: "h1", Action: domain.FileActionModify, UpdatedTimestamp: 1000},
		{ID: 2, Path: "a.png", PathHash: "h1", Action: domain.FileActionCreate, UpdatedTimestamp: 2000},
		{ID: 3, Path: "a.png", PathHash: "h1", Action: domain.FileActionDelete, UpdatedTimestamp: 9000},
	}

	userRepo.On("GetAllUIDs", mock.Anything).Return([]int64{1}, nil)
	vaultSvc.On("List", mock.Anything, int64(1)).Return([]*dto.VaultDTO{{ID: 10}}, nil)
	fileRepo.On("ListByUpdatedTimestamp", mock.Anything, int64(0), int64(10), int64(1)).Return(files, nil)
	fileRepo.On("Delete", mock.Anything, int64(1), int64(1)).Return(nil)
	fileRepo.On("Delete", mock.Anything, int64(3), int64(1)).Return(nil)

	// WithClient must preserve userRepo
	svc := service.NewFileService(userRepo, fileRepo, nil, vaultSvc, nil, nil, nil, nil, nil).
		WithClient("web", "browser", "1.0")

	err := svc.CleanDuplicateFilesAll(ctx)
	require.NoError(t, err)
	fileRepo.AssertExpectations(t)
	userRepo.AssertExpectations(t)
}
