package dao

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (r *noteRepository) installNote(tx *gorm.DB, w *resourceWrite, uid int64, m *model.Note, body string, create, rename bool) error {
	if err := saveResourceRow(tx, m, create, rename, "content_last_snapshot", "content_last_snapshot_hash"); err != nil {
		return err
	}
	return w.saveText(r.dao, r.dao.GetNoteFolderPath(uid, m.ID), body)
}

func (r *noteRepository) CommitNote(ctx context.Context, uid int64, opID, expected string, n domain.Note) (*domain.Note, bool, error) {
	receipt := operationReceipt(uid, n.VaultID, opID, "NoteCommit/1", n.Ctime, n.Mtime, n.Path, expected, n.Content)
	var replay bool
	err := r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		r.note(uid)
		var m *model.Note
		var err error
		replay, err = r.dao.commitOperation(db, r.GetKey(uid), &receipt, func(tx *gorm.DB, w *resourceWrite) error {
			var rows []model.Note
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("vault_id = ? AND (path_hash = ? OR path = ?)", n.VaultID, n.PathHash, n.Path).Limit(2).Find(&rows).Error; err != nil {
				return err
			}
			now := timex.Now()
			create := len(rows) == 0
			n.Action, n.Version, n.UpdatedTimestamp = domain.NoteActionCreate, 1, now.UnixMilli()
			if create {
				if expected != "absent" {
					return domain.ErrPrecondition
				}
			} else {
				old := rows[0]
				if len(rows) != 1 || old.Path != n.Path || old.PathHash != n.PathHash || old.Action == "delete" || expected == "absent" {
					return domain.ErrPrecondition
				}
				body, err := os.Open(filepath.Join(r.dao.GetNoteFolderPath(uid, old.ID), "content.txt"))
				if errors.Is(err, os.ErrNotExist) {
					return domain.ErrPrecondition
				}
				if err != nil {
					return err
				}
				revision, err := domain.ReadNoteRevision(old.UpdatedTimestamp, old.Mtime, body)
				if err = errors.Join(err, body.Close()); err != nil {
					return err
				}
				if revision != expected {
					return domain.ErrPrecondition
				}
				n.ID, n.FID, n.Version, n.Action = old.ID, old.FID, old.Version+1, domain.NoteActionModify
				n.UpdatedTimestamp = max(n.UpdatedTimestamp, old.UpdatedTimestamp+1)
			}
			m = r.toModel(&n)
			m.Content = ""
			m.UpdatedAt = now
			if create {
				m.CreatedAt = now
			}
			if err := r.installNote(tx, w, uid, m, n.Content, create, false); err != nil {
				return err
			}
			n.ID = m.ID
			receipt.ResourceID, receipt.Version, receipt.LastTime = m.ID, m.Version, m.UpdatedTimestamp
			return nil
		})
		if err == nil && !replay {
			r.upsertFTS(m, n.Content, uid)
		}
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if replay {
		n.ID, n.Version, n.UpdatedTimestamp = receipt.ResourceID, receipt.Version, receipt.LastTime
	}
	return &n, replay, nil
}
