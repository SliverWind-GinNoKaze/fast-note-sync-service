package dao

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
)

// GetResourceHeads returns authoritative current metadata and canonical revision tokens
// ("sha256:...", "deleted:<ts>", or "absent") for a bounded batch of normalized paths.
func (d *Dao) GetResourceHeads(ctx context.Context, uid, vaultID int64, kind string, paths []string) ([]domain.ResourceHead, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var table any
	var keyPrefix string
	var location func(int64) string

	switch kind {
	case "note":
		table = &model.Note{}
		keyPrefix = "user_"
		location = func(id int64) string { return filepath.Join(d.GetNoteFolderPath(uid, id), "content.txt") }
	case "setting":
		table = &model.Setting{}
		keyPrefix = "user_setting_"
		location = func(id int64) string { return filepath.Join(d.GetSettingFolderPath(uid, id), "content.txt") }
	case "file":
		table = &model.File{}
		keyPrefix = "user_file_"
		location = func(id int64) string { return filepath.Join(d.GetFileFolderPath(uid, id), "file.dat") }
	case "folder":
		table = &model.Folder{}
		keyPrefix = "user_folder_"
	default:
		return nil, fmt.Errorf("unsupported resource kind %q", kind)
	}

	key := fmt.Sprintf("%s%d", keyPrefix, uid)
	db := d.ResolveDB(key)
	if db == nil {
		return nil, fmt.Errorf("failed to resolve database for %s", key)
	}
	// Ensure base table exists so querying a fresh tenant returns "absent" rather than SQL no-such-table.
	switch kind {
	case "note":
		NewNoteRepository(d).(*noteRepository).note(uid)
	case "setting":
		NewSettingRepository(d).(*settingRepository).setting(uid)
	case "file":
		NewFileRepository(d).(*fileRepository).file(uid)
	case "folder":
		NewFolderRepository(d).(*folderRepository).folder(uid)
	}

	heads := make([]domain.ResourceHead, len(paths))
	for i, raw := range paths {
		p := util.NormalizePath(raw)
		heads[i] = domain.ResourceHead{Path: p, PathHash: util.EncodeHash32(p), Revision: "absent"}
	}

	// SQLite uses bytewise path equality in the FNS schema. Other backends may
	// use case- or accent-insensitive collations. Let those databases match
	// each input directly, as before, so an ambiguous path never looks absent.
	var byPath, byHash map[string][]*resourceHead
	if len(heads) > 1 && len(heads) <= 200 && db.Dialector.Name() == "sqlite" {
		names, hashes := make([]string, len(heads)), make([]string, len(heads))
		for i, head := range heads {
			names[i], hashes[i] = head.Path, head.PathHash
		}
		columns := "id, path, path_hash, action, updated_timestamp, mtime, ctime"
		if kind != "folder" {
			columns += ", size, content_hash"
		}
		var rows []resourceHead
		// Bound memory even for damaged tables with many duplicate rows.
		limit := 2*len(heads) + 1
		if err := db.WithContext(ctx).Model(table).Select(columns).
			Where("vault_id = ? AND (path_hash IN ? OR path IN ?)", vaultID, hashes, names).
			Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
		if len(rows) < limit {
			byPath, byHash = make(map[string][]*resourceHead), make(map[string][]*resourceHead)
			for i := range rows {
				r := &rows[i]
				byPath[r.Path] = append(byPath[r.Path], r)
				byHash[r.PathHash] = append(byHash[r.PathHash], r)
			}
		}
	}

	for i := range heads {
		head := &heads[i]
		var row *resourceHead
		if byPath != nil {
			p, h := byPath[head.Path], byHash[head.PathHash]
			if len(p) == 0 && len(h) == 0 {
				continue
			}
			// Both keys must identify the same unique row, including tombstones.
			if len(p) != 1 || len(h) != 1 || p[0] != h[0] {
				head.Revision = ""
				continue
			}
			row = p[0]
		} else {
			var rows []resourceHead
			if err := db.WithContext(ctx).Model(table).Select("*").
				Where("vault_id = ? AND (path_hash = ? OR path = ?)", vaultID, head.PathHash, head.Path).
				Limit(2).Find(&rows).Error; err != nil {
				return nil, err
			}
			if len(rows) == 0 {
				continue
			}
			if len(rows) != 1 || rows[0].Path != head.Path || rows[0].PathHash != head.PathHash {
				head.Revision = ""
				continue
			}
			row = &rows[0]
		}
		head.LastTime = row.UpdatedTimestamp
		head.Mtime = row.Mtime
		head.Ctime = row.Ctime
		head.Size = row.Size
		head.ContentHash = row.ContentHash
		if row.Action == "delete" {
			head.Deleted = true
			head.Revision = domain.TombstoneRevision(row.UpdatedTimestamp)
			continue
		}
		var rev string
		var err error
		if kind == "folder" {
			rev, err = domain.ReadNoteRevision(row.UpdatedTimestamp, row.Mtime, strings.NewReader(""))
		} else {
			rev, err = readFileRevision(row.UpdatedTimestamp, row.Mtime, location(row.ID))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		head.Exists = true
		head.Deleted = false
		head.Revision = rev
	}
	return heads, nil
}
