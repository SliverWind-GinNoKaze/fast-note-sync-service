// Package service implements the business logic layer.
// Package service 实现业务逻辑层。
package service

import (
	"context"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// TestCleanDuplicateFolders uses table-driven tests to verify dedup logic.
// TestCleanDuplicateFolders 使用表驱动测试验证重复文件夹清理逻辑。
func TestCleanDuplicateFolders(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(1)

	tests := []struct {
		name           string           // test case name / 测试用例名称
		folders        []*domain.Folder // input folders / 输入的文件夹列表
		wantDeletedIDs []int64          // expected deleted IDs (order-insensitive) / 期望被删除的 ID（顺序无关）
	}{
		{
			// Recreated active folder (newer) must NOT be wiped out by an older deleted row.
			// 删后重建的新活跃目录绝不能被旧的已删记录抹掉。
			name: "older deleted and newer active - keep active, delete older tombstone",
			folders: []*domain.Folder{
				{ID: 1, PathHash: "h1", Action: domain.FolderActionDelete, UpdatedTimestamp: 1000},
				{ID: 2, PathHash: "h1", Action: domain.FolderActionCreate, UpdatedTimestamp: 2000},
			},
			wantDeletedIDs: []int64{1},
		},
		{
			// Genuine latest deletion wins over an older active row.
			// 更新的删除操作胜过旧活跃记录。
			name: "older active and newer deleted - keep latest delete, delete older active",
			folders: []*domain.Folder{
				{ID: 10, PathHash: "h1b", Action: domain.FolderActionCreate, UpdatedTimestamp: 1000},
				{ID: 11, PathHash: "h1b", Action: domain.FolderActionDelete, UpdatedTimestamp: 2000},
			},
			wantDeletedIDs: []int64{10},
		},
		{
			// Multiple duplicate deleted rows should also be deduplicated to a single latest row.
			// 多条重复已删记录也应去重，仅保留最新一条。
			name: "multiple deleted rows - keep latest deleted",
			folders: []*domain.Folder{
				{ID: 20, PathHash: "h1c", Action: domain.FolderActionDelete, UpdatedTimestamp: 1000},
				{ID: 21, PathHash: "h1c", Action: domain.FolderActionDelete, UpdatedTimestamp: 3000},
				{ID: 22, PathHash: "h1c", Action: domain.FolderActionDelete, UpdatedTimestamp: 2000},
			},
			wantDeletedIDs: []int64{20, 22},
		},
		{
			// When all records are active with equal timestamp, keep the highest ID and delete the rest.
			// 当所有记录都是 active 且时间戳相同时，保留最大 ID，删除其余记录。
			name: "all active - keep max ID",
			folders: []*domain.Folder{
				{ID: 3, PathHash: "h2", Action: domain.FolderActionCreate},
				{ID: 4, PathHash: "h2", Action: domain.FolderActionCreate},
				{ID: 5, PathHash: "h2", Action: domain.FolderActionCreate},
			},
			wantDeletedIDs: []int64{3, 4},
		},
		{
			// When each hash has only one record, nothing should be deleted.
			// 当每个 hash 只有一条记录时，不应删除任何内容。
			name: "no duplicates - delete nothing",
			folders: []*domain.Folder{
				{ID: 6, PathHash: "h3", Action: domain.FolderActionCreate},
				{ID: 7, PathHash: "h4", Action: domain.FolderActionCreate},
			},
			wantDeletedIDs: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockRepo := new(domainmocks.MockFolderRepository)

			// Stub ListByUpdatedTimestamp to return the test fixture folders.
			// Stub ListByUpdatedTimestamp 返回测试固定数据的文件夹列表。
			mockRepo.On("ListByUpdatedTimestamp", mock.Anything, int64(0), vaultID, uid).
				Return(tt.folders, nil)

			// Stub Delete for each expected deleted ID.
			// 为每个期望删除的 ID Stub Delete。
			for _, id := range tt.wantDeletedIDs {
				mockRepo.On("Delete", mock.Anything, id, uid).Return(nil)
			}

			svc := &folderService{folderRepo: mockRepo, sf: &singleflight.Group{}}
			err := svc.CleanDuplicateFolders(ctx, uid, vaultID)

			assert.NoError(t, err)
			mockRepo.AssertExpectations(t)
		})
	}
}

