package dao

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestCleanupLegacySettings_BackupDryRunAndIdempotency(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	vault, err := NewVaultRepository(d).Create(ctx, &domain.Vault{Name: "AstroScope"}, 1)
	require.NoError(t, err)
	settingRepo := NewSettingRepository(d)

	makeSetting := func(path, content string, action domain.SettingAction) *domain.Setting {
		created, err := settingRepo.Create(ctx, &domain.Setting{
			VaultID:     vault.ID,
			Action:      action,
			Path:        path,
			PathHash:    util.EncodeHash32(path),
			Content:     content,
			ContentHash: util.EncodeHash32(content),
			Size:        int64(len(content)),
			Mtime:       100,
			Ctime:       100,
		}, 1)
		require.NoError(t, err)
		return created
	}
	iconize := makeSetting(".obsidian/plugins/obsidian-icon-folder/.iconize/data.json", `{"icon":"a"}`, domain.SettingActionCreate)
	bpm := makeSetting(".obsidian/plugins/better-plugins-manager/.bpm/state.json", `{"bpm":1}`, domain.SettingActionModify)
	keep := makeSetting(".obsidian/app.json", `{"app":1}`, domain.SettingActionCreate)
	tombstone := makeSetting(".obsidian/plugins/obsidian-icon-folder/.iconize/deleted.json", `{"icon":"gone"}`, domain.SettingActionDelete)

	patterns := []string{`\.iconize(?:/|$)`, `\.bpm(?:/|$)`}

	_, err = d.CleanupLegacySettings(ctx, LegacySettingCleanupOptions{UIDs: []int64{1}, DryRun: true})
	require.ErrorContains(t, err, "pattern")

	dry, err := d.CleanupLegacySettings(ctx, LegacySettingCleanupOptions{UIDs: []int64{1}, Patterns: patterns, DryRun: true})
	require.NoError(t, err)
	require.True(t, dry.DryRun)
	require.Equal(t, 2, dry.Matched)
	require.Equal(t, 0, dry.Deleted)
	require.Empty(t, dry.BackupFile)
	_, err = settingRepo.GetByPathHash(ctx, iconize.PathHash, vault.ID, 1)
	require.NoError(t, err)

	backupPath := filepath.Join(t.TempDir(), "legacy-backup.jsonl")
	res, err := d.CleanupLegacySettings(ctx, LegacySettingCleanupOptions{
		UIDs:       []int64{1},
		Patterns:   patterns,
		Vault:      "AstroScope",
		BackupPath: backupPath,
	})
	require.NoError(t, err)
	require.Equal(t, 2, res.Matched)
	require.Equal(t, 2, res.Deleted)
	require.Equal(t, backupPath, res.BackupFile)
	require.Equal(t, 2, res.ByUID[1])

	info, err := os.Stat(backupPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	f, err := os.Open(backupPath)
	require.NoError(t, err)
	defer f.Close()
	scanner := bufio.NewScanner(f)
	var records []map[string]any
	for scanner.Scan() {
		var rec map[string]any
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &rec))
		records = append(records, rec)
	}
	require.NoError(t, scanner.Err())
	require.Len(t, records, 2)
	contents := map[string]string{}
	for _, rec := range records {
		contents[rec["path"].(string)], _ = rec["content"].(string)
	}
	require.Equal(t, `{"icon":"a"}`, contents[iconize.Path])
	require.Equal(t, `{"bpm":1}`, contents[bpm.Path])

	for _, removed := range []*domain.Setting{iconize, bpm} {
		_, err = settingRepo.GetByPathHash(ctx, removed.PathHash, vault.ID, 1)
		require.Error(t, err)
		_, err = os.Stat(d.GetSettingFolderPath(1, removed.ID))
		require.True(t, os.IsNotExist(err))
	}
	_, err = settingRepo.GetByPathHash(ctx, keep.PathHash, vault.ID, 1)
	require.NoError(t, err)
	// Tombstones are retained unless explicitly requested.
	_, err = settingRepo.GetByPathHash(ctx, tombstone.PathHash, vault.ID, 1)
	require.NoError(t, err)

	again, err := d.CleanupLegacySettings(ctx, LegacySettingCleanupOptions{UIDs: []int64{1}, Patterns: patterns})
	require.NoError(t, err)
	require.Equal(t, 0, again.Matched)
	require.Equal(t, 0, again.Deleted)

	// Do not overwrite an existing backup file when more matches are present.
	extra := makeSetting(".obsidian/plugins/obsidian-icon-folder/.iconize/extra.json", `{"extra":1}`, domain.SettingActionCreate)
	_, err = d.CleanupLegacySettings(ctx, LegacySettingCleanupOptions{
		UIDs:       []int64{1},
		Patterns:   patterns,
		BackupPath: backupPath,
	})
	require.ErrorContains(t, err, "already exists")
	_, err = settingRepo.GetByPathHash(ctx, extra.PathHash, vault.ID, 1)
	require.NoError(t, err)

	// Include tombstones only on request.
	includeDeleted, err := d.CleanupLegacySettings(ctx, LegacySettingCleanupOptions{
		UIDs:           []int64{1},
		Patterns:       patterns,
		IncludeDeleted: true,
		DryRun:         true,
	})
	require.NoError(t, err)
	require.Equal(t, 2, includeDeleted.Matched)
}
