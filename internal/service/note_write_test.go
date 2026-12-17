package service_test

import (
	"context"
	"os"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/dao"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	servicemocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupNoteWriteTest(t *testing.T) (service.NoteService, domain.NoteRepository, *gorm.DB) {
	t.Helper()
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll("storage/database", 0755))
	ctx := context.Background()
	mainDB, err := gorm.Open(sqlite.Open("storage/database/db.sqlite3"), &gorm.Config{})
	require.NoError(t, err)
	cfg := &config.DatabaseConfig{Type: "sqlite", Path: "storage/database/db.sqlite3", EnableWriteQueue: util.Ptr(false)}
	enabled := false
	d := dao.New(mainDB, ctx, dao.WithConfig(cfg), dao.WithUserDatabaseConfig(cfg), dao.WithLogger(zap.NewNop()), dao.WithBleveManager(dao.NewBleveManager(&enabled, nil, zap.NewNop())))
	t.Cleanup(func() { _ = d.CloseAll() })
	r := dao.NewNoteRepository(d)
	_, err = r.Create(ctx, &domain.Note{VaultID: 1, Action: domain.NoteActionCreate, Path: "a.md", PathHash: "a", Content: "old", ContentHash: util.EncodeHash32("old"), Size: 3, Mtime: 1700000000000, Ctime: 1700000000000}, 1)
	require.NoError(t, err)
	v := new(servicemocks.MockVaultService)
	v.On("MustGetID", mock.Anything, int64(1), "v").Return(int64(1), nil)
	s := service.NewNoteService(nil, r, nil, nil, nil, nil, v, nil, nil, nil, nil, nil)
	return s, r, d.ResolveDB("user_1")
}

func TestNoteService_RenameTargetSQLFailurePreservesSource(t *testing.T) {
	s, r, db := setupNoteWriteTest(t)
	ctx := context.Background()
	require.NoError(t, db.Exec("CREATE TRIGGER fail_note BEFORE INSERT ON note WHEN NEW.path='b.md' BEGIN SELECT RAISE(ABORT, 'audit-write-failure'); END").Error)
	_, _, err := s.Rename(ctx, 1, &dto.NoteRenameRequest{Vault: "v", Path: "b.md", PathHash: "b", OldPath: "a.md", OldPathHash: "a"})
	require.Error(t, err)
	old, err := r.GetMetaByPathHash(ctx, "a", 1, 1, true)
	require.NoError(t, err)
	_, err = r.GetMetaByPathHash(ctx, "b", 1, 1, true)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	require.Equal(t, domain.NoteActionCreate, old.Action)
	require.Zero(t, old.Rename)
	active, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, "old", active.Content)
}

func TestNoteService_DeleteBetweenCheckAndWriteWins(t *testing.T) {
	s, r, _ := setupNoteWriteTest(t)
	ctx := context.Background()
	const tm int64 = 1700000000100
	_, pre, _, err := s.UpdateCheckWithNote(ctx, 1, &dto.NoteUpdateCheckRequest{Vault: "v", Path: "a.md", PathHash: "a", ContentHash: util.EncodeHash32("new"), Mtime: tm, Ctime: tm})
	require.NoError(t, err)
	tomb, err := s.Delete(ctx, 1, &dto.NoteDeleteRequest{Vault: "v", Path: "a.md", PathHash: "a"})
	require.NoError(t, err)
	require.Greater(t, tomb.UpdatedTimestamp, tm)
	_, result, err := s.ModifyOrCreate(ctx, 1, &dto.NoteModifyOrCreateRequest{Vault: "v", Path: "a.md", PathHash: "a", Content: "new", ContentHash: util.EncodeHash32("new"), Mtime: tm, Ctime: tm}, true, pre)
	require.NoError(t, err)
	require.Equal(t, string(domain.NoteActionDelete), result.Action)
	n, err := r.GetMetaByPathHash(ctx, "a", 1, 1, true)
	require.NoError(t, err)
	require.Equal(t, tomb.UpdatedTimestamp, n.UpdatedTimestamp)
	require.Equal(t, domain.NoteActionDelete, n.Action)
}

func TestNoteService_ChangedVersionAfterCheckRejectsStaleMerge(t *testing.T) {
	s, r, _ := setupNoteWriteTest(t)
	ctx := context.Background()
	checked, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	concurrent := *checked
	concurrent.Version++
	concurrent.Content = "other"
	concurrent.ContentHash = util.EncodeHash32(concurrent.Content)
	_, err = r.Update(ctx, &concurrent, 1)
	require.NoError(t, err)
	for _, base := range []*domain.Note{checked, nil} {
		_, _, err = s.ModifyOrCreate(ctx, 1, &dto.NoteModifyOrCreateRequest{Vault: "v", Path: "a.md", PathHash: "a", Content: "merged", ContentHash: util.EncodeHash32("merged")}, true, base)
		require.ErrorIs(t, err, code.ErrorNoteConflict)
	}
	after, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, concurrent.Content, after.Content)
}

func TestNoteService_MirrorDeleteRejectsEditAfterPreview(t *testing.T) {
	s, r, db := setupNoteWriteTest(t)
	ctx := context.Background()
	preview, err := s.Get(ctx, 1, &dto.NoteGetRequest{Vault: "v", Path: "a.md", PathHash: "a"})
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE note SET version=version+1 WHERE id=?", preview.ID).Error)
	params := &dto.NoteDeleteRequest{Vault: "v", Path: "a.md", PathHash: "a", MirrorTarget: preview}
	_, err = s.Delete(ctx, 1, params)
	require.Error(t, err)
	current, err := r.GetByPathHash(ctx, "a", 1, 1)
	require.NoError(t, err)
	require.Equal(t, domain.NoteActionCreate, current.Action)
	params.MirrorTarget, err = s.Get(ctx, 1, &dto.NoteGetRequest{Vault: "v", Path: "a.md", PathHash: "a"})
	require.NoError(t, err)
	deleted, err := s.Delete(ctx, 1, params)
	require.NoError(t, err)
	require.Equal(t, string(domain.NoteActionDelete), deleted.Action)
}