func TestFolderService_DeleteTree_RecursivelySoftDeletesChildrenAndResources(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)
	vaultName := "vault"

	folderRepo := new(domainmocks.MockFolderRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	noteLinkRepo := new(domainmocks.MockNoteLinkRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)

	root := &domain.Folder{ID: 10, VaultID: vaultID, Action: domain.FolderActionCreate, Path: "Projects", PathHash: util.EncodeHash32("Projects")}
	child := &domain.Folder{ID: 11, VaultID: vaultID, Action: domain.FolderActionCreate, Path: "Projects/Archive", PathHash: util.EncodeHash32("Projects/Archive")}
	note := &domain.Note{ID: 20, VaultID: vaultID, Action: domain.NoteActionCreate, Path: "Projects/Archive/todo.md", PathHash: util.EncodeHash32("Projects/Archive/todo.md")}
	file := &domain.File{ID: 30, VaultID: vaultID, Action: domain.FileActionCreate, Path: "Projects/assets/image.png", PathHash: util.EncodeHash32("Projects/assets/image.png")}

	vaultRepo.On("GetByName", mock.Anything, vaultName, uid).Return(&domain.Vault{ID: vaultID, Name: vaultName}, nil)
	folderRepo.On("GetAllByPathHash", mock.Anything, root.PathHash, vaultID, uid).Return([]*domain.Folder{root}, nil)
	folderRepo.On("ListByPathPrefix", mock.Anything, "Projects", vaultID, uid).Return([]*domain.Folder{child}, nil)
	noteRepo.On("ListByPathPrefixMeta", mock.Anything, "Projects", vaultID, uid).Return([]*domain.Note{note}, nil)
	fileRepo.On("ListByPathPrefix", mock.Anything, "Projects", vaultID, uid).Return([]*domain.File{file}, nil)

	folderRepo.On("Update", mock.Anything, mock.MatchedBy(func(f *domain.Folder) bool {
		return f.ID == child.ID && f.Action == domain.FolderActionDelete
	}), uid).Return(child, nil)
	folderRepo.On("Update", mock.Anything, mock.MatchedBy(func(f *domain.Folder) bool {
		return f.ID == root.ID && f.Action == domain.FolderActionDelete
	}), uid).Return(root, nil)
	noteRepo.On("UpdateDelete", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
		return n.ID == note.ID && n.Action == domain.NoteActionDelete && n.Rename == 0
	}), uid).Return(nil)
	noteLinkRepo.On("DeleteBySourceNoteID", mock.Anything, note.ID, uid).Return(nil)
	fileRepo.On("UpdateDelete", mock.Anything, mock.MatchedBy(func(f *domain.File) bool {
		return f.ID == file.ID && f.Action == domain.FileActionDelete && f.Rename == 0
	}), uid).Return(nil)

	svc := &folderService{
		folderRepo:   folderRepo,
		noteRepo:     noteRepo,
		fileRepo:     fileRepo,
		noteLinkRepo: noteLinkRepo,
		vaultService: NewVaultService(vaultRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, zap.NewNop()),
		sf:           &singleflight.Group{},
	}

	got, err := svc.DeleteTree(ctx, uid, &dto.FolderDeleteRequest{Vault: vaultName, Path: "Projects"})

	assert.NoError(t, err)
	assert.Equal(t, "Projects", got.Path)
	folderRepo.AssertExpectations(t)
	noteRepo.AssertExpectations(t)
	fileRepo.AssertExpectations(t)
	noteLinkRepo.AssertExpectations(t)
	vaultRepo.AssertExpectations(t)
}

