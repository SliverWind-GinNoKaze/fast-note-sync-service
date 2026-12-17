package dao

import (
	"context"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/synccursor"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func cursorTestNote() *domain.Note {
	return &domain.Note{VaultID: 10, Action: domain.NoteActionCreate, Path: "a.md", PathHash: "a", Content: "old", ContentHash: util.EncodeHash32("old"), Size: 3, Mtime: 2000, Ctime: 1000}
}

func TestSyncCursorIncludesUncommittedWrite(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	r := NewNoteRepository(d)
	ctx := context.Background()
	_, err := r.ListByUpdatedTimestampMeta(ctx, 0, 10, 1)
	require.NoError(t, err)
	db := d.ResolveDB("user_1")
	start := make(chan struct{})
	release := make(chan struct{})
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("audit-pause", func(tx *gorm.DB) {
		if tx.Statement.Table == "note" {
			close(start)
			<-release
		}
	}))
	done := make(chan error, 1)
	go func() { _, err := r.Create(ctx, cursorTestNote(), 1); done <- err }()
	select {
	case <-start:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("no callback")
	}
	time.Sleep(3 * time.Millisecond)
	cursor := synccursor.BeforeRead(1)
	before, err := r.ListByUpdatedTimestampMeta(ctx, 0, 10, 1)
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, err)
	require.Empty(t, before)
	all, err := r.ListByUpdatedTimestampMeta(ctx, 0, 10, 1)
	require.NoError(t, err)
	require.Len(t, all, 1)
	after, err := r.ListByUpdatedTimestampMeta(ctx, cursor, 10, 1)
	require.NoError(t, err)
	t.Logf("cursor=%d created.timestamp=%d before=%d after=%d full=%d", cursor, all[0].UpdatedTimestamp, len(before), len(after), len(all))
	require.Len(t, after, 1)
}
