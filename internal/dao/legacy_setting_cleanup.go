package dao

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"gorm.io/gorm"
)

// LegacySettingCleanupOptions controls the one-off cleanup of client-excluded
// setting rows that remain in historical server databases.
type LegacySettingCleanupOptions struct {
	Patterns       []string
	Vault          string
	UIDs           []int64
	DryRun         bool
	BackupPath     string
	IncludeDeleted bool
}

// LegacySettingCleanupRow is a matched setting row returned in the result.
type LegacySettingCleanupRow struct {
	UID              int64  `json:"uid"`
	VaultID          int64  `json:"vaultId"`
	ID               int64  `json:"id"`
	Action           string `json:"action"`
	Path             string `json:"path"`
	PathHash         string `json:"pathHash,omitempty"`
	ContentHash      string `json:"contentHash,omitempty"`
	Size             int64  `json:"size,omitempty"`
	Mtime            int64  `json:"mtime,omitempty"`
	Ctime            int64  `json:"ctime,omitempty"`
	UpdatedTimestamp int64  `json:"updatedTimestamp,omitempty"`
}

type legacySettingBackupRecord struct {
	LegacySettingCleanupRow
	Content string `json:"content,omitempty"`
}

// LegacySettingCleanupResult summarizes a dry-run or actual cleanup.
type LegacySettingCleanupResult struct {
	DryRun     bool                      `json:"dryRun"`
	Matched    int                       `json:"matched"`
	Deleted    int                       `json:"deleted"`
	BackupFile string                    `json:"backupFile,omitempty"`
	ByUID      map[int64]int             `json:"byUid"`
	Rows       []LegacySettingCleanupRow `json:"rows"`
	Warnings   []string                  `json:"warnings,omitempty"`
}

type legacySettingMatch struct {
	row     LegacySettingCleanupRow
	content string
}

func legacySettingTableName(d *Dao) string {
	if cfg := d.Config(); cfg != nil && cfg.TablePrefix != "" &&
		(cfg.Type == "" || cfg.Type == "sqlite") {
		return cfg.TablePrefix + model.TableNameSetting
	}
	return model.TableNameSetting
}

// CleanupLegacySettings finds setting rows matching client-side exclusion
// patterns, writes a restorable JSONL backup first, then deletes matching rows
// and their content folders. Re-running after a successful cleanup matches 0.
func (d *Dao) CleanupLegacySettings(ctx context.Context, opts LegacySettingCleanupOptions) (*LegacySettingCleanupResult, error) {
	if len(opts.Patterns) == 0 {
		return nil, errors.New("at least one --pattern is required")
	}
	patterns := make([]*regexp.Regexp, 0, len(opts.Patterns))
	for _, raw := range opts.Patterns {
		if strings.TrimSpace(raw) == "" {
			return nil, errors.New("empty --pattern is not allowed")
		}
		re, err := regexp.Compile(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid --pattern %q: %w", raw, err)
		}
		patterns = append(patterns, re)
	}

	uids := append([]int64(nil), opts.UIDs...)
	if len(uids) == 0 {
		var err error
		uids, err = d.GetAllUserUIDs()
		if err != nil {
			return nil, fmt.Errorf("list users: %w", err)
		}
	}

	result := &LegacySettingCleanupResult{
		DryRun: opts.DryRun,
		ByUID:  make(map[int64]int),
		Rows:   make([]LegacySettingCleanupRow, 0),
	}
	matchesByUID := make(map[int64][]legacySettingMatch)
	vaultRepo := NewVaultRepository(d)
	table := legacySettingTableName(d)

	for _, uid := range uids {
		var vaultID *int64
		if opts.Vault != "" {
			vault, err := vaultRepo.GetByName(ctx, opts.Vault, uid)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("resolve vault %q for uid %d: %w", opts.Vault, uid, err)
			}
			id := vault.ID
			vaultID = &id
		}
		db := d.ResolveDB("user_setting_" + strconv.FormatInt(uid, 10))
		if db == nil {
			return nil, fmt.Errorf("setting database unavailable for uid %d", uid)
		}
		q := db.WithContext(ctx).Table(table)
		if vaultID != nil {
			q = q.Where("vault_id = ?", *vaultID)
		}
		if !opts.IncludeDeleted {
			q = q.Where("action <> ?", "delete")
		}
		var rows []LegacySettingCleanupRow
		if err := q.Select("id", "vault_id", "action", "path", "path_hash", "content_hash", "size", "mtime", "ctime", "updated_timestamp").Find(&rows).Error; err != nil {
			return nil, fmt.Errorf("query settings for uid %d: %w", uid, err)
		}
		for _, row := range rows {
			normalized := strings.ReplaceAll(row.Path, "\\", "/")
			matched := false
			for _, re := range patterns {
				if re.MatchString(normalized) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			row.UID = uid
			content := ""
			folder := d.GetSettingFolderPath(uid, row.ID)
			if c, exists, err := d.LoadContentFromFile(folder, "content.txt"); err == nil && exists {
				content = c
			}
			matchesByUID[uid] = append(matchesByUID[uid], legacySettingMatch{row: row, content: content})
			result.Rows = append(result.Rows, row)
			result.ByUID[uid]++
			result.Matched++
		}
	}

	if result.Matched == 0 || opts.DryRun {
		return result, nil
	}

	if strings.TrimSpace(opts.BackupPath) == "" {
		return nil, errors.New("backup path is required before deleting matched settings")
	}
	if _, err := os.Stat(opts.BackupPath); err == nil {
		return nil, fmt.Errorf("backup file already exists: %s", opts.BackupPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("check backup path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(opts.BackupPath), 0755); err != nil {
		return nil, fmt.Errorf("prepare backup directory: %w", err)
	}
	backup, err := os.OpenFile(opts.BackupPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return nil, fmt.Errorf("create backup file: %w", err)
	}
	writer := bufio.NewWriter(backup)
	for _, uid := range uids {
		for _, m := range matchesByUID[uid] {
			line, err := json.Marshal(legacySettingBackupRecord{LegacySettingCleanupRow: m.row, Content: m.content})
			if err != nil {
				_ = backup.Close()
				return nil, fmt.Errorf("encode backup row: %w", err)
			}
			if _, err := writer.Write(append(line, '\n')); err != nil {
				_ = backup.Close()
				return nil, fmt.Errorf("write backup row: %w", err)
			}
		}
	}
	if err := writer.Flush(); err != nil {
		_ = backup.Close()
		return nil, fmt.Errorf("flush backup: %w", err)
	}
	if err := backup.Close(); err != nil {
		return nil, fmt.Errorf("close backup: %w", err)
	}
	result.BackupFile = opts.BackupPath

	for _, uid := range uids {
		matches := matchesByUID[uid]
		if len(matches) == 0 {
			continue
		}
		ids := make([]int64, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.row.ID)
		}
		db := d.ResolveDB("user_setting_" + strconv.FormatInt(uid, 10))
		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return tx.Table(table).Where("id IN ?", ids).Delete(&model.Setting{}).Error
		}); err != nil {
			return nil, fmt.Errorf("delete settings for uid %d: %w", uid, err)
		}
		result.Deleted += len(ids)
		for _, m := range matches {
			if err := d.RemoveContentFolder(d.GetSettingFolderPath(uid, m.row.ID)); err != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("uid=%d id=%d content cleanup: %v", uid, m.row.ID, err))
			}
		}
	}

	return result, nil
}