func TestFolderService_DeleteTree_RejectsRootPath(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)
	vaultName := "vault"

	folderRepo := new(domainmocks.MockFolderRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	vaultRepo.On("GetByName", mock.Anything, vaultName, uid).Return(&domain.Vault{ID: vaultID, Name: vaultName}, nil)

	svc := &folderService{
		folderRepo:   folderRepo,
		vaultService: NewVaultService(vaultRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, zap.NewNop()),
		sf:           &singleflight.Group{},
	}

	got, err := svc.DeleteTree(ctx, uid, &dto.FolderDeleteRequest{Vault: vaultName, Path: "/"})

	assert.Nil(t, got)
	assert.Error(t, err)
	folderRepo.AssertNotCalled(t, "GetAllByPathHash", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	vaultRepo.AssertExpectations(t)
}

func TestFolderService_CleanupEmptyAncestors_StopsAtFirstNonEmptyFolder(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)

	folderRepo := new(domainmocks.MockFolderRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)

	emptyChild := &domain.Folder{ID: 11, VaultID: vaultID, Action: domain.FolderActionCreate, Path: "Projects/Archive", PathHash: util.EncodeHash32("Projects/Archive")}
	nonEmptyParent := &domain.Folder{ID: 10, VaultID: vaultID, Action: domain.FolderActionCreate, Path: "Projects", PathHash: util.EncodeHash32("Projects")}

	folderRepo.On("GetAllByPathHash", mock.Anything, emptyChild.PathHash, vaultID, uid).Return([]*domain.Folder{emptyChild}, nil)
	folderRepo.On("GetByFID", mock.Anything, emptyChild.ID, vaultID, uid).Return([]*domain.Folder{}, nil)
	noteRepo.On("ListByFIDsCount", mock.Anything, []int64{emptyChild.ID}, vaultID, uid).Return(int64(0), nil)
	fileRepo.On("ListByFIDsCount", mock.Anything, []int64{emptyChild.ID}, vaultID, uid).Return(int64(0), nil)
	folderRepo.On("Update", mock.Anything, mock.MatchedBy(func(f *domain.Folder) bool {
		return f.ID == emptyChild.ID && f.Action == domain.FolderActionDelete
	}), uid).Return(emptyChild, nil)

	folderRepo.On("GetAllByPathHash", mock.Anything, nonEmptyParent.PathHash, vaultID, uid).Return([]*domain.Folder{nonEmptyParent}, nil)
	folderRepo.On("GetByFID", mock.Anything, nonEmptyParent.ID, vaultID, uid).Return([]*domain.Folder{}, nil)
	noteRepo.On("ListByFIDsCount", mock.Anything, []int64{nonEmptyParent.ID}, vaultID, uid).Return(int64(1), nil)

	svc := &folderService{
		folderRepo: folderRepo,
		noteRepo:   noteRepo,
		fileRepo:   fileRepo,
		sf:         &singleflight.Group{},
	}

	err := svc.CleanupEmptyAncestors(ctx, uid, vaultID, "Projects/Archive/moved.md")

	assert.NoError(t, err)
	folderRepo.AssertExpectations(t)
	noteRepo.AssertExpectations(t)
	fileRepo.AssertExpectations(t)
}

