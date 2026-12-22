package dao

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type resourceMutation func(*gorm.DB, *resourceWrite, *domain.CommittedResource) error

func (d *Dao) commitResource(ctx context.Context, uid int64, repo daoDBCustomKey, action string, p domain.ResourceCommit, mutate resourceMutation) (domain.CommittedResource, error) {
	fields := []string{p.Path, p.Expected, p.Content, p.ContentHash}
	if p.OldPath != "" {
		fields = append(fields, p.OldPath)
	}
	receipt := operationReceipt(uid, p.VaultID, p.OpID, action, p.Ctime, p.Mtime, fields...)
	var result domain.CommittedResource
	err := d.ExecuteWrite(ctx, uid, repo, func(db *gorm.DB) error {
		replay, err := d.commitOperation(db, repo.GetKey(uid), &receipt, func(tx *gorm.DB, w *resourceWrite) error {
			if err := mutate(tx, w, &result); err != nil {
				return err
			}
			receipt.ResourceID, receipt.LastTime = result.ID, result.LastTime
			return nil
		})
		if err == nil {
			result.ID, result.LastTime, result.Replay = receipt.ResourceID, receipt.LastTime, replay
		}
		return err
	})
	if err != nil {
		return domain.CommittedResource{}, err
	}
	return result, nil
}

type resourceHead struct {
	ID, FID, UpdatedTimestamp, Mtime, Ctime, Size int64
	Path, PathHash, Action, ContentHash           string
}

func resourceAt(tx *gorm.DB, table any, vault int64, path, pathHash string) (resourceHead, error) {
	var rows []resourceHead
	q := tx.Model(table).Select("*").Clauses(clause.Locking{Strength: "UPDATE"}).Where("vault_id = ? AND (path_hash = ? OR path = ?)", vault, pathHash, path).Limit(2).Find(&rows)
	if q.Error != nil {
		return resourceHead{}, q.Error
	}
	if len(rows) == 0 {
		return resourceHead{}, nil
	}
	old := rows[0]
	if len(rows) != 1 || old.Action == "delete" || old.Path != path || old.PathHash != pathHash {
		return resourceHead{}, domain.ErrPrecondition
	}
	return old, nil
}

func conditionalHead(tx *gorm.DB, table any, p domain.ResourceCommit, location func(int64) string) (resourceHead, error) {
	old, err := resourceAt(tx, table, p.VaultID, p.Path, p.PathHash)
	if err != nil {
		return old, err
	}
	if (old.ID == 0) != (p.Expected == "absent") {
		return old, domain.ErrPrecondition
	}
	if old.ID == 0 {
		return old, nil
	}
	body, err := os.Open(location(old.ID))
	if errors.Is(err, os.ErrNotExist) {
		return old, domain.ErrPrecondition
	}
	if err != nil {
		return old, err
	}
	revision, err := domain.ReadNoteRevision(old.UpdatedTimestamp, old.Mtime, body)
	if err = errors.Join(err, body.Close()); err != nil {
		return old, err
	}
	if revision != p.Expected {
		return old, domain.ErrPrecondition
	}
	return old, nil
}

func (r *settingRepository) CommitResource(ctx context.Context, uid int64, p domain.ResourceCommit) (domain.CommittedResource, error) {
	r.setting(uid)
	return r.dao.commitResource(ctx, uid, r, "SettingCommit/1", p, func(tx *gorm.DB, w *resourceWrite, res *domain.CommittedResource) error {
		old, err := conditionalHead(tx, &model.Setting{}, p, func(id int64) string { return filepath.Join(r.dao.GetSettingFolderPath(uid, id), "content.txt") })
		if err != nil {
			return err
		}
		now := timex.Now()
		res.Created = old.ID == 0
		res.ContentChanged = res.Created || old.ContentHash != p.ContentHash
		m := &model.Setting{ID: old.ID, VaultID: p.VaultID, Action: "modify", Path: p.Path, PathHash: p.PathHash, Size: p.Size, ContentHash: p.ContentHash, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedAt: now, UpdatedTimestamp: max(now.UnixMilli(), old.UpdatedTimestamp+1)}
		if res.Created {
			m.Action = "create"
			m.CreatedAt = now
		}
		if err := saveResourceRow(tx, m, res.Created, false); err != nil {
			return err
		}
		res.ID, res.LastTime = m.ID, m.UpdatedTimestamp
		return w.saveText(r.dao, r.dao.GetSettingFolderPath(uid, m.ID), p.Content)
	})
}

func (r *fileRepository) CommitResource(ctx context.Context, uid int64, p domain.ResourceCommit) (domain.CommittedResource, error) {
	r.file(uid)
	return r.dao.commitResource(ctx, uid, r, "FileCommit/1", p, func(tx *gorm.DB, w *resourceWrite, res *domain.CommittedResource) error {
		if p.TempPath == "" {
			return domain.ErrUploadRequired
		}
		location := func(id int64) string { return filepath.Join(r.dao.GetFileFolderPath(uid, id), "file.dat") }
		old, err := conditionalHead(tx, &model.File{}, p, location)
		if err != nil {
			return err
		}
		now := timex.Now()
		res.Created = old.ID == 0
		m := &model.File{ID: old.ID, VaultID: p.VaultID, FID: old.FID, Action: "modify", Path: p.Path, PathHash: p.PathHash, Size: p.Size, ContentHash: p.ContentHash, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedAt: now, UpdatedTimestamp: max(now.UnixMilli(), old.UpdatedTimestamp+1)}
		if res.Created {
			m.Action = "create"
			m.CreatedAt = now
		}
		if err := saveResourceRow(tx, m, res.Created, false); err != nil {
			return err
		}
		res.ID, res.LastTime = m.ID, m.UpdatedTimestamp
		return w.installAttachment(p.TempPath, location(m.ID))
	})
}

func (r *folderRepository) CommitResource(ctx context.Context, uid int64, p domain.ResourceCommit) (domain.CommittedResource, error) {
	r.folder(uid)
	return r.Dao.commitResource(ctx, uid, r, "FolderCommit/1", p, func(tx *gorm.DB, _ *resourceWrite, res *domain.CommittedResource) error {
		if p.Expected != "absent" {
			return domain.ErrPrecondition
		}
		old, err := resourceAt(tx, &model.Folder{}, p.VaultID, p.Path, p.PathHash)
		if err != nil {
			return err
		}
		if old.ID != 0 {
			return domain.ErrPrecondition
		}
		var fid int64
		if idx := strings.LastIndexByte(p.Path, '/'); idx >= 0 {
			parent := p.Path[:idx]
			row, err := resourceAt(tx, &model.Folder{}, p.VaultID, parent, util.EncodeHash32(parent))
			if err != nil {
				return err
			}
			if row.ID == 0 {
				return domain.ErrPrecondition
			}
			fid = row.ID
		}
		now := timex.Now()
		m := &model.Folder{VaultID: p.VaultID, FID: fid, Level: int64(strings.Count(p.Path, "/") + 1), Action: "create", Path: p.Path, PathHash: p.PathHash, Ctime: p.Ctime, Mtime: p.Mtime, CreatedAt: now, UpdatedAt: now, UpdatedTimestamp: now.UnixMilli()}
		if err := tx.Create(m).Error; err != nil {
			return err
		}
		res.ID, res.LastTime, res.Created = m.ID, m.UpdatedTimestamp, true
		return nil
	})
}
