// Package domain 定义领域模型和接口
package domain

import (
	"context"
	"time"
)

// SettingHistory 配置历史领域模型
type SettingHistory struct {
	ID            int64
	SettingID     int64
	VaultID       int64
	Path          string
	PathHash      string
	Content       string
	ContentHash   string
	Size          int64
	ClientName    string
	ClientType    string
	ClientVersion string
	Version       int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// SettingHistoryRepository 配置历史仓储接口
type SettingHistoryRepository interface {
	// GetByID 根据ID获取历史记录（包含内容）
	GetByID(ctx context.Context, id, uid int64) (*SettingHistory, error)

	// GetBySettingIDAndVersion 根据配置ID和版本号获取历史记录（包含内容）
	GetBySettingIDAndVersion(ctx context.Context, settingID, version, uid int64) (*SettingHistory, error)

	// Create 创建历史记录
	Create(ctx context.Context, history *SettingHistory, uid int64) (*SettingHistory, error)

	// ListBySettingID 根据配置ID获取历史记录列表（不加载正文）
	ListBySettingID(ctx context.Context, settingID int64, page, pageSize int, uid int64) ([]*SettingHistory, int64, error)

	// GetLatestVersion 获取配置的最新历史版本号
	GetLatestVersion(ctx context.Context, settingID, uid int64) (int64, error)

	// MigrateSetting 配置重命名时迁移历史记录
	MigrateSetting(ctx context.Context, oldSettingID, newSettingID int64, newPath, newPathHash string, uid int64) error

	// DeleteExcessBySettingID 仅保留某配置最新的 keepVersions 个历史版本
	DeleteExcessBySettingID(ctx context.Context, settingID int64, keepVersions int, uid int64) error

	// DeleteByVaultID 删除仓库下的所有配置历史
	DeleteByVaultID(ctx context.Context, vaultID, uid int64) error
}