func TestFolderService_Rename_TargetExistsReturnsDeletedOldAndExistingTarget(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)
	vaultName := "vault"

	folderRepo := new(domainmocks.MockFolderRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	vaultRepo.On("GetByName", mock.Anything, vaultName, uid).Return(&domain.Vault{ID: vaultID, Name: vaultName}, nil)

	oldHash := util.EncodeHash32("OldDir")
	newHash := util.EncodeHash32("NewDir")
	oldFolder := &domain.Folder{ID: 1, VaultID: vaultID, Action: domain.FolderActionCreate, Path: "OldDir", PathHash: oldHash}
	existFolder := &domain.Folder{ID: 2, VaultID: vaultID, Action: domain.FolderActionCreate, Path: "NewDir", PathHash: newHash}

	folderRepo.On("GetByPathHash", mock.Anything, oldHash, vaultID, uid).Return(oldFolder, nil)
	folderRepo.On("GetByPathHash", mock.Anything, newHash, vaultID, uid).Return(existFolder, nil)
	folderRepo.On("Update", mock.Anything, mock.MatchedBy(func(f *domain.Folder) bool {
		return f.ID == 1 && f.Action == domain.FolderActionDelete
	}), uid).Return(oldFolder, nil)

	svc := &folderService{
		folderRepo:   folderRepo,
		vaultService: NewVaultService(vaultRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, zap.NewNop()),
		sf:           &singleflight.Group{},
	}

	gotOld, gotNew, err := svc.Rename(ctx, uid, &dto.FolderRenameRequest{
		Vault:   vaultName,
		OldPath: "\\OldDir\\",
		Path:    "/NewDir/",
	})
	require.NoError(t, err)
	require.NotNil(t, gotOld)
	require.NotNil(t, gotNew)
	assert.Equal(t, int64(1), gotOld.ID)
	assert.Equal(t, string(domain.FolderActionDelete), gotOld.Action)
	assert.Equal(t, int64(2), gotNew.ID)
	assert.Equal(t, "NewDir", gotNew.Path)
	assert.Equal(t, string(domain.FolderActionCreate), gotNew.Action)
}

func TestFolderService_ListAndListNotesAndListFiles_NonExistentPathReturnsEmptyNotRoot(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)
	vaultName := "vault"

	folderRepo := new(domainmocks.MockFolderRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)

	vaultRepo.On("GetByName", mock.Anything, vaultName, uid).Return(&domain.Vault{ID: vaultID, Name: vaultName}, nil)
	missingHash := util.EncodeHash32("non/existent")
	folderRepo.On("GetAllByPathHash", mock.Anything, missingHash, vaultID, uid).Return(nil, gorm.ErrRecordNotFound)

	svc := &folderService{
		folderRepo:   folderRepo,
		noteRepo:     noteRepo,
		fileRepo:     fileRepo,
		vaultService: NewVaultService(vaultRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, zap.NewNop()),
		sf:           &singleflight.Group{},
	}

	folders, err := svc.List(ctx, uid, &dto.FolderListRequest{Vault: vaultName, Path: "non\\existent"})
	require.NoError(t, err)
	assert.Empty(t, folders)
	folderRepo.AssertNotCalled(t, "GetByFID", mock.Anything, int64(0), mock.Anything, mock.Anything)

	notes, noteCount, err := svc.ListNotes(ctx, uid, &dto.FolderContentRequest{Vault: vaultName, Path: "non/existent"}, &app.Pager{Page: 1, PageSize: 20})
	require.NoError(t, err)
	assert.Empty(t, notes)
	assert.Equal(t, 0, noteCount)
	noteRepo.AssertNotCalled(t, "ListByFID", mock.Anything, int64(0), mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)

	files, fileCount, err := svc.ListFiles(ctx, uid, &dto.FolderContentRequest{Vault: vaultName, Path: "non/existent"}, &app.Pager{Page: 1, PageSize: 20})
	require.NoError(t, err)
	assert.Empty(t, files)
	assert.Equal(t, 0, fileCount)
	fileRepo.AssertNotCalled(t, "ListByFID", mock.Anything, int64(0), mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestFolderService_ListNotes_PopulatesAllFieldsAndAggregatesDuplicateFolderIDs(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)
	vaultName := "vault"

	folderRepo := new(domainmocks.MockFolderRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)

	vaultRepo.On("GetByName", mock.Anything, vaultName, uid).Return(&domain.Vault{ID: vaultID, Name: vaultName}, nil)
	dirHash := util.EncodeHash32("Projects")
	folderRepo.On("GetAllByPathHash", mock.Anything, dirHash, vaultID, uid).Return([]*domain.Folder{
		{ID: 10, Action: domain.FolderActionCreate, Path: "Projects", PathHash: dirHash},
		{ID: 11, Action: domain.FolderActionCreate, Path: "Projects", PathHash: dirHash},
		{ID: 12, Action: domain.FolderActionDelete, Path: "Projects", PathHash: dirHash},
	}, nil)
	noteRepo.On("ListByFIDs", mock.Anything, []int64{10, 11}, vaultID, uid, 1, 20, "", "").Return([]*domain.Note{
		{
			ID:            100,
			Action:        domain.NoteActionModify,
			Path:          "Projects/a.md",
			PathHash:      util.EncodeHash32("Projects/a.md"),
			Size:          256,
			ClientName:    "Obsidian",
			ClientType:    "desktop",
			ClientVersion: "2.4.1",
		},
	}, nil)
	noteRepo.On("ListByFIDsCount", mock.Anything, []int64{10, 11}, vaultID, uid).Return(int64(1), nil)

	svc := &folderService{
		folderRepo:   folderRepo,
		noteRepo:     noteRepo,
		vaultService: NewVaultService(vaultRepo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, zap.NewNop()),
		sf:           &singleflight.Group{},
	}

	notes, count, err := svc.ListNotes(ctx, uid, &dto.FolderContentRequest{Vault: vaultName, Path: "Projects"}, &app.Pager{Page: 1, PageSize: 20})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	require.Len(t, notes, 1)
	assert.Equal(t, int64(256), notes[0].Size)
	assert.Equal(t, "Obsidian", notes[0].ClientName)
	assert.Equal(t, "desktop", notes[0].ClientType)
	assert.Equal(t, "2.4.1", notes[0].ClientVersion)
}

