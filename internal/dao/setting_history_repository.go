// Package dao implements the data access layer
// Package dao 实现数据访问层
package dao

import (
	"context"
	"os"
	"strconv"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// settingHistoryRepository implements domain.SettingHistoryRepository
// settingHistoryRepository 实现 domain.SettingHistoryRepository 接口
type settingHistoryRepository struct {
	dao             *Dao
	customPrefixKey string
}

// NewSettingHistoryRepository creates SettingHistoryRepository instance
// NewSettingHistoryRepository 创建 SettingHistoryRepository 实例
func NewSettingHistoryRepository(dao *Dao) domain.SettingHistoryRepository {
	return &settingHistoryRepository{dao: dao, customPrefixKey: "user_setting_"}
}

func (r *settingHistoryRepository) GetKey(uid int64) string {
	return r.customPrefixKey + strconv.FormatInt(uid, 10)
}

func init() {
	RegisterModel(ModelConfig{
		Name: "SettingHistory",
		RepoFactory: func(d *Dao) daoDBCustomKey {
			return NewSettingHistoryRepository(d).(daoDBCustomKey)
		},
	})
}

func (r *settingHistoryRepository) db(uid int64) *gorm.DB {
	key := r.GetKey(uid)
	r.dao.QueryWithOnceInit(func(g *gorm.DB) {
		model.AutoMigrate(g, "SettingHistory")
	}, key+"#settingHistory", key)
	return r.dao.ResolveDB(key)
}

func (r *settingHistoryRepository) toDomain(m *model.SettingHistory, uid int64, loadContent bool) (*domain.SettingHistory, error) {
	if m == nil {
		return nil, nil
	}
	h := &domain.SettingHistory{
		ID:            m.ID,
		SettingID:     m.SettingID,
		VaultID:       m.VaultID,
		Path:          m.Path,
		PathHash:      m.PathHash,
		Content:       m.Content,
		ContentHash:   m.ContentHash,
		Size:          m.Size,
		ClientName:    m.ClientName,
		ClientType:    m.ClientType,
		ClientVersion: m.ClientVersion,
		Version:       m.Version,
		CreatedAt:     time.Time(m.CreatedAt),
		UpdatedAt:     time.Time(m.UpdatedAt),
	}
	if !loadContent {
		return h, nil
	}
	folder := r.dao.GetSettingHistoryFolderPath(uid, m.ID)
	content, exists, err := r.dao.LoadContentFromFile(folder, "content.txt")
	if err != nil {
		return nil, err
	}
	if exists {
		h.Content = content
	} else if h.Content != "" {
		if err := r.dao.SaveContentToFile(folder, "content.txt", h.Content); err != nil {
			r.dao.Logger().Warn("lazy migration: SaveContentToFile failed for setting history content",
				zap.Int64(logger.FieldUID, uid),
				zap.Int64("historyId", h.ID),
				zap.String(logger.FieldMethod, "settingHistoryRepository.toDomain"),
				zap.Error(err),
			)
		}
	} else {
		return nil, os.ErrNotExist
	}
	return h, nil
}

func (r *settingHistoryRepository) GetByID(ctx context.Context, id, uid int64) (*domain.SettingHistory, error) {
	db := r.db(uid)
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	var m model.SettingHistory
	if err := db.WithContext(ctx).Where("id = ?", id).First(&m).Error; err != nil {
		return nil, err
	}
	return r.toDomain(&m, uid, true)
}

func (r *settingHistoryRepository) GetBySettingIDAndVersion(ctx context.Context, settingID, version, uid int64) (*domain.SettingHistory, error) {
	db := r.db(uid)
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	var m model.SettingHistory
	if err := db.WithContext(ctx).Where("setting_id = ? AND version = ?", settingID, version).First(&m).Error; err != nil {
		return nil, err
	}
	return r.toDomain(&m, uid, true)
}

func (r *settingHistoryRepository) Create(ctx context.Context, history *domain.SettingHistory, uid int64) (*domain.SettingHistory, error) {
	var result *domain.SettingHistory
	err := r.dao.ExecuteWriteWithRetry(ctx, uid, r, func(db *gorm.DB) error {
		m := &model.SettingHistory{
			SettingID:     history.SettingID,
			VaultID:       history.VaultID,
			Path:          history.Path,
			PathHash:      history.PathHash,
			ContentHash:   history.ContentHash,
			Size:          history.Size,
			ClientName:    history.ClientName,
			ClientType:    history.ClientType,
			ClientVersion: history.ClientVersion,
			Version:       history.Version,
			CreatedAt:     timex.Time(history.CreatedAt),
			UpdatedAt:     timex.Time(history.UpdatedAt),
		}
		content := history.Content
		m.Content = "" // Do not store content in database // 不在数据库存储内容

		if err := db.WithContext(ctx).Create(m).Error; err != nil {
			return err
		}
		folder := r.dao.GetSettingHistoryFolderPath(uid, m.ID)
		if err := r.dao.SaveContentToFile(folder, "content.txt", content); err != nil {
			if delErr := db.WithContext(ctx).Where("id = ?", m.ID).Delete(&model.SettingHistory{}).Error; delErr != nil {
				r.dao.Logger().Error("failed to roll back orphaned setting history row",
					zap.Int64(logger.FieldUID, uid),
					zap.Int64("historyId", m.ID),
					zap.Error(delErr),
				)
			}
			_ = r.dao.RemoveContentFolder(folder)
			return err
		}
		res, err := r.toDomain(m, uid, false)
		if err != nil {
			return err
		}
		res.Content = content
		result = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (r *settingHistoryRepository) ListBySettingID(ctx context.Context, settingID int64, page, pageSize int, uid int64) ([]*domain.SettingHistory, int64, error) {
	db := r.db(uid)
	if db == nil {
		return nil, 0, gorm.ErrInvalidDB
	}
	q := db.WithContext(ctx).Model(&model.SettingHistory{}).Where("setting_id = ?", settingID)
	var count int64
	if err := q.Count(&count).Error; err != nil {
		return nil, 0, err
	}
	var modelList []model.SettingHistory
	if err := q.Order("version DESC, id DESC").
		Limit(pageSize).
		Offset(app.GetPageOffset(page, pageSize)).
		Find(&modelList).Error; err != nil {
		return nil, 0, err
	}
	results := make([]*domain.SettingHistory, 0, len(modelList))
	for i := range modelList {
		h, err := r.toDomain(&modelList[i], uid, false)
		if err != nil {
			return nil, 0, err
		}
		results = append(results, h)
	}
	return results, count, nil
}

func (r *settingHistoryRepository) GetLatestVersion(ctx context.Context, settingID, uid int64) (int64, error) {
	db := r.db(uid)
	if db == nil {
		return 0, gorm.ErrInvalidDB
	}
	var m model.SettingHistory
	err := db.WithContext(ctx).Where("setting_id = ?", settingID).Order("version DESC, id DESC").First(&m).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return 0, nil
		}
		return 0, err
	}
	return m.Version, nil
}

func (r *settingHistoryRepository) MigrateSetting(ctx context.Context, oldSettingID, newSettingID int64, newPath, newPathHash string, uid int64) error {
	return r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		var rows []model.SettingHistory
		if err := db.WithContext(ctx).Where("setting_id = ?", oldSettingID).Order("version ASC, id ASC").Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		var maxVersion int64
		var latest model.SettingHistory
		if err := db.WithContext(ctx).Where("setting_id = ?", newSettingID).Order("version DESC, id DESC").First(&latest).Error; err == nil {
			maxVersion = latest.Version
		}
		for i := range rows {
			if err := db.WithContext(ctx).Model(&model.SettingHistory{}).Where("id = ?", rows[i].ID).Updates(map[string]any{
				"setting_id": newSettingID,
				"path":       newPath,
				"path_hash":  newPathHash,
				"version":    maxVersion + int64(i+1),
			}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *settingHistoryRepository) DeleteExcessBySettingID(ctx context.Context, settingID int64, keepVersions int, uid int64) error {
	if keepVersions < 0 {
		return nil
	}
	return r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		var rows []model.SettingHistory
		if err := db.WithContext(ctx).Select("id").Where("setting_id = ?", settingID).Order("version DESC, id DESC").Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) <= keepVersions {
			return nil
		}
		excess := rows[keepVersions:]
		ids := make([]int64, 0, len(excess))
		for _, row := range excess {
			ids = append(ids, row.ID)
		}
		const batchSize = 500
		for i := 0; i < len(ids); i += batchSize {
			end := i + batchSize
			if end > len(ids) {
				end = len(ids)
			}
			if err := db.WithContext(ctx).Where("id IN ?", ids[i:end]).Delete(&model.SettingHistory{}).Error; err != nil {
				return err
			}
		}
		for _, id := range ids {
			folder := r.dao.GetSettingHistoryFolderPath(uid, id)
			if err := r.dao.RemoveContentFolder(folder); err != nil {
				r.dao.Logger().Warn("failed to delete setting history folder",
					zap.Int64(logger.FieldUID, uid),
					zap.Int64("historyId", id),
					zap.String("folder", folder),
					zap.Error(err),
				)
			}
		}
		return nil
	})
}

func (r *settingHistoryRepository) DeleteByVaultID(ctx context.Context, vaultID, uid int64) error {
	return r.dao.ExecuteWrite(ctx, uid, r, func(db *gorm.DB) error {
		var rows []model.SettingHistory
		if err := db.WithContext(ctx).Select("id").Where("vault_id = ?", vaultID).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		if err := db.WithContext(ctx).Where("vault_id = ?", vaultID).Delete(&model.SettingHistory{}).Error; err != nil {
			return err
		}
		for _, id := range ids {
			folder := r.dao.GetSettingHistoryFolderPath(uid, id)
			_ = r.dao.RemoveContentFolder(folder)
		}
		return nil
	})
}

var _ domain.SettingHistoryRepository = (*settingHistoryRepository)(nil)
