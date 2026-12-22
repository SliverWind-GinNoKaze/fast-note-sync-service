package dao

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"gorm.io/gorm"
)

func retireCommitted(tx *gorm.DB, table any, p domain.ResourceCommit, old resourceHead, out *domain.CommittedResource) error {
	out.ID, out.Ctime, out.Mtime, out.Size, out.ContentHash = old.ID, old.Ctime, old.Mtime, old.Size, old.ContentHash
	now := timex.Now()
	out.LastTime = max(now.UnixMilli(), old.UpdatedTimestamp+1)
	fields := map[string]any{"action": "delete", "updated_at": now, "updated_timestamp": out.LastTime}
	if _, folder := table.(*model.Folder); !folder && p.OldPath != "" {
		fields["rename"] = 1
	}
	result := tx.Model(table).Where("id = ? AND vault_id = ? AND action <> ? AND updated_timestamp = ?", old.ID, p.VaultID, "delete", old.UpdatedTimestamp).Updates(fields)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return domain.ErrPrecondition
	}
	return nil
}

func (r *settingRepository) CommitResourceStructure(ctx context.Context, uid int64, p domain.ResourceCommit) (domain.CommittedResource, error) {
	r.setting(uid)
	return r.dao.commitResource(ctx, uid, r, "SettingCommitDelete/1", p, func(tx *gorm.DB, _ *resourceWrite, res *domain.CommittedResource) error {
		if p.OldPath != "" {
			return domain.ErrPrecondition
		}
		old, err := conditionalHead(tx, &model.Setting{}, p, func(id int64) string { return filepath.Join(r.dao.GetSettingFolderPath(uid, id), "content.txt") })
		if err != nil {
			return err
		}
		return retireCommitted(tx, &model.Setting{}, p, old, res)
	})
}

func structureSource(tx *gorm.DB, table any, p domain.ResourceCommit) (domain.ResourceCommit, error) {
	if p.OldPath != "" {
		target, err := resourceAt(tx, table, p.VaultID, p.Path, p.PathHash)
		if err != nil {
			return p, err
		}
		if target.ID != 0 {
			return p, domain.ErrPrecondition
		}
		p.Path, p.PathHash = p.OldPath, util.EncodeHash32(p.OldPath)
	}
	return p, nil
}

func (r *fileRepository) CommitResourceStructure(ctx context.Context, uid int64, p domain.ResourceCommit) (domain.CommittedResource, error) {
	r.file(uid)
	return r.dao.commitResource(ctx, uid, r, "FileCommitStructure/1", p, func(tx *gorm.DB, w *resourceWrite, res *domain.CommittedResource) error {
		src, err := structureSource(tx, &model.File{}, p)
		if err != nil {
			return err
		}
		location := func(id int64) string { return filepath.Join(r.dao.GetFileFolderPath(uid, id), "file.dat") }
		old, err := conditionalHead(tx, &model.File{}, src, location)
		if err != nil {
			return err
		}
		if err := retireCommitted(tx, &model.File{}, p, old, res); err != nil {
			return err
		}
		if p.OldPath == "" {
			return nil
		}
		now := timex.Now()
		dst := &model.File{VaultID: p.VaultID, Path: p.Path, PathHash: p.PathHash, Action: "create", ContentHash: old.ContentHash, Size: old.Size, Mtime: old.Mtime, Ctime: old.Ctime, UpdatedTimestamp: res.LastTime, UpdatedAt: now, CreatedAt: now}
		if err := tx.Create(dst).Error; err != nil {
			return err
		}
		res.ID = dst.ID
		return w.installAttachment(location(old.ID), location(dst.ID))
	})
}

// Only individual empty folders may be retired. Never infer recursive
// authority from the version of a single directory.
func (r *folderRepository) CommitResourceStructure(ctx context.Context, uid int64, p domain.ResourceCommit) (domain.CommittedResource, error) {
	r.folder(uid)
	return r.Dao.commitResource(ctx, uid, r, "FolderCommitStructure/1", p, func(tx *gorm.DB, _ *resourceWrite, res *domain.CommittedResource) error {
		src, err := structureSource(tx, &model.Folder{}, p)
		if err != nil {
			return err
		}
		old, err := resourceAt(tx, &model.Folder{}, p.VaultID, src.Path, src.PathHash)
		if err != nil {
			return err
		}
		revision, err := domain.ReadNoteRevision(old.UpdatedTimestamp, old.Mtime, strings.NewReader(""))
		if err != nil {
			return err
		}
		if old.ID == 0 || revision != p.Expected || isPathWithinPrefix(p.Path, src.Path) {
			return domain.ErrPrecondition
		}
		notes, err := NewNoteRepository(r.Dao).ListByPathPrefixMeta(ctx, src.Path, p.VaultID, uid)
		if err != nil {
			return err
		}
		if len(notes) > 0 {
			return domain.ErrPrecondition
		}
		files, err := NewFileRepository(r.Dao).ListByPathPrefix(ctx, src.Path, p.VaultID, uid)
		if err != nil {
			return err
		}
		if len(files) > 0 {
			return domain.ErrPrecondition
		}
		var children []string
		prefix := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(src.Path)
		if err := tx.Model(&model.Folder{}).Where("vault_id = ? AND action <> ? AND (fid = ? OR path LIKE ? ESCAPE '!')", p.VaultID, "delete", old.ID, prefix+"/%").Limit(1).Pluck("path", &children).Error; err != nil {
			return err
		}
		if len(children) > 0 {
			return domain.ErrPrecondition
		}
		if err := retireCommitted(tx, &model.Folder{}, p, old, res); err != nil {
			return err
		}
		if p.OldPath == "" {
			return nil
		}
		var fid int64
		if i := strings.LastIndexByte(p.Path, '/'); i >= 0 {
			parent := p.Path[:i]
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
		dst := &model.Folder{VaultID: p.VaultID, Path: p.Path, PathHash: p.PathHash, FID: fid, Level: int64(strings.Count(p.Path, "/") + 1), Action: "create", Mtime: old.Mtime, Ctime: old.Ctime, UpdatedTimestamp: res.LastTime, UpdatedAt: now, CreatedAt: now}
		if err := tx.Create(dst).Error; err != nil {
			return err
		}
		res.ID = dst.ID
		return nil
	})
}
