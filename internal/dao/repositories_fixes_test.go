package dao

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFolderRepository_Update_ResetFIDToZero verifies that updating a subfolder's
// FID to 0 (moving back to root) is persisted instead of ignored as a GORM zero value.
func TestFolderRepository_Update_ResetFIDToZero(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewFolderRepository(daoInst)
	ctx := context.Background()
	const uid, vaultID int64 = 1, 5

	created, err := repo.Create(ctx, &domain.Folder{
		VaultID:  vaultID,
		Action:   domain.FolderActionCreate,
		Path:     "parent/child",
		PathHash: "ph-child",
		Level:    2,
		FID:      42,
		Ctime:    1000,
		Mtime:    1000,
	}, uid)
	require.NoError(t, err)
	require.Equal(t, int64(42), created.FID)
	origCreatedAt := created.CreatedAt

	// Move back to root: FID = 0, Level = 1
	created.FID = 0
	created.Level = 1
	created.Path = "child"
	created.PathHash = "ph-root-child"
	created.CreatedAt = time.Time{} // zero value must NOT overwrite created_at

	updated, err := repo.Update(ctx, created, uid)
	require.NoError(t, err)
	assert.Equal(t, int64(0), updated.FID)

	reloaded, err := repo.GetByID(ctx, created.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, int64(0), reloaded.FID, "FID=0 must be persisted in DB")
	assert.Equal(t, int64(1), reloaded.Level)
	assert.Equal(t, "child", reloaded.Path)
	assert.Equal(t, origCreatedAt.Unix(), reloaded.CreatedAt.Unix(), "created_at must be preserved")
}

// TestSettingRepository_CreateRollbackAndUpdatePreservesCreatedAt verifies:
// 1. Create rolls back DB row when SaveContentToFile fails.
// 2. Update preserves created_at even when caller passes zero CreatedAt.
func TestSettingRepository_CreateRollbackAndUpdatePreservesCreatedAt(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewSettingRepository(daoInst)
	ctx := context.Background()
	const uid, vaultID int64 = 1, 10

	// 1. Create + Update preserving CreatedAt
	created, err := repo.Create(ctx, &domain.Setting{
		VaultID:     vaultID,
		Action:      domain.SettingActionCreate,
		Path:        ".obsidian/app.json",
		PathHash:    "ph-app",
		Content:     `{"v":1}`,
		ContentHash: "ch-1",
		Size:        7,
	}, uid)
	require.NoError(t, err)
	origCreatedAt := created.CreatedAt
	require.False(t, origCreatedAt.IsZero())

	_, err = repo.Update(ctx, &domain.Setting{
		ID:          created.ID,
		VaultID:     vaultID,
		Action:      domain.SettingActionModify,
		Path:        ".obsidian/app.json",
		PathHash:    "ph-app",
		Content:     `{"v":2}`,
		ContentHash: "ch-2",
		Size:        7,
		// CreatedAt intentionally zero
	}, uid)
	require.NoError(t, err)

	reloaded, err := repo.GetByPathHash(ctx, "ph-app", vaultID, uid)
	require.NoError(t, err)
	assert.Equal(t, `{"v":2}`, reloaded.Content)
	assert.Equal(t, origCreatedAt.Unix(), reloaded.CreatedAt.Unix(), "setting Update must not wipe created_at")

	// 2. Rollback DB row on SaveContentToFile failure (for uid=2)
	const failUID int64 = 2
	parentDir := filepath.Join("storage", "vault", "u_2")
	require.NoError(t, os.MkdirAll(parentDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(parentDir, "setting"), []byte("blocker"), 0644))

	failed, err := repo.Create(ctx, &domain.Setting{
		VaultID:     vaultID,
		Action:      domain.SettingActionCreate,
		Path:        ".obsidian/fail.json",
		PathHash:    "ph-fail",
		Content:     "{}",
		ContentHash: "ch-fail",
	}, failUID)
	require.Error(t, err)
	assert.Nil(t, failed)

	count, err := repo.ListCount(ctx, vaultID, failUID, "")
	require.NoError(t, err)
	assert.Equal(t, int64(0), count, "no ghost setting row should remain after SaveContentToFile failure")
}

