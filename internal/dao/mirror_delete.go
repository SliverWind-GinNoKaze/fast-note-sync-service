package dao

import (
	"context"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"gorm.io/gorm"
)

// Guard the UPDATE itself so a queued writer, another connection or a second
// process cannot change the target between the mirror check and deletion.
func deleteRevision(q *gorm.DB, id, vaultID int64, path string, mtime int64, revision *int64, fields map[string]any) error {
	now := timex.Now()
	fields["action"] = "delete"
	fields["updated_timestamp"] = now.UnixMilli()
	fields["updated_at"] = now
	result := q.Where("id = ? AND vault_id = ? AND path = ? AND mtime = ? AND updated_timestamp = ? AND action <> ?", id, vaultID, path, mtime, *revision, "delete").Updates(fields)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	*revision = now.UnixMilli()
	return nil
}

func (r *noteRepository) DeleteIfUnchanged(ctx context.Context, n *domain.Note, uid int64) error {
	return r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		q := db.Model(&model.Note{}).Where("content_hash = ? AND version = ?", n.ContentHash, n.Version)
		return deleteRevision(q, n.ID, n.VaultID, n.Path, n.Mtime, &n.UpdatedTimestamp, map[string]any{
			"rename": 0, "client_type": n.ClientType, "client_name": n.ClientName, "client_version": n.ClientVersion,
		})
	})
}

func (r *fileRepository) DeleteIfUnchanged(ctx context.Context, f *domain.File, uid int64) error {
	return r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		q := db.Model(&model.File{}).Where("content_hash = ?", f.ContentHash)
		return deleteRevision(q, f.ID, f.VaultID, f.Path, f.Mtime, &f.UpdatedTimestamp, map[string]any{"rename": 0})
	})
}

func (r *folderRepository) DeleteIfUnchanged(ctx context.Context, f *domain.Folder, uid int64) error {
	return r.Dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		return deleteRevision(db.Model(&model.Folder{}), f.ID, f.VaultID, f.Path, f.Mtime, &f.UpdatedTimestamp, map[string]any{})
	})
}
