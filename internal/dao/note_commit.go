package dao

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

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

// Length-prefix every variable field. Context and transport may change on retry.
func noteReceipt(uid int64, opID, expected string, n domain.Note) model.OperationReceipt {
	key := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s", uid, n.VaultID, opID)))
	h := sha256.New()
	fmt.Fprintf(h, "NoteCommit/1:%d:%d:", n.Ctime, n.Mtime)
	for _, s := range []string{n.Path, expected, n.Content} {
		fmt.Fprintf(h, "%d:", len(s))
		for len(s) > 0 {
			size := min(len(s), 32<<10)
			_, _ = io.WriteString(h, s[:size])
			s = s[size:]
		}
	}
	return model.OperationReceipt{OperationKey: fmt.Sprintf("%x", key), Fingerprint: fmt.Sprintf("%x", h.Sum(nil)), VaultID: n.VaultID}
}

// Lazily migrate only databases that receive strict commands. Avoid modifying
// a legacy database just because the next binary was started.
func (d *Dao) ensureReceiptSchema(key string, db *gorm.DB) error {
	cacheKey := key + "#operation_receipt_v1"
	type migration struct {
		once sync.Once
		err  error
	}
	entry, _ := d.onceKeys.LoadOrStore(cacheKey, &migration{})
	m := entry.(*migration)
	m.once.Do(func() {
		cfg := d.resolveConfig(key)
		if cfg.AutoMigrate == nil || *cfg.AutoMigrate {
			m.err = db.AutoMigrate(&model.OperationReceipt{})
		}
	})
	if m.err != nil {
		d.onceKeys.CompareAndDelete(cacheKey, m)
	}
	return m.err
}

func (r *noteRepository) CommitNote(ctx context.Context, uid int64, opID, expected string, n domain.Note) (*domain.Note, bool, error) {
	receipt := noteReceipt(uid, opID, expected, n)
	var replay bool
	err := r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		r.note(uid)
		if err := r.dao.ensureReceiptSchema(r.GetKey(uid), db); err != nil {
			return err
		}
		var m *model.Note
		err := r.dao.writeResource(db, func(tx *gorm.DB, w *resourceWrite) error {
			var prior model.OperationReceipt
			lookup := tx.Where("operation_key = ?", receipt.OperationKey).Limit(1).Find(&prior)
			if lookup.Error != nil {
				return lookup.Error
			}
			if lookup.RowsAffected != 0 {
				if prior.Fingerprint != receipt.Fingerprint {
					return domain.ErrOperationReused
				}
				n.ID, n.Version, n.UpdatedTimestamp = prior.ResourceID, prior.Version, prior.LastTime
				replay = true
				return nil
			}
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
			return tx.Create(&receipt).Error
		})
		if err == nil && !replay {
			r.upsertFTS(m, n.Content, uid)
		}
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return &n, replay, nil
}
