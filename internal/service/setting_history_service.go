// Package service implements the business logic layer
// Package service 实现业务逻辑层
package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/sergi/go-diff/diffmatchpatch"
	"gorm.io/gorm"
)

// SettingHistoryService defines the setting history business service interface
// SettingHistoryService 定义配置历史业务服务接口
type SettingHistoryService interface {
	Get(ctx context.Context, uid, id int64) (*dto.SettingHistoryDTO, error)
	List(ctx context.Context, uid int64, params *dto.SettingHistoryListRequest, pager *pkgapp.Pager) ([]*dto.SettingHistoryNoContentDTO, int64, error)
	Restore(ctx context.Context, uid int64, vaultName string, historyID int64, clientType, clientName, clientVersion string) (*dto.SettingDTO, error)
}

type settingHistoryService struct {
	historyRepo    domain.SettingHistoryRepository
	settingRepo    domain.SettingRepository
	vaultService   VaultService
	syncLogService SyncLogService
	config         *ServiceConfig
}

// NewSettingHistoryService creates SettingHistoryService instance
// NewSettingHistoryService 创建 SettingHistoryService 实例
func NewSettingHistoryService(historyRepo domain.SettingHistoryRepository, settingRepo domain.SettingRepository, vaultSvc VaultService, syncLogSvc SyncLogService, config *ServiceConfig) SettingHistoryService {
	return &settingHistoryService{
		historyRepo:    historyRepo,
		settingRepo:    settingRepo,
		vaultService:   vaultSvc,
		syncLogService: syncLogSvc,
		config:         config,
	}
}

func ensureSettingHistoryContentValid(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "")
}

func (s *settingHistoryService) Get(ctx context.Context, uid, id int64) (*dto.SettingHistoryDTO, error) {
	history, err := s.historyRepo.GetByID(ctx, id, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorHistoryNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	content := ensureSettingHistoryContentValid(history.Content)
	prevContent := ""
	if history.Version > 1 {
		if prev, err := s.historyRepo.GetBySettingIDAndVersion(ctx, history.SettingID, history.Version-1, uid); err == nil && prev != nil {
			prevContent = ensureSettingHistoryContentValid(prev.Content)
		}
	}
	diffs := diffmatchpatch.New().DiffMain(prevContent, content, false)
	return &dto.SettingHistoryDTO{
		ID:            history.ID,
		SettingID:     history.SettingID,
		VaultID:       history.VaultID,
		Path:          history.Path,
		PathHash:      history.PathHash,
		Diffs:         diffs,
		Content:       content,
		ContentHash:   history.ContentHash,
		Size:          history.Size,
		ClientName:    history.ClientName,
		ClientType:    history.ClientType,
		ClientVersion: history.ClientVersion,
		Version:       history.Version,
		CreatedAt:     timex.Time(history.CreatedAt),
	}, nil
}

func (s *settingHistoryService) List(ctx context.Context, uid int64, params *dto.SettingHistoryListRequest, pager *pkgapp.Pager) ([]*dto.SettingHistoryNoContentDTO, int64, error) {
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, 0, err
	}
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)
	setting, err := s.settingRepo.GetByPathHash(ctx, params.PathHash, vaultID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, code.ErrorSettingNotFound
		}
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}
	histories, count, err := s.historyRepo.ListBySettingID(ctx, setting.ID, pager.Page, pager.PageSize, uid)
	if err != nil {
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}
	results := make([]*dto.SettingHistoryNoContentDTO, 0, len(histories))
	for _, h := range histories {
		results = append(results, &dto.SettingHistoryNoContentDTO{
			ID:            h.ID,
			SettingID:     h.SettingID,
			VaultID:       h.VaultID,
			Path:          h.Path,
			PathHash:      h.PathHash,
			Size:          h.Size,
			ClientName:    h.ClientName,
			ClientType:    h.ClientType,
			ClientVersion: h.ClientVersion,
			Version:       h.Version,
			CreatedAt:     timex.Time(h.CreatedAt),
		})
	}
	return results, count, nil
}