func TestFolderService_doSyncResourceFID_UsesMetaAndNormalizedFilePath(t *testing.T) {
	ctx := context.Background()
	uid := int64(1)
	vaultID := int64(9)

	folderRepo := new(domainmocks.MockFolderRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)

	assetsHash := util.EncodeHash32("assets")
	folderRepo.On("GetByPathHash", mock.Anything, assetsHash, vaultID, uid).Return(&domain.Folder{
		ID:       55,
		VaultID:  vaultID,
		Action:   domain.FolderActionCreate,
		Path:     "assets",
		PathHash: assetsHash,
	}, nil)

	noteRepo.On("ListByUpdatedTimestampMeta", mock.Anything, int64(0), vaultID, uid).Return([]*domain.Note{
		{ID: 1, Action: domain.NoteActionCreate, Path: "/assets/note.md", FID: 0},
	}, nil)
	noteRepo.On("UpdateFID", mock.Anything, int64(1), int64(55), uid).Return(nil)

	// Leading slash / backslash file path would previously slice raw f.Path incorrectly (line 819)
	fileRepo.On("ListByUpdatedTimestamp", mock.Anything, int64(0), vaultID, uid).Return([]*domain.File{
		{ID: 2, Action: domain.FileActionCreate, Path: "/assets\\pic.png/", FID: 0},
	}, nil)
	fileRepo.On("UpdateFID", mock.Anything, int64(2), int64(55), uid).Return(nil)

	svc := &folderService{
		folderRepo: folderRepo,
		noteRepo:   noteRepo,
		fileRepo:   fileRepo,
		sf:         &singleflight.Group{},
	}

	err := svc.doSyncResourceFID(ctx, uid, vaultID, nil, nil)
	require.NoError(t, err)
	noteRepo.AssertExpectations(t)
	fileRepo.AssertExpectations(t)
	folderRepo.AssertExpectations(t)
}
