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
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// GetResourceHeads returns authoritative current metadata and canonical revision tokens
// ("sha256:...", "deleted:<ts>", or "absent") for a bounded batch of normalized paths.
func (d *Dao) GetResourceHeads(ctx context.Context, uid, vaultID int64, kind string, paths []string) ([]domain.ResourceHead, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var table schema.Tabler
	var keyPrefix, modelName string
	var location func(int64) string

	switch kind {
	case "note":
		modelName = "Note"
		table = &model.Note{}
		keyPrefix = "user_"
		location = func(id int64) string { return filepath.Join(d.GetNoteFolderPath(uid, id), "content.txt") }
	case "setting":
		modelName = "Setting"
		table = &model.Setting{}
		keyPrefix = "user_setting_"
		location = func(id int64) string { return filepath.Join(d.GetSettingFolderPath(uid, id), "content.txt") }
	case "file":
		modelName = "File"
		table = &model.File{}
		keyPrefix = "user_file_"
		location = func(id int64) string { return filepath.Join(d.GetFileFolderPath(uid, id), "file.dat") }
	case "folder":
		modelName = "Folder"
		table = &model.Folder{}
		keyPrefix = "user_folder_"
	default:
		return nil, fmt.Errorf("unsupported resource kind %q", kind)
	}

	key := fmt.Sprintf("%s%d", keyPrefix, uid)
	db := d.modelDB(key, modelName)
	if db.Error != nil {
		return nil, db.Error
	}

	heads := make([]domain.ResourceHead, len(paths))
	for i, raw := range paths {
		p := util.NormalizePath(raw)
		heads[i] = domain.ResourceHead{Path: p, PathHash: util.EncodeHash32(p), Revision: "absent"}
	}

	rows, err := lookupHeadRows(db.WithContext(ctx), table, vaultID, kind, heads)
	if err != nil {
		return nil, err
	}
	for i, row := range rows {
		if row == nil {
			continue
		}
		head := &heads[i]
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

// Match by input position, including duplicate requests. An ambiguous row
// must never turn into an "absent" version or authorize a queued deletion.
func lookupHeadRows(db *gorm.DB, table schema.Tabler, vaultID int64, kind string, heads []domain.ResourceHead) ([]*resourceHead, error) {
	rows := make([]*resourceHead, len(heads))
	match := func(i int, row *resourceHead) {
		h := &heads[i]
		if h.Revision == "" {
			return
		}
		if rows[i] != nil || row.Path != h.Path || row.PathHash != h.PathHash {
			h.Revision = ""
			rows[i] = nil
			return
		}
		rows[i] = row
	}
	columns := "id, path, path_hash, action, updated_timestamp, mtime, ctime"
	if kind != "folder" {
		columns += ", size, content_hash"
	}
	const predicate = "vault_id = ? AND (path_hash = ? OR path = ?)"
	// MySQL can scan both prefix indexes for a single OR predicate.
	// Split the probes just as in a batch, excluding the same row twice.
	if len(heads) == 1 && kind == "setting" && db.Name() == "mysql" {
		h := heads[0]
		base := "SELECT " + columns + " FROM " + db.Statement.Quote(table.TableName()) + " WHERE vault_id = ? AND "
		var candidates []resourceHead
		err := db.Raw(base+"path_hash = ? UNION ALL "+base+"path = ? AND (path_hash IS NULL OR path_hash <> ?) LIMIT 2", vaultID, h.PathHash, vaultID, h.Path, h.PathHash).Find(&candidates).Error
		if err != nil {
			return nil, err
		}
		for i := range candidates {
			match(0, &candidates[i])
		}
		return rows, nil
	}
	if len(heads) > 1 && len(heads) <= domain.MaxResourceHeadsBatch {
		limit := 2*len(heads) + 1 // A truncated result cannot prove that a key is unique.
		switch db.Dialector.Name() {
		case "sqlite":
			// FNS SQLite columns use bytewise equality. Collect the candidate
			// set once and associate each row with every matching input.
			names, hashes := make([]string, len(heads)), make([]string, len(heads))
			for i, h := range heads {
				names[i], hashes[i] = h.Path, h.PathHash
			}
			var candidates []resourceHead
			if err := db.Table(table.TableName()).Select(columns).
				Where("vault_id = ? AND (path_hash IN ? OR path IN ?)", vaultID, hashes, names).
				Limit(limit).Find(&candidates).Error; err != nil {
				return nil, err
			}
			// If truncated, use the bounded per-path lookup below.
			if len(candidates) < limit {
				byPath, byHash := make(map[string][]int), make(map[string][]int)
				for i, h := range heads {
					byPath[h.Path] = append(byPath[h.Path], i)
					byHash[h.PathHash] = append(byHash[h.PathHash], i)
				}
				for n := range candidates {
					row := &candidates[n]
					for _, i := range byPath[row.Path] {
						match(i, row)
					}
					for _, i := range byHash[row.PathHash] {
						if heads[i].Path != row.Path {
							match(i, row)
						}
					}
				}
				return rows, nil
			}
		case "mysql", "postgres":
			hits, err := lookupHeadSlots(db, table.TableName(), vaultID, columns, heads, limit)
			if err != nil {
				return nil, err
			}
			if len(hits) < limit {
				for i := range hits {
					match(hits[i].Slot, &hits[i].Row)
				}
				return rows, nil
			}
		}
	}
	for i, h := range heads {
		var candidates []resourceHead
		if err := db.Table(table.TableName()).Select(columns).Where(predicate, vaultID, h.PathHash, h.Path).
			Limit(2).Find(&candidates).Error; err != nil {
			return nil, err
		}
		for j := range candidates {
			match(i, &candidates[j])
		}
	}
	return rows, nil
}

type headHit struct {
	Slot int
	Row  resourceHead `gorm:"embedded"`
}

// Keep equality in the database (e.g. case-insensitive MySQL paths). Split
// hash and path lookups so each join can use its own composite vault index.
// A row satisfying both predicates must be returned only once per input.
func lookupHeadSlots(db *gorm.DB, table string, vaultID int64, columns string, heads []domain.ResourceHead, limit int) ([]headHit, error) {
	name := db.Statement.Quote(table)
	var prefix, source string
	var args []any
	if db.Name() == "postgres" {
		// A fixed statement lets pgx reuse a plan across batch sizes. Pass slice
		// pointers so GORM binds two arrays instead of expanding IN-list arguments.
		hashes, paths := make([]string, len(heads)), make([]string, len(heads))
		for i, h := range heads {
			hashes[i], paths[i] = h.PathHash, h.Path
		}
		prefix = "WITH q AS (SELECT n-1 AS slot,hk,p FROM unnest(?::text[],?::text[]) WITH ORDINALITY AS t(hk,p,n)) "
		source = "q"
		args = []any{&hashes, &paths, vaultID, vaultID, limit}
	} else {
		var input strings.Builder
		args = make([]any, 0, 4*len(heads)+3)
		// Anchor both comparisons to the real column collations. Derived
		// tables also work on MySQL versions without CTEs or VALUES rows.
		fmt.Fprintf(&input, "(SELECT 0 AS slot, path_hash AS hk, path AS p FROM %s WHERE FALSE", name)
		for i, h := range heads {
			fmt.Fprintf(&input, " UNION ALL SELECT %d,?,?", i)
			args = append(args, h.PathHash, h.Path)
		}
		source = input.String() + ") AS q"
		args = append(args, vaultID)
		args = append(args, args...)
		args = append(args, limit)
	}
	base := "SELECT q.slot, " + columns + " FROM " + source + " JOIN " + name + " AS r ON r.vault_id = ? AND "
	query := prefix + base + "r.path_hash = q.hk UNION ALL " +
		base + "r.path = q.p AND (r.path_hash IS NULL OR r.path_hash <> q.hk) LIMIT ?"
	var hits []headHit
	err := db.Raw(query, args...).Find(&hits).Error
	return hits, err
}
