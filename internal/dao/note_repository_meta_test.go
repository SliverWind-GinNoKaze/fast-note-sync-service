package dao

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoteRepository_MetaMethods_SucceedWhenContentFileMissing verifies Issue #522 / #486:
// when a note's content.txt is missing on disk, full-read GetByID fails with ErrNotExist,
// while all Meta read methods succeed without attempting to load disk content files.
func TestNoteRepository_MetaMethods_SucceedWhenContentFileMissing(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewNoteRepository(daoInst)
	ctx := context.Background()
	const uid, vaultID int64 = 1, 10

	n1, err := repo.Create(ctx, &domain.Note{
		VaultID:                 vaultID,
		Action:                  domain.NoteActionCreate,
		Path:                    "docs/a.md",
		PathHash:                "hash-a",
		Content:                 "hello a",
		ContentHash:             "ch-a",
		ContentLastSnapshotHash: "snap-old", // differs from ContentHash -> matched by ListContentUnchangedMeta
		Size:                    7,
		Ctime:                   1000,
		Mtime:                   2000,
	}, uid)
	require.NoError(t, err)

	n2, err := repo.Create(ctx, &domain.Note{
		VaultID:     vaultID,
		Action:      domain.NoteActionDelete,
		Path:        "docs/deleted.md",
		PathHash:    "hash-del",
		Content:     "deleted body",
		ContentHash: "ch-del",
		Size:        12,
		Ctime:       1000,
		Mtime:       2500,
	}, uid)
	require.NoError(t, err)

	// Remove content.txt for both notes from disk
	require.NoError(t, os.RemoveAll(daoInst.GetNoteFolderPath(uid, n1.ID)))
	require.NoError(t, os.RemoveAll(daoInst.GetNoteFolderPath(uid, n2.ID)))

	// Full-content read should fail because content.txt is gone
	_, err = repo.GetByID(ctx, n1.ID, uid)
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist)

	// 1. GetMetaByID
	meta1, err := repo.GetMetaByID(ctx, n1.ID, uid)
	require.NoError(t, err)
	assert.Equal(t, n1.ID, meta1.ID)
	assert.Equal(t, "docs/a.md", meta1.Path)
	assert.Empty(t, meta1.Content)

	// 2. GetMetaByPathHash (includeDeleted = false vs true)
	metaByHash, err := repo.GetMetaByPathHash(ctx, "hash-a", vaultID, uid, false)
	require.NoError(t, err)
	assert.Equal(t, n1.ID, metaByHash.ID)

	_, err = repo.GetMetaByPathHash(ctx, "hash-del", vaultID, uid, false)
	require.Error(t, err, "deleted note should be excluded when includeDeleted=false")

	metaDel, err := repo.GetMetaByPathHash(ctx, "hash-del", vaultID, uid, true)
	require.NoError(t, err)
	assert.Equal(t, n2.ID, metaDel.ID)

	// 3. ListMeta (active & recycle)
	activeList, err := repo.ListMeta(ctx, vaultID, 1, 10, uid, "", false, "path", false, "mtime", "desc")
	require.NoError(t, err)
	require.Len(t, activeList, 1)
	assert.Equal(t, n1.ID, activeList[0].ID)

	recycleList, err := repo.ListMeta(ctx, vaultID, 1, 10, uid, "", true, "path", false, "mtime", "desc")
	require.NoError(t, err)
	require.Len(t, recycleList, 1)
	assert.Equal(t, n2.ID, recycleList[0].ID)

	// 4. ListByIDsMeta
	byIDs, err := repo.ListByIDsMeta(ctx, []int64{n1.ID, n2.ID}, uid)
	require.NoError(t, err)
	assert.Len(t, byIDs, 2)

	// 5. ListByPathPrefixMeta
	byPrefix, err := repo.ListByPathPrefixMeta(ctx, "docs", vaultID, uid)
	require.NoError(t, err)
	require.Len(t, byPrefix, 1)
	assert.Equal(t, n1.ID, byPrefix[0].ID)

	// 6. ListContentUnchangedMeta
	unchanged, err := repo.ListContentUnchangedMeta(ctx, uid)
	require.NoError(t, err)
	require.Len(t, unchanged, 1)
	assert.Equal(t, n1.ID, unchanged[0].ID)

	// 7. ListByUpdatedTimestampMeta
	byTS, err := repo.ListByUpdatedTimestampMeta(ctx, 0, vaultID, uid)
	require.NoError(t, err)
	assert.Len(t, byTS, 2)
}

// TestNoteRepository_Create_SaveContentFailureRollsBackDBRow verifies that if
// SaveContentToFile fails during Create, the inserted DB row is rolled back so no
// ghost row without content.txt remains in the database.
func TestNoteRepository_Create_SaveContentFailureRollsBackDBRow(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	repo := NewNoteRepository(daoInst)
	ctx := context.Background()
	const uid, vaultID int64 = 1, 10

	// Place a regular file where the note's directory (storage/vault/u_1/note) must be created
	// so os.MkdirAll inside SaveContentToFile deterministically fails with ENOTDIR.
	parentDir := filepath.Join("storage", "vault", "u_1")
	require.NoError(t, os.MkdirAll(parentDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(parentDir, "note"), []byte("blocker"), 0644))

	created, err := repo.Create(ctx, &domain.Note{
		VaultID:     vaultID,
		Action:      domain.NoteActionCreate,
		Path:        "ghost.md",
		PathHash:    "hash-ghost",
		Content:     "body",
		ContentHash: "ch-ghost",
	}, uid)
	require.Error(t, err)
	assert.Nil(t, created)

	// Verify no ghost row was left in DB
	got, getErr := repo.GetMetaByPathHash(ctx, "hash-ghost", vaultID, uid, true)
	assert.Error(t, getErr)
	assert.Nil(t, got)
}