// TestNoteHistoryRepository_CreateRollbackAndDeleteExcess verifies:
// 1. Create rolls back DB row on file write failure.
// 2. DeleteExcessByNoteID deletes excess versions in DB and disk without loading content files.
func TestNoteHistoryRepository_CreateRollbackAndDeleteExcess(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewNoteHistoryRepository(daoInst)
	ctx := context.Background()
	const uid, vaultID, noteID int64 = 1, 10, 100

	var createdIDs []int64
	for v := int64(1); v <= 5; v++ {
		h, err := repo.Create(ctx, &domain.NoteHistory{
			NoteID:      noteID,
			VaultID:     vaultID,
			Path:        "a.md",
			DiffPatch:   "patch",
			Content:     "content",
			ContentHash: "ch",
			Version:     v,
			CreatedAt:   time.Now(),
			UpdatedAt:   time.Now(),
		}, uid)
		require.NoError(t, err)
		createdIDs = append(createdIDs, h.ID)
	}

	// Remove content.txt from version 1 to prove DeleteExcessByNoteID does NOT read content files
	require.NoError(t, os.Remove(filepath.Join(daoInst.GetNoteHistoryFolderPath(uid, createdIDs[0]), "content.txt")))

	require.NoError(t, repo.DeleteExcessByNoteID(ctx, noteID, 2, uid))

	remaining, total, err := repo.ListByNoteID(ctx, noteID, 1, 10, uid)
	require.NoError(t, err)
	assert.Equal(t, int64(2), total)
	require.Len(t, remaining, 2)
	assert.Equal(t, int64(5), remaining[0].Version)
	assert.Equal(t, int64(4), remaining[1].Version)

	// Verify physical folders for deleted versions (1, 2, 3) were removed
	for i := 0; i < 3; i++ {
		_, statErr := os.Stat(daoInst.GetNoteHistoryFolderPath(uid, createdIDs[i]))
		assert.True(t, os.IsNotExist(statErr), "excess history folder %d should be removed", createdIDs[i])
	}

	// Verify Create rolls back DB row when file write fails
	const failUID int64 = 2
	parentDir := filepath.Join("storage", "vault", "u_2")
	require.NoError(t, os.MkdirAll(parentDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(parentDir, "history"), []byte("blocker"), 0644))

	failed, err := repo.Create(ctx, &domain.NoteHistory{
		NoteID:    noteID,
		VaultID:   vaultID,
		Path:      "fail.md",
		DiffPatch: "p",
		Content:   "c",
		Version:   1,
	}, failUID)
	require.Error(t, err)
	assert.Nil(t, failed)

	latest, err := repo.GetLatestVersion(ctx, noteID, failUID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), latest, "no ghost history row should remain after file write failure")
}

// TestVaultRepository_WriteMethods_AutoMigrateOnFreshUser verifies that Create, Update,
// UpdateNoteCountSize, UpdateFileCountSize, and Delete trigger r.vault(uid) AutoMigrate
// before executing writes on a brand-new user DB.
func TestVaultRepository_WriteMethods_AutoMigrateOnFreshUser(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewVaultRepository(daoInst)
	ctx := context.Background()

	// Fresh UID 101: direct Create without any prior read
	created, err := repo.Create(ctx, &domain.Vault{Name: "vault-1"}, 101)
	require.NoError(t, err)
	require.NotNil(t, created)

	// Fresh UID 102: direct UpdateNoteCountSize without any prior read
	require.NoError(t, repo.UpdateNoteCountSize(ctx, 100, 2, 1, 102))

	// Fresh UID 103: direct UpdateFileCountSize without any prior read
	require.NoError(t, repo.UpdateFileCountSize(ctx, 200, 3, 1, 103))

	// Fresh UID 104: direct Delete without any prior read
	require.NoError(t, repo.Delete(ctx, 1, 104))

	// Fresh UID 105: direct Update without any prior read
	require.NoError(t, repo.Update(ctx, &domain.Vault{ID: 1, Name: "direct"}, 105))
}

// TestUserRepository_GetByEmail_CaseInsensitive verifies Issue #365:
// legacy mixed-case emails stored in DB can be matched by lowercase or arbitrary-case queries.
func TestUserRepository_GetByEmail_CaseInsensitive(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewUserRepository(daoInst)
	ctx := context.Background()

	created, err := repo.Create(ctx, &domain.User{
		Email:    "Alice.Smith@Example.COM",
		Username: "alice",
		Password: "secret",
		Salt:     "salt",
	})
	require.NoError(t, err)
	require.NotNil(t, created)

	for _, queryEmail := range []string{
		"alice.smith@example.com",
		"ALICE.SMITH@EXAMPLE.COM",
		"Alice.Smith@Example.COM",
	} {
		got, err := repo.GetByEmail(ctx, queryEmail)
		require.NoError(t, err, "query email %q should match", queryEmail)
		assert.Equal(t, created.UID, got.UID)
	}
}