func (s *settingHistoryService) Restore(ctx context.Context, uid int64, vaultName string, historyID int64, clientType, clientName, clientVersion string) (*dto.SettingDTO, error) {
	var expectedVaultID int64
	if vaultName != "" {
		var err error
		expectedVaultID, err = s.vaultService.MustGetID(ctx, uid, vaultName)
		if err != nil {
			return nil, err
		}
	}
	history, err := s.historyRepo.GetByID(ctx, historyID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorHistoryNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if expectedVaultID > 0 && history.VaultID != expectedVaultID {
		return nil, code.ErrorHistoryNotFound
	}
	setting, err := s.settingRepo.GetByID(ctx, history.SettingID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorSettingNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if expectedVaultID > 0 && setting.VaultID != expectedVaultID {
		return nil, code.ErrorSettingNotFound
	}
	content := ensureSettingHistoryContentValid(history.Content)
	setting.Content = content
	setting.ContentHash = util.EncodeHash32(content)
	setting.Size = int64(len(content))
	setting.Action = domain.SettingActionModify
	setting.Mtime = timex.Now().UnixMilli()
	setting.UpdatedTimestamp = timex.Now().UnixMilli()
	updated, err := s.settingRepo.Update(ctx, setting, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	recordSettingHistorySnapshot(ctx, s.historyRepo, s.config, uid, updated, updated.Content, updated.ContentHash, updated.Size, clientType, clientName, clientVersion)
	if s.syncLogService != nil {
		s.syncLogService.Log(uid, updated.VaultID, domain.SyncLogTypeSetting, domain.SyncLogActionModify, "content,mtime", updated.Path, updated.PathHash, clientType, clientName, clientVersion, updated.Size)
	}
	return &dto.SettingDTO{
		ID:               updated.ID,
		Action:           string(updated.Action),
		Path:             updated.Path,
		PathHash:         updated.PathHash,
		Content:          updated.Content,
		ContentHash:      updated.ContentHash,
		Ctime:            updated.Ctime,
		Mtime:            updated.Mtime,
		UpdatedTimestamp: updated.UpdatedTimestamp,
		UpdatedAt:        timex.Time(updated.UpdatedAt),
		CreatedAt:        timex.Time(updated.CreatedAt),
	}, nil
}

const defaultSettingHistoryKeepVersions = 8

func isSettingHistoryEnabled(config *ServiceConfig) bool {
	if config != nil {
		if enabled := config.AppConfig().SettingHistoryEnabled; enabled != nil {
			return *enabled
		}
	}
	return true
}

func settingHistoryKeepVersions(config *ServiceConfig) int {
	if config != nil {
		if sv := config.AppConfig().SettingHistoryKeepVersions; sv != nil {
			if *sv == 0 {
				return 0
			}
			if *sv > 0 {
				return *sv
			}
		}
	}
	return defaultSettingHistoryKeepVersions
}

func settingHistoryHashUnchanged(prevHash, content, newHash string) bool {
	if prevHash == "" {
		return false
	}
	if prevHash == newHash {
		return true
	}
	return prevHash == util.EncodeHash32(content) || prevHash == util.EncodeHash32Bytes([]byte(content))
}

func recordSettingHistorySnapshot(ctx context.Context, repo domain.SettingHistoryRepository, config *ServiceConfig, uid int64, setting *domain.Setting, content, contentHash string, size int64, clientType, clientName, clientVersion string) {
	if repo == nil || setting == nil || !isSettingHistoryEnabled(config) {
		return
	}
	var latest int64
	if rows, _, err := repo.ListBySettingID(ctx, setting.ID, 1, 1, uid); err == nil && len(rows) > 0 && rows[0] != nil {
		latest = rows[0].Version
		// Skip duplicate snapshots when content hash is unchanged (treating UTF-8 and UTF-16 hashes of identical text as equal).
		// 内容哈希未变化时跳过重复快照（等价看待同一文本的 UTF-8 与 UTF-16 哈希）。
		if settingHistoryHashUnchanged(rows[0].ContentHash, content, contentHash) {
			return
		}
	} else {
		latest, err = repo.GetLatestVersion(ctx, setting.ID, uid)
		if err != nil {
			latest = 0
		}
	}
	now := time.Now()
	history := &domain.SettingHistory{
		SettingID:     setting.ID,
		VaultID:       setting.VaultID,
		Path:          setting.Path,
		PathHash:      setting.PathHash,
		Content:       content,
		ContentHash:   contentHash,
		Size:          size,
		ClientName:    clientName,
		ClientType:    clientType,
		ClientVersion: clientVersion,
		Version:       latest + 1,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if _, err := repo.Create(ctx, history, uid); err != nil {
		return
	}
	keep := settingHistoryKeepVersions(config)
	if keep <= 0 {
		return
	}
	_ = repo.DeleteExcessBySettingID(ctx, setting.ID, keep, uid)
}

var _ SettingHistoryService = (*settingHistoryService)(nil)
