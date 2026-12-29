package service

import (
	"context"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubSettingHistoryRepo struct {
	items           []*domain.SettingHistory
	deletedKeepArgs []int
}

func (r *stubSettingHistoryRepo) GetByID(_ context.Context, id, _ int64) (*domain.SettingHistory, error) {
	for _, item := range r.items {
		if item.ID == id {
			return item, nil
		}
	}
	return nil, nil
}

func (r *stubSettingHistoryRepo) GetBySettingIDAndVersion(_ context.Context, settingID, version, _ int64) (*domain.SettingHistory, error) {
	for _, item := range r.items {
		if item.SettingID == settingID && item.Version == version {
			return item, nil
		}
	}
	return nil, nil
}

func (r *stubSettingHistoryRepo) Create(_ context.Context, history *domain.SettingHistory, _ int64) (*domain.SettingHistory, error) {
	copied := *history
	copied.ID = int64(len(r.items) + 1)
	r.items = append(r.items, &copied)
	return &copied, nil
}

func (r *stubSettingHistoryRepo) ListBySettingID(_ context.Context, settingID int64, page, pageSize int, _ int64) ([]*domain.SettingHistory, int64, error) {
	matched := make([]*domain.SettingHistory, 0)
	for i := len(r.items) - 1; i >= 0; i-- {
		if r.items[i].SettingID == settingID {
			matched = append(matched, r.items[i])
		}
	}
	total := int64(len(matched))
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 10
	}
	start := (page - 1) * pageSize
	if start >= len(matched) {
		return []*domain.SettingHistory{}, total, nil
	}
	end := start + pageSize
	if end > len(matched) {
		end = len(matched)
	}
	return matched[start:end], total, nil
}

func (r *stubSettingHistoryRepo) GetLatestVersion(_ context.Context, settingID, _ int64) (int64, error) {
	var latest int64
	for _, item := range r.items {
		if item.SettingID == settingID && item.Version > latest {
			latest = item.Version
		}
	}
	return latest, nil
}

func (r *stubSettingHistoryRepo) MigrateSetting(_ context.Context, _, _ int64, _, _ string, _ int64) error {
	return nil
}

func (r *stubSettingHistoryRepo) DeleteExcessBySettingID(_ context.Context, settingID int64, keepVersions int, _ int64) error {
	r.deletedKeepArgs = append(r.deletedKeepArgs, keepVersions)
	if keepVersions < 0 {
		return nil
	}
	var matching []*domain.SettingHistory
	var others []*domain.SettingHistory
	for _, item := range r.items {
		if item.SettingID == settingID {
			matching = append(matching, item)
		} else {
			others = append(others, item)
		}
	}
	if len(matching) > keepVersions {
		matching = matching[len(matching)-keepVersions:]
	}
	r.items = append(others, matching...)
	return nil
}

func (r *stubSettingHistoryRepo) DeleteByVaultID(_ context.Context, _, _ int64) error {
	return nil
}

func TestRecordSettingHistorySnapshot_IndependentEnabledAndKeepLimit(t *testing.T) {
	ctx := context.Background()
	setting := &domain.Setting{
		ID:       42,
		VaultID:  7,
		Path:     ".obsidian/app.json",
		PathHash: util.EncodeHash32(".obsidian/app.json"),
	}

	t.Run("defaults to enabled and keeps 8 versions independently of note history limit", func(t *testing.T) {
		repo := &stubSettingHistoryRepo{}
		noteUnlimited := 0
		cfg := &ServiceConfig{App: AppServiceConfig{
			HistoryKeepVersions: &noteUnlimited,
		}}

		for i := 1; i <= 10; i++ {
			content := `{"step":` + string(rune('0'+i)) + `}`
			recordSettingHistorySnapshot(ctx, repo, cfg, 1, setting, content, util.EncodeHash32(content), int64(len(content)), "Obsidian", "Mac", "1.0")
		}

		require.Len(t, repo.items, 8)
		assert.Equal(t, int64(3), repo.items[0].Version)
		assert.Equal(t, int64(10), repo.items[len(repo.items)-1].Version)
		assert.Equal(t, []int{8, 8, 8, 8, 8, 8, 8, 8, 8, 8}, repo.deletedKeepArgs)
	})

	t.Run("respects explicit disable toggle", func(t *testing.T) {
		repo := &stubSettingHistoryRepo{}
		disabled := false
		cfg := &ServiceConfig{App: AppServiceConfig{
			SettingHistoryEnabled: &disabled,
		}}

		recordSettingHistorySnapshot(ctx, repo, cfg, 1, setting, `{"a":1}`, util.EncodeHash32(`{"a":1}`), 7, "Obsidian", "Mac", "1.0")
		assert.Empty(t, repo.items)
		assert.Empty(t, repo.deletedKeepArgs)
	})

	t.Run("explicit zero keeps unlimited setting versions", func(t *testing.T) {
		repo := &stubSettingHistoryRepo{}
		unlimited := 0
		cfg := &ServiceConfig{App: AppServiceConfig{
			SettingHistoryKeepVersions: &unlimited,
		}}

		for i := 1; i <= 10; i++ {
			content := `{"v":` + string(rune('a'+i)) + `}`
			recordSettingHistorySnapshot(ctx, repo, cfg, 1, setting, content, util.EncodeHash32(content), int64(len(content)), "Obsidian", "Mac", "1.0")
		}
		require.Len(t, repo.items, 10)
		assert.Empty(t, repo.deletedKeepArgs)
	})

	t.Run("deduplicates identical non-ASCII content across UTF-8 and UTF-16 hashes", func(t *testing.T) {
		repo := &stubSettingHistoryRepo{}
		keep := 8
		cfg := &ServiceConfig{App: AppServiceConfig{
			SettingHistoryKeepVersions: &keep,
		}}

		content := `{"theme":"中文主题"}`
		utf8Hash := util.EncodeHash32Bytes([]byte(content))
		utf16Hash := util.EncodeHash32(content)
		require.NotEqual(t, utf8Hash, utf16Hash)

		recordSettingHistorySnapshot(ctx, repo, cfg, 1, setting, content, utf8Hash, int64(len(content)), "Obsidian", "Mac", "1.0")
		recordSettingHistorySnapshot(ctx, repo, cfg, 1, setting, content, utf16Hash, int64(len(content)), "Obsidian", "Mac", "1.0")
		require.Len(t, repo.items, 1)
		assert.Equal(t, int64(1), repo.items[0].Version)
	})
}