// TestUserShareRepository_DeleteByResIDs_DeleteByVaultID_And_MigrateResID verifies:
//  1. DeleteByResIDs and DeleteByVaultID work in SQLite split-DB mode (no "no such table").
//  2. MigrateResID strictly updates res_type="note" and res["note"], never mutating file shares
//     that happen to share the same numeric ID.
func TestUserShareRepository_DeleteByResIDs_DeleteByVaultID_And_MigrateResID(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	ctx := context.Background()
	const uid int64 = 1
	shareRepo := NewUserShareRepository(daoInst)
	noteRepo := NewNoteRepository(daoInst)
	fileRepo := NewFileRepository(daoInst)

	// Create a note and a file in vault 1, and another note in vault 2
	n1, err := noteRepo.Create(ctx, &domain.Note{VaultID: 1, Action: domain.NoteActionCreate, Path: "n1.md", PathHash: "h1", Content: "c1"}, uid)
	require.NoError(t, err)
	n2, err := noteRepo.Create(ctx, &domain.Note{VaultID: 2, Action: domain.NoteActionCreate, Path: "n2.md", PathHash: "h2", Content: "c2"}, uid)
	require.NoError(t, err)
	f1, err := fileRepo.Create(ctx, &domain.File{VaultID: 1, Action: domain.FileActionCreate, Path: "f1.png", PathHash: "fh1"}, uid)
	require.NoError(t, err)

	// Create note share (ResID = 10) referencing both note "10" and file "10", plus a file share (ResID = 10)
	noteShare := &domain.UserShare{
		UID:       uid,
		ResType:   "note",
		ResID:     10,
		Resources: map[string][]string{"note": {"10"}, "file": {"10"}},
		Status:    domain.UserShareStatusActive,
	}
	fileShare := &domain.UserShare{
		UID:       uid,
		ResType:   "file",
		ResID:     10,
		Resources: map[string][]string{"file": {"10"}},
		Status:    domain.UserShareStatusActive,
	}
	require.NoError(t, shareRepo.Create(ctx, uid, noteShare))
	require.NoError(t, shareRepo.Create(ctx, uid, fileShare))

	// MigrateResID(10 -> 99) must ONLY update the note share and res["note"]
	require.NoError(t, shareRepo.MigrateResID(ctx, uid, 10, 99))

	gotNoteShare, err := shareRepo.GetByID(ctx, uid, noteShare.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(99), gotNoteShare.ResID)
	assert.Equal(t, []string{"99"}, gotNoteShare.Resources["note"])
	assert.Equal(t, []string{"10"}, gotNoteShare.Resources["file"], "res[\"file\"] must NOT be modified when migrating note ID")

	gotFileShare, err := shareRepo.GetByID(ctx, uid, fileShare.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(10), gotFileShare.ResID, "file share ResID must NOT be modified by note MigrateResID")
	assert.Equal(t, []string{"10"}, gotFileShare.Resources["file"])

	// Test DeleteByResIDs
	require.NoError(t, shareRepo.DeleteByResIDs(ctx, uid, "note", []int64{99}))
	_, err = shareRepo.GetByID(ctx, uid, noteShare.ID)
	assert.Error(t, err, "deleted note share should no longer exist")
	stillFileShare, err := shareRepo.GetByID(ctx, uid, fileShare.ID)
	require.NoError(t, err, "file share must remain intact after DeleteByResIDs for note")
	assert.Equal(t, fileShare.ID, stillFileShare.ID)

	// Test DeleteByVaultID in SQLite split-DB mode
	v1NoteShare := &domain.UserShare{UID: uid, ResType: "note", ResID: n1.ID, Status: domain.UserShareStatusActive}
	v1FileShare := &domain.UserShare{UID: uid, ResType: "file", ResID: f1.ID, Status: domain.UserShareStatusActive}
	v2NoteShare := &domain.UserShare{UID: uid, ResType: "note", ResID: n2.ID, Status: domain.UserShareStatusActive}
	require.NoError(t, shareRepo.Create(ctx, uid, v1NoteShare))
	require.NoError(t, shareRepo.Create(ctx, uid, v1FileShare))
	require.NoError(t, shareRepo.Create(ctx, uid, v2NoteShare))

	require.NoError(t, shareRepo.DeleteByVaultID(ctx, 1, uid))
	_, err = shareRepo.GetByID(ctx, uid, v1NoteShare.ID)
	assert.Error(t, err)
	_, err = shareRepo.GetByID(ctx, uid, v1FileShare.ID)
	assert.Error(t, err)
	kept, err := shareRepo.GetByID(ctx, uid, v2NoteShare.ID)
	require.NoError(t, err)
	assert.Equal(t, v2NoteShare.ID, kept.ID)
}

