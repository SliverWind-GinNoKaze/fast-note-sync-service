package dao

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func resourceTestNote() *domain.Note {
	return &domain.Note{VaultID: 10, Action: domain.NoteActionCreate, Path: "a.md", PathHash: "a", Content: "old", ContentHash: util.EncodeHash32("old"), Size: 3, Mtime: 2000, Ctime: 1000}
}

func TestNoteRepository_SQLFailurePreservesContent(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	r := NewNoteRepository(d)
	ctx := context.Background()
	n, err := r.Create(ctx, resourceTestNote(), 1)
	require.NoError(t, err)
	db := d.ResolveDB("user_1")
	require.NoError(t, db.Exec("CREATE TRIGGER fail_note BEFORE UPDATE ON note BEGIN SELECT RAISE(ABORT, 'audit-write-failure'); END").Error)
	n.Content = "new"
	n.ContentHash = util.EncodeHash32("new")
	_, err = r.Update(ctx, n, 1)
	require.ErrorContains(t, err, "audit-write-failure")
	got, err := r.GetByID(ctx, n.ID, 1)
	require.NoError(t, err)
	require.Equal(t, "old", got.Content)
	require.Equal(t, got.ContentHash, util.EncodeHash32(got.Content))
}

func TestResourceWrite_RollbackAfterReplacement(t *testing.T) {
	d, db, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	folder := t.TempDir()
	fail := errors.New("abort after installing new content")
	for _, existing := range []bool{false, true} {
		if existing {
			require.NoError(t, d.SaveContentToFile(folder, "content.txt", "old"))
		}
		err := d.writeResource(db, func(_ *gorm.DB, w *resourceWrite) error {
			if err := w.saveText(d, folder, "new"); err != nil {
				return err
			}
			return fail
		})
		require.ErrorIs(t, err, fail)
		content, exists, err := d.LoadContentFromFile(folder, "content.txt")
		require.NoError(t, err)
		require.Equal(t, existing, exists)
		if existing {
			require.Equal(t, "old", content)
		}
	}
	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestSettingRepository_RenameSQLFailureAndRetry(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	ctx := context.Background()
	r := NewSettingRepository(d)
	src, err := r.Create(ctx, &domain.Setting{VaultID: 1, Action: domain.SettingActionCreate, Path: "a.json", PathHash: "a", Content: "original"}, 1)
	require.NoError(t, err)
	target, err := r.Create(ctx, &domain.Setting{VaultID: 1, Action: domain.SettingActionDelete, Path: "b.json", PathHash: "b", Content: "previous"}, 1)
	require.NoError(t, err)
	target.Content = src.Content
	target.Action = domain.SettingActionModify
	db := d.ResolveDB("user_setting_1")
	require.NoError(t, db.Exec("CREATE TRIGGER fail_target BEFORE UPDATE ON setting WHEN NEW.path='b.json' BEGIN SELECT RAISE(ABORT, 'reject target'); END").Error)
	_, err = r.Rename(ctx, src, target, 1)
	require.ErrorContains(t, err, "reject target")
	got, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, domain.SettingActionCreate, got.Action)
	previous, err := r.GetByPathHash(ctx, "b", 1, 1)
	require.NoError(t, err)
	require.Equal(t, "previous", previous.Content)
	require.NoError(t, db.Exec("DROP TRIGGER fail_target").Error)
	renamed, err := r.Rename(ctx, src, target, 1)
	require.NoError(t, err)
	require.Equal(t, "original", renamed.Content)
	got, err = r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, domain.SettingActionDelete, got.Action)
	require.Equal(t, int64(1), got.Rename)
}

func TestFileRepository_RenameFailurePreservesSourceAndRetryMovesFile(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	ctx := context.Background()
	r := NewFileRepository(d)
	tmp := filepath.Join(t.TempDir(), "input")
	require.NoError(t, os.WriteFile(tmp, []byte("original"), 0644))
	src, err := r.Create(ctx, &domain.File{VaultID: 1, Action: domain.FileActionCreate, Path: "a.png", PathHash: "a", SavePath: tmp}, 1)
	require.NoError(t, err)
	target := &domain.File{VaultID: 1, Action: domain.FileActionCreate, Path: "b.png", PathHash: "b", SavePath: src.SavePath}
	db := d.ResolveDB("user_file_1")
	require.NoError(t, db.Exec("CREATE TRIGGER fail_target BEFORE INSERT ON file BEGIN SELECT RAISE(ABORT, 'reject target'); END").Error)
	_, err = r.Rename(ctx, src, target, 1)
	require.ErrorContains(t, err, "reject target")
	got, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, domain.FileActionCreate, got.Action)
	body, err := os.ReadFile(src.SavePath)
	require.NoError(t, err)
	require.Equal(t, "original", string(body))
	require.NoError(t, db.Exec("DROP TRIGGER fail_target").Error)
	renamed, err := r.Rename(ctx, src, target, 1)
	require.NoError(t, err)
	body, err = os.ReadFile(renamed.SavePath)
	require.NoError(t, err)
	require.Equal(t, "original", string(body))
	require.NoFileExists(t, src.SavePath)
}

func TestFileRepository_MissingSourceCannotReuseUnrelatedTargetBytes(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	ctx := context.Background()
	r := NewFileRepository(d)
	src, err := r.Create(ctx, &domain.File{VaultID: 1, Action: domain.FileActionCreate, Path: "a.png", PathHash: "a"}, 1)
	require.NoError(t, err)
	tmp := filepath.Join(t.TempDir(), "input")
	require.NoError(t, os.WriteFile(tmp, []byte("unrelated"), 0644))
	old, err := r.Create(ctx, &domain.File{VaultID: 1, Action: domain.FileActionDelete, Path: "b.png", PathHash: "b", SavePath: tmp}, 1)
	require.NoError(t, err)
	target := &domain.File{ID: old.ID, VaultID: 1, Action: domain.FileActionCreate, Path: "b.png", PathHash: "b"}
	_, err = r.Rename(ctx, src, target, 1)
	require.ErrorIs(t, err, os.ErrExist)
	active, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, domain.FileActionCreate, active.Action)
	got, err := r.GetByPathHash(ctx, "b", 1, 1)
	require.NoError(t, err)
	require.Equal(t, domain.FileActionDelete, got.Action)
	body, err := os.ReadFile(old.SavePath)
	require.NoError(t, err)
	require.Equal(t, "unrelated", string(body))
}
