package dao

import (
	"context"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (r *noteRepository) CommitStructure(ctx context.Context, uid int64, opID, expected, oldPath string, target domain.Note) (*domain.Note, *domain.Note, bool, error) {
	sourcePath := target.Path
	rename := oldPath != ""
	if rename {
		sourcePath = oldPath
	}
	receipt := operationReceipt(uid, target.VaultID, opID, "NoteCommitStructure/1", 0, 0, target.Path, oldPath, expected)
	var source *domain.Note
	var replay bool
	err := r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		r.note(uid)
		var err error
		replay, err = r.dao.commitOperation(db, r.GetKey(uid), &receipt, func(tx *gorm.DB, w *resourceWrite) error {
			var rows []model.Note
			hash := util.EncodeHash32(sourcePath)
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("vault_id = ? AND (path_hash = ? OR path = ?)", target.VaultID, hash, sourcePath).Limit(2).Find(&rows).Error; err != nil {
				return err
			}
			if len(rows) != 1 || rows[0].Path != sourcePath || rows[0].PathHash != hash || rows[0].Action == "delete" {
				return domain.ErrPrecondition
			}
			if rename {
				existing, err := resourceAt(tx, &model.Note{}, target.VaultID, target.Path, target.PathHash)
				if err != nil {
					return err
				}
				if existing.ID != 0 {
					return domain.ErrPrecondition
				}
			}
			src, err := r.toDomain(&rows[0], uid)
			if err != nil {
				return err
			}
			revision, err := domain.ReadNoteRevision(src.UpdatedTimestamp, src.Mtime, strings.NewReader(src.Content))
			if err != nil {
				return err
			}
			if revision != expected {
				return domain.ErrPrecondition
			}
			source = src
			now := timex.Now()
			src.Action = domain.NoteActionDelete
			src.Rename = 0
			if rename {
				src.Rename = 1
			}
			src.UpdatedTimestamp = max(src.UpdatedTimestamp+1, now.UnixMilli())
			src.ClientName, src.ClientType, src.ClientVersion = target.ClientName, target.ClientType, target.ClientVersion
			retired := tx.Model(&model.Note{}).Where("id = ? AND vault_id = ? AND action <> ? AND version = ? AND updated_timestamp = ?", src.ID, src.VaultID, "delete", src.Version, rows[0].UpdatedTimestamp).Updates(map[string]any{
				"action": "delete", "rename": src.Rename, "updated_timestamp": src.UpdatedTimestamp, "updated_at": now, "client_name": src.ClientName, "client_type": src.ClientType, "client_version": src.ClientVersion})
			if retired.Error != nil {
				return retired.Error
			}
			if retired.RowsAffected != 1 {
				return domain.ErrPrecondition
			}
			if rename {
				target.Action = domain.NoteActionCreate
				target.Content, target.ContentHash, target.Size = src.Content, src.ContentHash, int64(len(src.Content))
				target.Version, target.UpdatedTimestamp, target.Mtime, target.Ctime = src.Version+1, src.UpdatedTimestamp, src.Mtime, src.Ctime
				row := r.toModel(&target)
				row.Content = ""
				row.CreatedAt, row.UpdatedAt = now, now
				if err := r.installNote(tx, w, uid, row, target.Content, true, true); err != nil {
					return err
				}
				target.ID = row.ID
			} else {
				target = *src
			}
			receipt.ResourceID, receipt.Version, receipt.LastTime = target.ID, target.Version, target.UpdatedTimestamp
			return nil
		})
		if err == nil && !replay {
			r.upsertFTS(r.toModel(source), source.Content, uid)
			if rename {
				r.upsertFTS(r.toModel(&target), target.Content, uid)
			}
		}
		return err
	})
	if err != nil {
		return nil, nil, false, err
	}
	if replay {
		target.ID, target.Version, target.UpdatedTimestamp = receipt.ResourceID, receipt.Version, receipt.LastTime
	}
	return source, &target, replay, nil
}