// TestSyncLogRepository_ListByVault_CleanupByTime_And_ConcurrentInit verifies:
// 1. Concurrent Create/List on a fresh uid is race-free via QueryWithOnceInit.
// 2. ListByVault filters both total count and rows by vault_id in SQL; List delegates to vaultID=0.
// 3. CleanupByTime correctly deletes records older than cutoff using timex.Time.
func TestSyncLogRepository_ListByVault_CleanupByTime_And_ConcurrentInit(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewSyncLogRepository(daoInst)
	ctx := context.Background()
	const uid int64 = 77

	baseTime := time.Date(2026, 1, 10, 12, 0, 0, 0, time.Local)

	// Concurrent writes on fresh uid to verify QueryWithOnceInit serialization
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			vaultID := int64(1)
			if idx%2 == 1 {
				vaultID = 2
			}
			ts := baseTime.Add(time.Duration(idx) * time.Hour)
			err := repo.Create(ctx, &domain.SyncLog{
				UID:       uid,
				VaultID:   vaultID,
				Type:      domain.SyncLogTypeNote,
				Action:    domain.SyncLogActionModify,
				Path:      fmt.Sprintf("note-%d.md", idx),
				Status:    1,
				CreatedAt: timex.Time(ts),
			}, uid)
			assert.NoError(t, err)
		}(i)
	}
	wg.Wait()

	// ListByVault for vault 1 vs vault 2 vs all (List)
	v1Logs, v1Total, err := repo.ListByVault(ctx, uid, 1, "", "", "", 1, 2)
	require.NoError(t, err)
	assert.Equal(t, int64(3), v1Total)
	assert.Len(t, v1Logs, 2)
	for _, l := range v1Logs {
		assert.Equal(t, int64(1), l.VaultID)
	}

	allLogs, allTotal, err := repo.List(ctx, uid, "", "", "", 1, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(6), allTotal)
	assert.Len(t, allLogs, 6)

	// Keyword filter is case-insensitive and escapes LIKE wildcards.
	kwLogs, kwTotal, err := repo.ListByVault(ctx, uid, 0, "", "", "NOTE-1", 1, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(1), kwTotal)
	require.Len(t, kwLogs, 1)
	assert.Equal(t, "note-1.md", kwLogs[0].Path)

	_, wildcardTotal, err := repo.ListByVault(ctx, uid, 0, "", "", "%", 1, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(0), wildcardTotal, "LIKE wildcard in keyword must be treated literally")

	// CleanupByTime: cutoff at baseTime + 2.5h should delete idx 0, 1, 2 (3 rows), keeping idx 3, 4, 5 (3 rows)
	cutoffMs := baseTime.Add(150 * time.Minute).UnixMilli()
	require.NoError(t, repo.CleanupByTime(ctx, cutoffMs, uid))

	afterLogs, afterTotal, err := repo.List(ctx, uid, "", "", "", 1, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(3), afterTotal)
	assert.Len(t, afterLogs, 3)
}

func TestSyncLogDirectionFilters(t *testing.T) {
	db, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	repo := NewSyncLogRepository(db)
	ctx := context.Background()
	const uid int64 = 78
	for _, kind := range []domain.SyncLogType{domain.SyncLogTypePull, domain.SyncLogTypePush} {
		require.NoError(t, repo.CreateBatch(ctx, []*domain.SyncLog{
			{UID: uid, VaultID: 1, Type: kind, Action: domain.SyncLogActionSyncStart, Status: 1, CreatedAt: timex.Now()},
			{UID: uid, VaultID: 2, Type: kind, Action: domain.SyncLogActionSyncStart, Status: 1, CreatedAt: timex.Now()},
		}, uid))
	}
	for _, direction := range []string{"pull", "push"} {
		rows, total, err := repo.ListByVault(ctx, uid, 1, direction, "sync_start", "", 1, 20)
		require.NoError(t, err)
		require.Equal(t, int64(1), total)
		require.Len(t, rows, 1)
		require.Equal(t, direction, string(rows[0].Type))
		require.Equal(t, int64(1), rows[0].VaultID)
	}
}
