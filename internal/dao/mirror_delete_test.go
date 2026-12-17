package dao

import (
	"context"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestMirrorDelete_RejectsChangedRowBetweenReadAndWrite(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	// Preserve the millisecond timestamp to model two updates within one tick.
	t.Run("note", func(t *testing.T) {
		r := NewNoteRepository(d)
		n, err := r.Create(ctx, resourceTestNote(), 1)
		require.NoError(t, err)
		require.NoError(t, d.ResolveDB("user_1").Exec("UPDATE note SET version=version+1 WHERE id=?", n.ID).Error)
		require.ErrorIs(t, r.DeleteIfUnchanged(ctx, n, 1), gorm.ErrRecordNotFound)
		fresh, err := r.GetByPathHash(ctx, "a", 10, 1)
		require.NoError(t, err)
		require.NoError(t, r.DeleteIfUnchanged(ctx, fresh, 1))
		require.ErrorIs(t, r.DeleteIfUnchanged(ctx, fresh, 1), gorm.ErrRecordNotFound)
	})
	t.Run("file", func(t *testing.T) {
		r := NewFileRepository(d)
		f, err := r.Create(ctx, &domain.File{VaultID: 10, Action: domain.FileActionCreate, Path: "a.png", PathHash: "b", ContentHash: "old"}, 1)
		require.NoError(t, err)
		require.NoError(t, d.ResolveDB("user_file_1").Exec("UPDATE file SET content_hash='new' WHERE id=?", f.ID).Error)
		require.ErrorIs(t, r.DeleteIfUnchanged(ctx, f, 1), gorm.ErrRecordNotFound)
		fresh, err := r.GetByPathHash(ctx, "b", 10, 1)
		require.NoError(t, err)
		require.Equal(t, domain.FileActionCreate, fresh.Action)
		require.NoError(t, r.DeleteIfUnchanged(ctx, fresh, 1))
		require.ErrorIs(t, r.DeleteIfUnchanged(ctx, fresh, 1), gorm.ErrRecordNotFound)
	})
	t.Run("folder", func(t *testing.T) {
		r := NewFolderRepository(d)
		f, err := r.Create(ctx, &domain.Folder{VaultID: 10, Action: domain.FolderActionCreate, Path: "docs", PathHash: "c"}, 1)
		require.NoError(t, err)
		require.NoError(t, d.ResolveDB("user_folder_1").Exec("UPDATE folder SET updated_timestamp=updated_timestamp+1 WHERE id=?", f.ID).Error)
		require.ErrorIs(t, r.DeleteIfUnchanged(ctx, f, 1), gorm.ErrRecordNotFound)
		fresh, err := r.GetByPathHash(ctx, "c", 10, 1)
		require.NoError(t, err)
		require.Equal(t, domain.FolderActionCreate, fresh.Action)
		require.NoError(t, r.DeleteIfUnchanged(ctx, fresh, 1))
		require.ErrorIs(t, r.DeleteIfUnchanged(ctx, fresh, 1), gorm.ErrRecordNotFound)
	})
}
