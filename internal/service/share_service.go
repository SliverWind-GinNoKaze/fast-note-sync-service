// Package service implements the business logic layer
// Package service 实现业务逻辑层
package service

import (
	"context"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/shortlink"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

// attachmentRegex regular expression for attachment links
// attachmentRegex 附件链接正则表达式
var (
	attachmentRegex = regexp.MustCompile(`!\[\[(.*?)\]\]`)
	// excalidrawEmbeddedFileRegex matches Obsidian Excalidraw's
	// "## Embedded Files" entries (`12345678: [[assets/photo.png]]`). They use
	// a plain wiki link (no leading `!`), so attachmentRegex misses them and
	// shared drawings would lose their images.
	// excalidrawEmbeddedFileRegex 匹配 Obsidian Excalidraw 的
	// "## Embedded Files" 条目（`12345678: [[assets/photo.png]]`）。这类链接
	// 没有 `!` 前缀，attachmentRegex 无法命中，导致分享绘图时图片丢失。
	excalidrawEmbeddedFileRegex = regexp.MustCompile(`(?m)^[A-Za-z0-9_-]{8}:\s*\[\[([^\]]+)\]\]`)
	// markdownImageRegex regular expression for markdown images
	// markdownImageRegex markdown 图片正则表达式
	markdownImageRegex = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]+)\)`)
	// htmlImageRegex regular expression for html images
	// htmlImageRegex html 图片正则表达式
	htmlImageRegex = regexp.MustCompile(`(?i)<img\b([^>]*?)\bsrc\s*=\s*(['"])(.*?)['"]([^>]*)>`)
	// htmlVideoRegex regular expression for html video tags whose src is on
	// the tag itself (the alternative form using nested <source> children is
	// captured separately by htmlSourceRegex below).
	// htmlVideoRegex 匹配 src 写在标签自身上的 HTML <video>（嵌套 <source>
	// 形式由下方 htmlSourceRegex 单独捕获）。
	htmlVideoRegex = regexp.MustCompile(`(?i)<video\b([^>]*?)\bsrc\s*=\s*(['"])(.*?)['"]([^>]*)>`)
	// htmlAudioRegex regular expression for html audio tags whose src is on
	// the tag itself.
	// htmlAudioRegex 匹配 src 写在标签自身上的 HTML <audio>。
	htmlAudioRegex = regexp.MustCompile(`(?i)<audio\b([^>]*?)\bsrc\s*=\s*(['"])(.*?)['"]([^>]*)>`)
	// htmlSourceRegex regular expression for the <source> tag, typically
	// nested inside <video>/<audio>; commonly written self-closing.
	// htmlSourceRegex 匹配 <source> 标签，通常嵌套在 <video>/<audio> 内，且
	// 多以自闭合形式书写。
	htmlSourceRegex = regexp.MustCompile(`(?i)<source\b([^>]*?)\bsrc\s*=\s*(['"])(.*?)['"]([^>]*)>`)
)

// htmlMediaRegexes lists the HTML media tags whose `src` attribute should be
// extracted as a shared-note file reference and rewritten to a share API URL
// during the share render pipeline.
//
// htmlMediaRegexes 列出在分享渲染流程中需要将 src 属性当作分享笔记文件引用
// 提取并改写为分享 API URL 的 HTML 媒体标签。
var htmlMediaRegexes = []*regexp.Regexp{
	htmlVideoRegex,
	htmlAudioRegex,
	htmlSourceRegex,
}

// ShareService defines the share business service interface
// ShareService 定义分享业务服务接口
type ShareService interface {
	// ShareGenerate generates and stores share token
	// ShareGenerate 生成并存储分享 Token
	ShareGenerate(ctx context.Context, uid int64, vaultName string, path string, pathHash string, password string, expireAt int64) (*dto.ShareCreateResponse, error)

	// VerifyShare verifies share token and its status
	// VerifyShare 验证分享 Token 及其状态
	VerifyShare(ctx context.Context, token string, rid string, rtp string, password string) (*pkgapp.ShareEntity, error)

	// GetSharedNote retrieves shared note details
	// GetSharedNote 获取分享的单条笔记详情
	GetSharedNote(ctx context.Context, shareToken string, noteID int64, password string) (*dto.NoteDTO, error)

	// GetSharedFile retrieves shared file content
	// GetSharedFile 获取分享的文件内容
	GetSharedFile(ctx context.Context, shareToken string, fileID int64, password string) (content []byte, contentType string, mtime int64, etag string, fileName string, err error)

	// GetSharedFileInfo retrieves shared file metadata and path for zero-copy download
	// GetSharedFileInfo 获取分享文件的元数据和路径，用于零拷贝下载
	GetSharedFileInfo(ctx context.Context, shareToken string, fileID int64, password string) (savePath string, contentType string, mtime int64, etag string, fileName string, err error)

	// RecordView aggregates access statistics in memory
	// RecordView 在内存中聚合访问统计
	RecordView(uid int64, id int64)

	// StopShare revokes a share
	// StopShare 撤销分享
	StopShare(ctx context.Context, uid int64, id int64) error

	// UpdateSharePassword updates password for a share based on resource info
	// UpdateSharePassword 根据资源信息更新分享密码
	UpdateSharePassword(ctx context.Context, uid int64, vaultName string, path string, pathHash string, password string, expireAt int64) error

	// CreateShortLink generates a short link for a share
	// CreateShortLink 为分享生成短链
	CreateShortLink(ctx context.Context, uid int64, vaultName string, path string, pathHash string, baseURL string, longURL string, isForce bool) (string, error)

	// ListShares lists all shares of a user with sorting and pagination
	// ListShares 列出用户的所有分享（支持排序和分页）
	ListShares(ctx context.Context, uid int64, sortBy string, sortOrder string, pager *pkgapp.Pager) ([]*dto.ShareListItem, int, error)

	// GetShareByPath retrieves share info by path
	// GetShareByPath 根据路径获取分享信息
	GetShareByPath(ctx context.Context, uid int64, vaultName string, pathHash string) (*domain.UserShare, error)

	// StopShareByPath revokes a share by path
	// StopShareByPath 根据路径撤销分享
	StopShareByPath(ctx context.Context, uid int64, vaultName string, pathHash string) error

	// GetActiveNotePathsByVault returns active shared note paths for a vault
	// GetActiveNotePathsByVault 返回指定 vault 下所有有效分享的笔记路径列表
	GetActiveNotePathsByVault(ctx context.Context, uid int64, vaultName string) ([]string, error)

	// Shutdown shuts down the service and flushes remaining data
	// Shutdown 关闭服务并同步最后的数据
	Shutdown(ctx context.Context) error
}

// aggStats aggregated statistics
// aggStats 聚合统计
type aggStats struct {
	uid          int64     // User ID // 用户 ID
	viewCount    int64     // View count // 访问计数
	lastViewedAt time.Time // Last viewed at // 最后访问时间
}

// shareService implementation of ShareService interface
// shareService 实现 ShareService 接口
type shareService struct {
	repo         domain.UserShareRepository // Share repository // 分享仓库
	tokenManager pkgapp.TokenManager        // Token manager // Token 管理器
	noteRepo     domain.NoteRepository      // Note repository // 笔记仓库
	fileRepo     domain.FileRepository      // File repository // 文件仓库
	vaultRepo    domain.VaultRepository     // Vault repository // 仓库仓库
	logger       *zap.Logger                // Logger // 日志器
	config       *ServiceConfig             // Service configuration // 服务配置

	// Statistics buffer
	// 统计缓冲区
	bufferMu    sync.Mutex          // Buffer mutex // 缓冲区互斥锁
	statsBuffer map[int64]*aggStats // Stats buffer // 统计缓冲区
	ticker      *time.Ticker        // Sync ticker // 同步定时器
	stopCh      chan struct{}       // Stop channel // 停止信号
	doneCh      chan struct{}       // Done channel // 完成信号
}

// NewShareService creates ShareService instance
// NewShareService 创建 ShareService 实例
func NewShareService(repo domain.UserShareRepository, tokenManager pkgapp.TokenManager, noteRepo domain.NoteRepository, fileRepo domain.FileRepository, vaultRepo domain.VaultRepository, logger *zap.Logger, config *ServiceConfig) ShareService {
	s := &shareService{
		repo:         repo,
		tokenManager: tokenManager,
		noteRepo:     noteRepo,
		fileRepo:     fileRepo,
		vaultRepo:    vaultRepo,
		logger:       logger,
		config:       config,
		statsBuffer:  make(map[int64]*aggStats),
		ticker:       time.NewTicker(5 * time.Minute),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
	}

	go s.startFlushLoop()

	return s
}

// ContextKeyVerifiedShare is the context key for a pre-verified *domain.UserShare (or *pkgapp.ShareEntity).
// ContextKeyShareEntity matches the gin.Context key "share_entity" set by ShareAuthToken middleware.
// When present and authorized for the requested resource, GetSharedNote / GetSharedFile / GetSharedFileInfo
// skip redundant VerifyShare calls (avoiding double 100ms sleep, bcrypt, DB read, and double RecordView).
const (
	ContextKeyVerifiedShare = "verified_share"
	ContextKeyShareEntity   = "share_entity"
)

// WithVerifiedShare attaches a pre-verified *domain.UserShare to ctx.
// WithVerifiedShare 将中间件已验证的 *domain.UserShare 注入到 ctx 中。
func WithVerifiedShare(ctx context.Context, share *domain.UserShare) context.Context {
	//nolint:staticcheck // string key intentionally shared across middleware and service layer
	return context.WithValue(ctx, ContextKeyVerifiedShare, share)
}

// WithVerifiedShareEntity attaches a pre-verified *pkgapp.ShareEntity to ctx.
// WithVerifiedShareEntity 将中间件已验证的 *pkgapp.ShareEntity 注入到 ctx 中。
func WithVerifiedShareEntity(ctx context.Context, entity *pkgapp.ShareEntity) context.Context {
	//nolint:staticcheck // string key intentionally shared with gin.Context "share_entity"
	return context.WithValue(ctx, ContextKeyShareEntity, entity)
}

func isShareResourceAuthorized(resources map[string][]string, rtp string, rid string) bool {
	if resources == nil {
		return false
	}
	ids, ok := resources[rtp]
	if !ok {
		return false
	}
	for _, id := range ids {
		if id == rid {
			return true
		}
	}
	return false
}

// verifiedShareEntityFromContext extracts a pre-verified share entity from ctx if present,
// still active/unexpired, and authorized for (rtp, rid).
func verifiedShareEntityFromContext(ctx context.Context, rid string, rtp string) (*pkgapp.ShareEntity, bool) {
	if ctx == nil {
		return nil, false
	}

	if raw := ctx.Value(ContextKeyVerifiedShare); raw != nil {
		switch v := raw.(type) {
		case *domain.UserShare:
			if v != nil && v.Status == domain.UserShareStatusActive &&
				(v.ExpiresAt.IsZero() || !time.Now().After(v.ExpiresAt)) &&
				isShareResourceAuthorized(v.Resources, rtp, rid) {
				return &pkgapp.ShareEntity{
					SID:       v.ID,
					UID:       v.UID,
					Resources: v.Resources,
					ExpiresAt: v.ExpiresAt,
				}, true
			}
		case *pkgapp.ShareEntity:
			if v != nil && (v.ExpiresAt.IsZero() || !time.Now().After(v.ExpiresAt)) &&
				isShareResourceAuthorized(v.Resources, rtp, rid) {
				return v, true
			}
		}
	}

	if raw := ctx.Value(ContextKeyShareEntity); raw != nil {
		if entity, ok := raw.(*pkgapp.ShareEntity); ok && entity != nil {
			if (entity.ExpiresAt.IsZero() || !time.Now().After(entity.ExpiresAt)) &&
				isShareResourceAuthorized(entity.Resources, rtp, rid) {
				return entity, true
			}
		}
	}

	return nil, false
}

// generateShareToken issues a share token whose encoded expiry matches expiresAt (0 for permanent shares, Issue #434).
func (s *shareService) generateShareToken(shareID int64, uid int64, resources map[string][]string, expiresAt time.Time) (string, error) {
	if tm, ok := s.tokenManager.(pkgapp.TokenManagerWithExpiry); ok {
		return tm.ShareGenerateWithExpiry(shareID, uid, resources, expiresAt)
	}
	return s.tokenManager.ShareGenerate(shareID, uid, resources)
}

// ShareGenerate generates and stores share token
// ShareGenerate 生成并存储分享 Token
func (s *shareService) ShareGenerate(ctx context.Context, uid int64, vaultName string, path string, pathHash string, password string, expireAt int64) (*dto.ShareCreateResponse, error) {
	if err := checkVaultAccess(ctx, vaultName); err != nil {
		return nil, err
	}

	// 1. Get VaultID
	// 1. 获取 VaultID
	vault, err := s.vaultRepo.GetByName(ctx, vaultName, uid)
	if err != nil {
		return nil, err
	}
	vaultID := vault.ID

	var resolvedResources = make(map[string][]string)
	var mainID int64
	var mainType string

	// 2. Determine type based on suffix
	// 2. 根据后缀判定类型
	isNote := strings.HasSuffix(strings.ToLower(path), ".md")

	if isNote {
		// Try looking up as Note
		// 尝试作为 Note 查找
		note, err := s.noteRepo.GetByPathHash(ctx, pathHash, vaultID, uid)
		if err == nil && note != nil && note.Action != domain.NoteActionDelete {
			mainID = note.ID
			mainType = "note"
			noteIDStr := strconv.FormatInt(note.ID, 10)
			resolvedResources["note"] = []string{noteIDStr}
			fileRefs, err := s.resolveSharedNoteFiles(ctx, uid, note.VaultID, note.Path, note.Content)
			if err != nil {
				s.logger.Warn("ShareGenerate resolveSharedNoteFiles failed", zap.Error(err), zap.String("notePath", note.Path))
			} else {
				for _, file := range fileRefs {
					fileIDStr := strconv.FormatInt(file.ID, 10)
					// Avoid duplicate authorization
					// 避免重复授权
					if !util.Inarray(resolvedResources["file"], fileIDStr) {
						resolvedResources["file"] = append(resolvedResources["file"], fileIDStr)
					}
				}
			}
		} else {
			return nil, code.ErrorNoteNotFound.WithDetails("note not found: " + path)
		}
	} else {
		// Try looking up as File
		// 尝试作为 File 查找
		file, err := s.fileRepo.GetByPathHash(ctx, pathHash, vaultID, uid)
		if err == nil && file != nil && file.Action != domain.FileActionDelete {
			mainID = file.ID
			mainType = "file"
			fileIDStr := strconv.FormatInt(file.ID, 10)
			resolvedResources["file"] = []string{fileIDStr}
		} else {
			return nil, code.ErrorFileNotFound.WithDetails("file not found: " + path)
		}
	}

	// 3. Determine expiration time from client-supplied expireAt
	// 3. 根据客户端传入的 expireAt 确定过期时间
	// expiresAt zero value means the share never expires (expireAt <= 0)
	// expiresAt 零值表示分享永久有效（expireAt <= 0）
	var expiresAt time.Time
	if expireAt > 0 {
		expiresAt = time.Unix(expireAt, 0)
	}

	// pwdHash password bcrypt hash
	// pwdHash 密码 bcrypt 哈希值
	pwdHash := ""
	if password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		pwdHash = string(hash)
	}

	share := &domain.UserShare{
		UID:       uid,
		ResType:   mainType,
		ResID:     mainID,
		Resources: resolvedResources,
		Status:    1,
		ExpiresAt: expiresAt,
		Password:  pwdHash,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	// Idempotent: revoke any existing active share before creating a new one
	// 幂等：若该资源已有 active 分享，先撤销，避免重复计数
	if existing, err := s.repo.GetByRes(ctx, uid, mainType, mainID); err == nil && existing != nil {
		_ = s.StopShare(ctx, uid, existing.ID)
	}

	if err := s.repo.Create(ctx, uid, share); err != nil {
		return nil, err
	}

	// 4. Generate Token (using underlying SID encryption scheme with explicit expiresAt, Issue #434)
	// 4. 生成 Token (使用底层 SID 加密方案，透传 expiresAt 以支持永久分享与自定义有效期，Issue #434)
	token, err := s.generateShareToken(share.ID, uid, resolvedResources, expiresAt)
	if err != nil {
		return nil, err
	}

	return &dto.ShareCreateResponse{
		ID:         mainID,
		Type:       mainType,
		Token:      token,
		IsPassword: pwdHash != "",
		ExpiresAt:  expiresAt,
		ShortLink:  share.ShortLink,
	}, nil
}

// VerifyShare verifies share token and its status
// VerifyShare 验证分享 Token 及其状态
func (s *shareService) VerifyShare(ctx context.Context, token string, rid string, rtp string, password string) (*pkgapp.ShareEntity, error) {
	entity, err := s.tokenManager.ShareParse(token)

	if err != nil {
		return nil, err
	}

	share, err := s.repo.GetByID(ctx, entity.UID, entity.SID)

	if err != nil {
		return nil, err
	}

	if share.Status != 1 {
		return nil, domain.ErrShareCancelled
	}

	// Zero ExpiresAt means the share never expires; otherwise reject once past the deadline
	// ExpiresAt 为零值表示分享永久有效；否则超过截止时间即拒绝访问
	if !share.ExpiresAt.IsZero() && time.Now().After(share.ExpiresAt) {
		return nil, domain.ErrShareExpired
	}

	// 添加限速延迟防止暴力枚举攻击
	time.Sleep(time.Millisecond * 100)

	// Add password verification logic with upgrade support
	// 增加密码校验与升级逻辑
	if share.Password != "" {
		if password == "" {
			return nil, domain.ErrSharePasswordRequired
		}

		// 1. Try bcrypt verification first
		// 1. 优先尝试 bcrypt 验证
		err := bcrypt.CompareHashAndPassword([]byte(share.Password), []byte(password))
		if err != nil {
			// 2. If it fails and the stored hash length is 32, it might be the old MD5 hash
			// 2. 如果验证失败且存储的哈希长度为 32，可能为旧的 MD5 哈希
			if len(share.Password) == 32 {
				if util.EncodeMD5(password) == share.Password {
					// 3. Verification succeeds, silently upgrade the password hash to bcrypt in a background goroutine
					// 3. 验证成功，在后台协程中将密码哈希静默升级为 bcrypt
					go func(uid, shareID int64, plainPwd string) {
						newHash, err := bcrypt.GenerateFromPassword([]byte(plainPwd), bcrypt.DefaultCost)
						if err == nil {
							// Update password hash in db, using background context to prevent cancellation
							// 在 db 中更新密码哈希，使用后台 context 避免因请求结束被取消
							_ = s.repo.UpdatePassword(context.Background(), uid, shareID, string(newHash))
						}
					}(share.UID, share.ID, password)
				} else {
					return nil, domain.ErrSharePasswordInvalid
				}
			} else {
				return nil, domain.ErrSharePasswordInvalid
			}
		}
	}

	entity.Resources = share.Resources

	if !isShareResourceAuthorized(share.Resources, rtp, rid) {
		return nil, domain.ErrShareCancelled // Resource type mismatch or not authorized // 资源类型不匹配或未授权
	}

	// Only count views when accessing the share's primary resource; embedded attachments
	// loaded while rendering a shared note should not inflate the note's view count.
	// 仅在访问分享主资源时累加浏览次数；渲染分享笔记时加载的嵌入附件不重复计数。
	if share.ResType == rtp && strconv.FormatInt(share.ResID, 10) == rid {
		s.RecordView(share.UID, share.ID)
	}

	return entity, nil
}

// RecordView aggregates access statistics in memory
// RecordView 在内存中聚合访问统计
func (s *shareService) RecordView(uid int64, id int64) {
	s.bufferMu.Lock()
	defer s.bufferMu.Unlock()

	stats, ok := s.statsBuffer[id]
	if !ok {
		stats = &aggStats{
			uid: uid,
		}
		s.statsBuffer[id] = stats
	}
	stats.viewCount++
	stats.lastViewedAt = time.Now()
}

// startFlushLoop starts periodic synchronization goroutine
// startFlushLoop 启动定时同步协程
func (s *shareService) startFlushLoop() {
	defer close(s.doneCh)
	for {
		select {
		case <-s.ticker.C:
			s.flush()
		case <-s.stopCh:
			s.flush()
			return
		}
	}
}

// flush synchronizes incremental totals in memory to database
// flush 将内存中的增量合计同步到数据库
func (s *shareService) flush() {
	s.bufferMu.Lock()
	if len(s.statsBuffer) == 0 {
		s.bufferMu.Unlock()
		return
	}
	tempBuffer := s.statsBuffer
	s.statsBuffer = make(map[int64]*aggStats)
	s.bufferMu.Unlock()

	ctx := context.Background()
	for id, stats := range tempBuffer {
		if err := s.repo.UpdateViewStats(ctx, stats.uid, id, stats.viewCount, stats.lastViewedAt); err != nil {
			s.logger.Error("failed to flush user_share stats", zap.Int64("id", id), zap.Error(err))
		}
	}
}

// StopShare revokes a share
// StopShare 撤销分享
func (s *shareService) StopShare(ctx context.Context, uid int64, id int64) error {
	return s.repo.UpdateStatus(ctx, uid, id, domain.UserShareStatusRevoked)
}

// UpdateSharePassword updates password and expiration time for a share
// UpdateSharePassword 更新分享的密码与过期时间
func (s *shareService) UpdateSharePassword(ctx context.Context, uid int64, vaultName string, path string, pathHash string, password string, expireAt int64) error {
	if err := checkVaultAccess(ctx, vaultName); err != nil {
		return err
	}

	// 1. Get VaultID
	vault, err := s.vaultRepo.GetByName(ctx, vaultName, uid)
	if err != nil {
		return err
	}
	if vault == nil {
		return code.ErrorVaultNotFound
	}

	// 2. Get UserShare by resource
	share, err := s.repo.GetByPath(ctx, uid, vault.ID, pathHash)
	if err != nil {
		return err
	}
	if share == nil {
		return code.ErrorShareNotFound
	}

	pwdHash := ""
	if password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		pwdHash = string(hash)
	}
	if err := s.repo.UpdatePassword(ctx, uid, share.ID, pwdHash); err != nil {
		return err
	}

	// expiresAt zero value means the share never expires (expireAt <= 0)
	// expiresAt 零值表示分享永久有效（expireAt <= 0）
	var expiresAt time.Time
	if expireAt > 0 {
		expiresAt = time.Unix(expireAt, 0)
	}
	return s.repo.UpdateExpiresAt(ctx, uid, share.ID, expiresAt)
}

// ListShares lists all shares of a user with sorting, pagination and fills in resource titles
// ListShares 列出用户的所有分享，支持排序、分页，并填充资源标题
func (s *shareService) ListShares(ctx context.Context, uid int64, sortBy string, sortOrder string, pager *pkgapp.Pager) ([]*dto.ShareListItem, int, error) {
	allowedVaults := AllowedVaultsFromContext(ctx)

	var shares []*domain.UserShare
	var count int
	var err error

	if allowedVaults != "" {
		// When token is restricted to specific vaults (Issue #458), fetch all active shares first,
		// filter by allowed vaults, and then compute accurate total and page slice.
		// 当令牌受限于指定仓库时（Issue #458），先查出全部有效分享并按允许仓库过滤，再精确计算总数与分页切片。
		shares, err = s.repo.ListByUID(ctx, uid, sortBy, sortOrder, 0, 0)
		if err != nil {
			return nil, 0, err
		}
		if len(shares) == 0 {
			return []*dto.ShareListItem{}, 0, nil
		}
	} else {
		// 1. 获取总数
		count64, err := s.repo.CountByUID(ctx, uid)
		if err != nil {
			return nil, 0, err
		}
		count = int(count64)

		if count == 0 {
			return []*dto.ShareListItem{}, 0, nil
		}

		// 2. 获取分页数据
		offset, pageSize := 0, 0
		if pager != nil {
			offset = pkgapp.GetPageOffset(pager.Page, pager.PageSize)
			pageSize = pager.PageSize
		}
		shares, err = s.repo.ListByUID(ctx, uid, sortBy, sortOrder, offset, pageSize)
		if err != nil {
			return nil, 0, err
		}
	}

	items := make([]*dto.ShareListItem, 0, len(shares))

	// Collect noteIDs and fileIDs in bulk to avoid N+1 queries
	// 批量收集 noteIDs 和 fileIDs，避免 N+1 查询
	var noteIDs, fileIDs []int64
	for _, share := range shares {
		switch share.ResType {
		case "note":
			noteIDs = append(noteIDs, share.ResID)
		case "file":
			fileIDs = append(fileIDs, share.ResID)
		}
	}

	// Batch query notes metadata (avoid reading disk content.txt) and build id→note map
	// 批量查询 notes 元数据，建立 id→note 映射
	noteMap := make(map[int64]*domain.Note)
	if len(noteIDs) > 0 {
		notes, err := s.noteRepo.ListByIDsMeta(ctx, noteIDs, uid)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("ListShares: batch query notes failed", zap.Error(err))
			}
		} else {
			for _, n := range notes {
				noteMap[n.ID] = n
			}
		}
	}

	fileMap := make(map[int64]*domain.File)
	if len(fileIDs) > 0 {
		files, err := s.fileRepo.ListByIDs(ctx, fileIDs, uid)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("ListShares: batch query files failed", zap.Error(err))
			}
		} else {
			for _, f := range files {
				fileMap[f.ID] = f
			}
		}
	}

	// Query vault names on demand with local cache (vault count is always small)
	// 查询 vault 名称（vault 数量极少，按需缓存）
	vaultNameCache := make(map[int64]string)
	resolveVaultName := func(vaultID int64) string {
		if vaultID <= 0 {
			return ""
		}
		if name, ok := vaultNameCache[vaultID]; ok {
			return name
		}
		if s.vaultRepo != nil {
			if v, err := s.vaultRepo.GetByID(ctx, vaultID, uid); err == nil && v != nil {
				vaultNameCache[vaultID] = v.Name
				return v.Name
			}
		}
		return ""
	}

	for _, share := range shares {
		item := &dto.ShareListItem{
			ID:           share.ID,
			UID:          share.UID,
			Resources:    share.Resources,
			Status:       share.Status,
			ViewCount:    share.ViewCount,
			LastViewedAt: share.LastViewedAt,
			ExpiresAt:    share.ExpiresAt,
			ShortLink:    share.ShortLink,
			CreatedAt:    share.CreatedAt,
			UpdatedAt:    share.UpdatedAt,
			IsPassword:   share.Password != "",
		}

		// Fill title and vault name from preloaded maps, no extra DB queries
		// 从预加载的 map 中回填标题与仓库名，无额外查询
		switch share.ResType {
		case "note":
			if note, ok := noteMap[share.ResID]; ok && note.Action != domain.NoteActionDelete {
				item.Title = strings.TrimSuffix(filepath.Base(note.Path), ".md")
				item.NotePath = note.Path
				item.VaultName = resolveVaultName(note.VaultID)
			}
		case "file":
			if file, ok := fileMap[share.ResID]; ok {
				item.Title = filepath.Base(file.Path)
				item.VaultName = resolveVaultName(file.VaultID)
			}
		}

		// Enforce allowedVaults filter when token is restricted (Issue #458)
		// 令牌受限时仅返回属于允许 Vault 的分享记录
		if allowedVaults != "" && !util.VerifyVaultAccess(allowedVaults, item.VaultName) {
			continue
		}

		// Generate Token with explicit expiresAt and concatenate URL /share/ResID/token (Issue #434)
		// 使用显式 expiresAt 生成 Token 并拼接 URL /share/ResID/token
		token, err := s.generateShareToken(share.ID, uid, share.Resources, share.ExpiresAt)
		if err == nil {
			item.URL = "/share/" + strconv.FormatInt(share.ResID, 10) + "/" + token
		}

		items = append(items, item)
	}

	if allowedVaults != "" {
		count = len(items)
		if pager != nil && pager.PageSize > 0 {
			offset := pkgapp.GetPageOffset(pager.Page, pager.PageSize)
			if offset >= count {
				return []*dto.ShareListItem{}, count, nil
			}
			end := offset + pager.PageSize
			if end > count {
				end = count
			}
			items = items[offset:end]
		}
	}

	return items, count, nil
}

// GetShareByPath retrieves share info by path
// GetShareByPath 根据路径获取分享信息
func (s *shareService) GetShareByPath(ctx context.Context, uid int64, vaultName string, pathHash string) (*domain.UserShare, error) {
	if err := checkVaultAccess(ctx, vaultName); err != nil {
		return nil, err
	}
	vault, err := s.vaultRepo.GetByName(ctx, vaultName, uid)
	if err != nil {
		return nil, err
	}

	resID := int64(0)
	resType := ""

	// Check if it's a note or file
	note, err := s.noteRepo.GetByPathHash(ctx, pathHash, vault.ID, uid)
	if err == nil && note != nil {
		resID = note.ID
		resType = "note"
	} else {
		file, err := s.fileRepo.GetByPathHash(ctx, pathHash, vault.ID, uid)
		if err == nil && file != nil {
			resID = file.ID
			resType = "file"
		}
	}

	if resID == 0 {
		return nil, code.ErrorFileNotFound
	}

	// Use precision index query instead of iterating list
	// 使用精确索引查询，替代遍历列表
	share, err := s.repo.GetByRes(ctx, uid, resType, resID)
	if err != nil {
		return nil, code.ErrorFileNotFound // No active share found
	}

	return share, nil
}

// CreateShortLink generates a short link for a share record
// CreateShortLink 为分享记录生成短链
func (s *shareService) CreateShortLink(ctx context.Context, uid int64, vaultName string, path string, pathHash string, baseURL string, longURL string, isForce bool) (string, error) {
	if err := checkVaultAccess(ctx, vaultName); err != nil {
		return "", err
	}

	// Find vault first to get ID
	vault, err := s.vaultRepo.GetByName(ctx, vaultName, uid)
	if err != nil {
		return "", err
	}
	if vault == nil {
		return "", code.ErrorVaultNotFound
	}

	// Find existing share record by path using vault.ID
	share, err := s.repo.GetByPath(ctx, uid, vault.ID, pathHash)
	if err != nil {
		return "", err
	}

	if share == nil {
		return "", code.ErrorShareNotFound
	}

	// If short link already exists and not forcing regeneration, return it
	if !isForce && share.ShortLink != "" {
		return share.ShortLink, nil
	}

	// Prepare short link creation parameters from service config
	sinkBaseURL := s.config.App.ShortLink.BaseURL
	apiKey := s.config.App.ShortLink.APIKey
	password := s.config.App.ShortLink.Password
	cloaking := s.config.App.ShortLink.Cloaking

	// expiration matches the share record
	expiresAt := share.ExpiresAt

	// Use client-provided URL if available; otherwise fall back to generating one
	// 优先使用客户端传入的完整分享 URL，避免因重新生成 token 导致 URL 不一致
	if longURL == "" {
		token, err := s.generateShareToken(share.ID, uid, share.Resources, share.ExpiresAt)
		if err != nil {
			return "", err
		}
		longURL = fmt.Sprintf("%s/share/%d/%s", strings.TrimRight(baseURL, "/"), share.ResID, token)
	}

	client := shortlink.NewSinkCoolClient(sinkBaseURL, apiKey)

	title := ""
	switch share.ResType {
	case "note":
		if note, err := s.noteRepo.GetByID(ctx, share.ResID, uid); err == nil && note != nil {
			title = strings.TrimSuffix(filepath.Base(note.Path), ".md")
		}
	case "file":
		if file, err := s.fileRepo.GetByID(ctx, share.ResID, uid); err == nil && file != nil {
			title = filepath.Base(file.Path)
		}
	}

	shortURL, err := client.Create(longURL, expiresAt, password, cloaking, title)

	if err != nil {
		return "", err
	}

	// Save the generated short link back to database
	if err := s.repo.UpdateShortLink(ctx, uid, share.ID, shortURL); err != nil {
		return "", err
	}

	return shortURL, nil
}

// StopShareByPath revokes a share by path
// StopShareByPath 根据路径撤销分享
func (s *shareService) StopShareByPath(ctx context.Context, uid int64, vaultName string, pathHash string) error {
	share, err := s.GetShareByPath(ctx, uid, vaultName, pathHash)
	if err != nil {
		return err
	}
	return s.StopShare(ctx, uid, share.ID)
}

// GetActiveNotePathsByVault returns active shared note paths for a vault
// GetActiveNotePathsByVault 返回指定 vault 下所有有效分享的笔记路径（两步查询，避免跨库 JOIN）
func (s *shareService) GetActiveNotePathsByVault(ctx context.Context, uid int64, vaultName string) ([]string, error) {
	if err := checkVaultAccess(ctx, vaultName); err != nil {
		return nil, err
	}
	vault, err := s.vaultRepo.GetByName(ctx, vaultName, uid)
	if err != nil {
		return nil, err
	}

	// Step 1: query active note res_ids from user_shares DB (no cross-DB JOIN)
	// 步骤1：从 user_shares 库查出有效分享的 note res_id 列表（不做跨库 JOIN）
	noteIDs, err := s.repo.ListActiveNoteResIDs(ctx, uid)
	if err != nil {
		return nil, err
	}
	if len(noteIDs) == 0 {
		return []string{}, nil
	}

	// Step 2: batch query notes from notes DB, filter by vault and non-deleted action
	// 步骤2：从 notes 库批量查笔记，按 vault 和非删除状态过滤
	notes, err := s.noteRepo.ListByIDs(ctx, noteIDs, uid)
	if err != nil {
		return nil, err
	}

	paths := make([]string, 0, len(notes))
	for _, n := range notes {
		if n.VaultID == vault.ID && n.Action != domain.NoteActionDelete {
			paths = append(paths, n.Path)
		}
	}
	return paths, nil
}

// GetSharedNote retrieves specific shared note details
// GetSharedNote 获取分享的单条笔记详情
func (s *shareService) GetSharedNote(ctx context.Context, shareToken string, noteID int64, password string) (*dto.NoteDTO, error) {
	ridStr := strconv.FormatInt(noteID, 10)
	shareEntity, ok := verifiedShareEntityFromContext(ctx, ridStr, "note")
	if !ok {
		var err error
		shareEntity, err = s.VerifyShare(ctx, shareToken, ridStr, "note", password)
		if err != nil {
			if cObj, ok := err.(*code.Code); ok {
				return nil, cObj
			}
			return nil, code.ErrorInvalidAuthToken.WithDetails(err.Error())
		}
	}

	// Retrieve note directly via ID (using resource owner's UID)
	// 直接通过 ID 获取笔记 (使用资源所有者的 UID)
	note, err := s.noteRepo.GetByID(ctx, noteID, shareEntity.UID)
	if err != nil {
		return nil, code.ErrorNoteNotFound
	}
	if note == nil || note.Action == domain.NoteActionDelete {
		return nil, code.ErrorNoteNotFound
	}

	noteDTO := &dto.NoteDTO{
		ID:               note.ID,
		Path:             note.Path,
		PathHash:         note.PathHash,
		Content:          note.Content,
		ContentHash:      note.ContentHash,
		Version:          note.Version,
		Ctime:            note.Ctime,
		Mtime:            note.Mtime,
		UpdatedTimestamp: note.UpdatedTimestamp,
		UpdatedAt:        timex.Time(note.UpdatedAt),
		CreatedAt:        timex.Time(note.CreatedAt),
	}

	fileRefs, err := s.resolveSharedNoteFiles(ctx, shareEntity.UID, note.VaultID, note.Path, noteDTO.Content)
	if err != nil {
		s.logger.Warn("GetSharedNote resolveSharedNoteFiles failed", zap.Error(err), zap.String("notePath", note.Path))
	}

	if len(fileRefs) > 0 {
		updatedResources, changed := mergeShareFileResources(shareEntity.Resources, fileRefs)
		if changed {
			if err := s.repo.UpdateResources(ctx, shareEntity.UID, shareEntity.SID, updatedResources); err != nil {
				s.logger.Warn("GetSharedNote UpdateResources failed", zap.Error(err), zap.Int64("shareID", shareEntity.SID))
			} else {
				shareEntity.Resources = updatedResources
			}
		}
	}

	// Handle Obsidian attachment embedded tags ![[...]]
	// 处理 Obsidian 附件嵌入标签 ![[...]]
	newContent := attachmentRegex.ReplaceAllStringFunc(noteDTO.Content, func(match string) string {
		submatches := attachmentRegex.FindStringSubmatch(match)
		if len(submatches) < 2 {
			return match
		}

		inner := submatches[1]
		rawPath := inner
		options := ""

		// Extract resource path (remove part after alias | and anchor #)
		// 提取资源路径（移除别名 | 和锚点 # 之后的部分）
		if idx := strings.IndexAny(inner, "|#"); idx != -1 {
			rawPath = inner[:idx]
			if inner[idx] == '|' {
				options = strings.TrimSpace(inner[idx+1:])
			}
		}
		rawPath = strings.TrimSpace(rawPath)
		if rawPath == "" {
			return match
		}

		file := fileRefs[rawPath]
		if file == nil {
			return match
		}

		apiUrl := buildSharedFileAPIURL(file.ID, shareToken, password)
		escapedURL := html.EscapeString(apiUrl)
		escapedRawPath := html.EscapeString(rawPath)

		mediaPath := file.Path
		if mediaPath == "" {
			mediaPath = rawPath
		}

		switch detectMediaKindByExt(mediaPath) {
		case "image":
			width := ""
			height := ""
			if options != "" {
				sizeRe := regexp.MustCompile(`^(\d+)(?:x(\d+))?`)
				sizeMatch := sizeRe.FindStringSubmatch(options)
				if len(sizeMatch) > 1 && sizeMatch[1] != "" {
					width = ` width="` + sizeMatch[1] + `"`
				}
				if len(sizeMatch) > 2 && sizeMatch[2] != "" {
					height = ` height="` + sizeMatch[2] + `"`
				}
			}
			return `<img src="` + escapedURL + `" alt="` + escapedRawPath + `"` + width + height + ` />`
		case "video":
			return `<video src="` + escapedURL + `" controls style="max-width:100%"></video>`
		case "audio":
			return `<audio src="` + escapedURL + `" controls></audio>`
		default:
			return `<a href="` + escapedURL + `" target="_blank">📎 ` + escapedRawPath + `</a>`
		}
	})
	newContent = rewriteMarkdownImageLinks(newContent, fileRefs, shareToken, password)
	newContent = rewriteHTMLImageSources(newContent, fileRefs, shareToken, password)
	// Rewrite any inline HTML <video>/<audio>/<source> the user wrote
	// directly in their note. Each tag has the same `src` capture shape as
	// <img>, so reuse rewriteHTMLMediaSources for all three. This pairs with
	// the htmlMediaRegexes loop in extractSharedNoteFileRefs which gates
	// share authorization; without the rewrite, src would still point at the
	// raw vault path and the share viewer's <video>/<audio> player could not
	// fetch the file (it has no auth context for the vault file route).
	// 把用户直接写在笔记里的内联 HTML <video>/<audio>/<source> 一并改写。
	// 三者 src 的捕获形态与 <img> 完全一致，因此复用 rewriteHTMLMediaSources。
	// 该步骤与 extractSharedNoteFileRefs 中的 htmlMediaRegexes 循环成对使用：
	// 提取负责把 src 路径放进分享授权资源，重写则把 src 替换为分享 API URL，
	// 否则分享视图里的播放器拿到的是原始 vault 路径，没有授权也就无法加载。
	newContent = rewriteHTMLMediaSources(newContent, htmlVideoRegex, "video", fileRefs, shareToken, password)
	newContent = rewriteHTMLMediaSources(newContent, htmlAudioRegex, "audio", fileRefs, shareToken, password)
	newContent = rewriteHTMLMediaSources(newContent, htmlSourceRegex, "source", fileRefs, shareToken, password)
	newContent = rewriteExcalidrawEmbeddedFiles(newContent, fileRefs, shareToken, password)
	noteDTO.Content = newContent

	return noteDTO, nil
}

// rewriteExcalidrawEmbeddedFiles replaces the [[vault/path]] targets in an
// Excalidraw note's "## Embedded Files" section with authorized share URLs.
// The web viewer accepts both raw vault paths (private notes) and these URLs
// (shared notes), so the same drawing parser works in both modes.
//
// Only the Embedded Files section is touched. Matching the whole note would
// allow prose or code samples like `12345678: [[secret.png]]` to add unrelated
// files to the share resources.
//
// rewriteExcalidrawEmbeddedFiles 将 Excalidraw 笔记 "## Embedded Files" 段中的
// [[vault/path]] 替换为带授权信息的分享 URL；只处理该段，避免正文/代码块中的
// 相似行被误认为嵌入文件而扩大分享范围。
func rewriteExcalidrawEmbeddedFiles(content string, fileRefs map[string]*domain.File, shareToken, password string) string {
	start, end, ok := findExcalidrawEmbeddedFilesSection(content)
	if !ok || start >= end {
		return content
	}

	body := content[start:end]
	rewritten := excalidrawEmbeddedFileRegex.ReplaceAllStringFunc(body, func(match string) string {
		sub := excalidrawEmbeddedFileRegex.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}

		ref := extractObsidianEmbedPath(sub[1])
		file := fileRefs[ref]
		if file == nil {
			return match
		}

		id := strings.TrimSpace(strings.SplitN(match, ":", 2)[0])
		return id + ": " + buildSharedFileAPIURL(file.ID, shareToken, password)
	})
	if rewritten == body {
		return content
	}
	return content[:start] + rewritten + content[end:]
}

// findExcalidrawEmbeddedFilesSection returns the byte range of the body of the
// first "Embedded Files" heading, excluding the heading line itself.
func findExcalidrawEmbeddedFilesSection(content string) (start, end int, ok bool) {
	offset := 0
	inSection := false

	for _, line := range strings.SplitAfter(content, "\n") {
		lineStart := offset
		offset += len(line)

		text, isHeading := excalidrawHeadingText(line)
		if !isHeading {
			continue
		}

		if !inSection {
			if strings.EqualFold(text, "Embedded Files") {
				inSection = true
				start = offset
			}
			continue
		}

		return start, lineStart, true
	}

	if inSection {
		return start, len(content), true
	}
	return 0, 0, false
}

func excalidrawHeadingText(line string) (string, bool) {
	text := strings.TrimSpace(line)
	level := 0
	for level < len(text) && text[level] == '#' {
		level++
	}
	if level < 1 || level > 3 {
		return "", false
	}
	if level < len(text) && text[level] != ' ' && text[level] != '\t' {
		return "", false
	}
	return strings.TrimSpace(text[level:]), true
}

func extractExcalidrawEmbeddedFileRefs(content string) []string {
	start, end, ok := findExcalidrawEmbeddedFilesSection(content)
	if !ok || start >= end {
		return nil
	}

	body := content[start:end]
	refs := make([]string, 0)
	for _, match := range excalidrawEmbeddedFileRegex.FindAllStringSubmatch(body, -1) {
		if len(match) < 2 {
			continue
		}
		ref := extractObsidianEmbedPath(match[1])
		if ref != "" {
			refs = append(refs, ref)
		}
	}
	return refs
}

func (s *shareService) resolveSharedNoteFiles(ctx context.Context, uid int64, vaultID int64, notePath string, content string) (map[string]*domain.File, error) {
	rawRefs := extractSharedNoteFileRefs(content)
	if len(rawRefs) == 0 {
		return map[string]*domain.File{}, nil
	}

	result := make(map[string]*domain.File, len(rawRefs))
	for _, rawRef := range rawRefs {
		file, err := s.resolveSharedFileReference(ctx, uid, vaultID, notePath, rawRef)
		if err != nil {
			return nil, err
		}
		if file != nil {
			result[rawRef] = file
		}
	}
	return result, nil
}

func (s *shareService) resolveSharedFileReference(ctx context.Context, uid int64, vaultID int64, notePath string, rawRef string) (*domain.File, error) {
	ref := strings.TrimSpace(rawRef)
	if !isLocalSharePath(ref) {
		return nil, nil
	}

	for _, candidate := range buildSharePathCandidates(notePath, ref) {
		file, err := s.fileRepo.GetByPath(ctx, candidate, vaultID, uid)
		if err == nil && file != nil && file.Action != domain.FileActionDelete {
			return file, nil
		}
	}

	// Decode percent-encoded characters (e.g. %20) before falling back to GetByPathLike (Issue #501)
	// 进入 GetByPathLike 回退查找前先解码百分号编码（如 %20），修复子目录附件查找失败（Issue #501）
	unescapedRef := ref
	if decoded, err := url.PathUnescape(ref); err == nil && decoded != "" {
		unescapedRef = decoded
	}

	normalizedRef := normalizeShareVaultPath(unescapedRef)
	if normalizedRef != "" && !strings.Contains(normalizedRef, "/") {
		file, err := s.fileRepo.GetByPathLike(ctx, normalizedRef, vaultID, uid)
		if err == nil && file != nil && file.Action != domain.FileActionDelete {
			return file, nil
		}
	}

	return nil, nil
}

func extractSharedNoteFileRefs(content string) []string {
	seen := make(map[string]struct{})
	refs := make([]string, 0)

	for _, match := range attachmentRegex.FindAllStringSubmatch(content, -1) {
		if len(match) < 2 {
			continue
		}
		ref := extractObsidianEmbedPath(match[1])
		if ref == "" || !isLocalSharePath(ref) {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		refs = append(refs, ref)
	}

	for _, ref := range extractExcalidrawEmbeddedFileRefs(content) {
		if ref == "" || !isLocalSharePath(ref) {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		refs = append(refs, ref)
	}

	for _, match := range markdownImageRegex.FindAllStringSubmatch(content, -1) {
		if len(match) < 3 {
			continue
		}
		ref, _, _ := parseMarkdownLinkTarget(match[2])
		ref = strings.TrimSpace(ref)
		if ref == "" || !isLocalSharePath(ref) {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		refs = append(refs, ref)
	}

	for _, match := range htmlImageRegex.FindAllStringSubmatch(content, -1) {
		if len(match) < 4 {
			continue
		}
		ref := strings.TrimSpace(match[3])
		if ref == "" || !isLocalSharePath(ref) {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		refs = append(refs, ref)
	}

	// HTML media tags (<video src=...>, <audio src=...>, <source src=...>)
	// share the same `src` capture position as <img>, so a single loop over
	// htmlMediaRegexes is enough to extract their refs into the file map.
	// Without this, shared notes containing raw HTML like
	//   <video src="assets/clip.mp4" controls></video>
	// would never have "assets/clip.mp4" added to fileLinks, leaving the
	// downstream rewriter unable to swap the path for an authorized share
	// API URL and the embedded player unable to load the file.
	// HTML 媒体标签（<video src=...>、<audio src=...>、<source src=...>）的
	// `src` 捕获位与 <img> 一致，因此遍历 htmlMediaRegexes 即可。如果不在此
	// 处提取，分享笔记中如下这类原生 HTML 的 src 永远不会进入 fileLinks，
	// 后续的重写器也就无法把路径替换为带授权信息的分享 API URL，前端的播放
	// 器自然就加载不到文件。
	for _, re := range htmlMediaRegexes {
		for _, match := range re.FindAllStringSubmatch(content, -1) {
			if len(match) < 4 {
				continue
			}
			ref := strings.TrimSpace(match[3])
			if ref == "" || !isLocalSharePath(ref) {
				continue
			}
			if _, ok := seen[ref]; ok {
				continue
			}
			seen[ref] = struct{}{}
			refs = append(refs, ref)
		}
	}

	return refs
}

func extractObsidianEmbedPath(inner string) string {
	rawPath := inner
	if idx := strings.IndexAny(inner, "|#"); idx != -1 {
		rawPath = inner[:idx]
	}
	return strings.TrimSpace(rawPath)
}

func parseMarkdownLinkTarget(raw string) (target string, start int, end int) {
	start = 0
	for start < len(raw) {
		switch raw[start] {
		case ' ', '\t', '\n':
			start++
		default:
			goto targetStart
		}
	}
	return "", -1, -1

targetStart:
	if raw[start] == '<' {
		end = strings.IndexByte(raw[start+1:], '>')
		if end == -1 {
			return "", -1, -1
		}
		end += start + 2
		return raw[start+1 : end-1], start, end
	}

	end = len(raw)
	escaped := false
	for i := start; i < len(raw); i++ {
		if escaped {
			escaped = false
			continue
		}
		switch raw[i] {
		case '\\':
			escaped = true
		case ' ', '\t', '\n':
			end = i
			return raw[start:end], start, end
		}
	}

	return raw[start:end], start, end
}

// detectMediaKindByExt returns "image", "video", "audio", or "" based on the
// file extension of p. Extensions are matched case-insensitively.
// detectMediaKindByExt 根据 p 的扩展名返回 "image"、"video"、"audio" 或 ""，
// 大小写不敏感。
func detectMediaKindByExt(p string) string {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".bmp":
		return "image"
	case ".mp4", ".webm", ".mov", ".mkv", ".avi", ".ogv":
		return "video"
	case ".mp3", ".wav", ".m4a", ".flac", ".aac", ".ogg":
		return "audio"
	}
	return ""
}

func rewriteMarkdownImageLinks(content string, fileRefs map[string]*domain.File, shareToken string, password string) string {
	return markdownImageRegex.ReplaceAllStringFunc(content, func(match string) string {
		submatches := markdownImageRegex.FindStringSubmatch(match)
		if len(submatches) < 3 {
			return match
		}

		target, start, end := parseMarkdownLinkTarget(submatches[2])
		if target == "" || start < 0 || end < 0 {
			return match
		}

		file := fileRefs[strings.TrimSpace(target)]
		if file == nil {
			return match
		}

		apiURL := buildSharedFileAPIURL(file.ID, shareToken, password)
		escapedURL := html.EscapeString(apiURL)
		alt := submatches[1]

		mediaPath := file.Path
		if mediaPath == "" {
			mediaPath = target
		}

		// Dispatch by file extension so that markdown embed syntax pointing at
		// video, audio, or non-media attachments (e.g. PDF/ZIP, Issue #501) renders
		// consistently with wiki-style ![[]] syntax instead of a broken <img>.
		// 按文件扩展名分发：让 Markdown 嵌入语法指向视频、音频或非媒体附件（如 PDF/ZIP，Issue #501）时
		// 与 Wiki 语法 ![[]] 保持一致，避免渲染为损坏的 <img>。
		switch detectMediaKindByExt(mediaPath) {
		case "image":
			replacementTarget := apiURL
			rawTarget := submatches[2][start:end]
			if strings.HasPrefix(rawTarget, "<") && strings.HasSuffix(rawTarget, ">") {
				replacementTarget = "<" + replacementTarget + ">"
			}
			return "![" + alt + "](" + submatches[2][:start] + replacementTarget + submatches[2][end:] + ")"
		case "video":
			return `<video src="` + escapedURL + `" controls style="max-width:100%"></video>`
		case "audio":
			return `<audio src="` + escapedURL + `" controls></audio>`
		default:
			label := strings.TrimSpace(alt)
			if label == "" {
				label = strings.TrimSpace(target)
				if decoded, err := url.PathUnescape(label); err == nil && decoded != "" {
					label = decoded
				}
			}
			return `<a href="` + escapedURL + `" target="_blank">📎 ` + html.EscapeString(label) + `</a>`
		}
	})
}

func rewriteHTMLImageSources(content string, fileRefs map[string]*domain.File, shareToken string, password string) string {
	return htmlImageRegex.ReplaceAllStringFunc(content, func(match string) string {
		submatches := htmlImageRegex.FindStringSubmatch(match)
		if len(submatches) < 5 {
			return match
		}

		file := fileRefs[strings.TrimSpace(submatches[3])]
		if file == nil {
			return match
		}

		return "<img" + submatches[1] + "src=" + submatches[2] + html.EscapeString(buildSharedFileAPIURL(file.ID, shareToken, password)) + submatches[2] + submatches[4] + ">"
	})
}

// rewriteHTMLMediaSources rewrites the `src` attribute on every HTML media
// tag matched by `re` (e.g. <video>, <audio>, <source>) to the per-file
// share API URL when the original src resolves through fileRefs. The match
// shape is identical to htmlImageRegex (groups: beforeSrc, quote, rawSrc,
// afterSrc), so the replacement reuses the same template, including
// preservation of any trailing `/` from a self-closing form like
// `<source ... />` (which falls inside `afterSrc`).
//
// This is the pipeline counterpart of extractSharedNoteFileRefs's media
// loop: extraction populates fileRefs, rewriting then swaps paths for
// authorized share URLs so the embedded player can fetch the file.
//
// rewriteHTMLMediaSources 将匹配到的 HTML 媒体标签（<video>/<audio>/<source>）
// 的 src 属性改写为按文件 ID 生成的分享 API URL；正则的捕获位与
// htmlImageRegex 完全一致，所以替换模板可以复用，包括把 `<source ... />`
// 这种自闭合形式的尾部 `/`（落在 afterSrc 中）保留下来。
//
// 该函数与 extractSharedNoteFileRefs 中的媒体提取循环成对使用：先在提取阶段
// 把 src 加入 fileRefs，然后在此处把 src 替换为带授权的分享 URL，前端播放器
// 才能拉到对应文件。
func rewriteHTMLMediaSources(content string, re *regexp.Regexp, tagName string, fileRefs map[string]*domain.File, shareToken string, password string) string {
	return re.ReplaceAllStringFunc(content, func(match string) string {
		submatches := re.FindStringSubmatch(match)
		if len(submatches) < 5 {
			return match
		}

		file := fileRefs[strings.TrimSpace(submatches[3])]
		if file == nil {
			return match
		}

		return "<" + tagName + submatches[1] + "src=" + submatches[2] + html.EscapeString(buildSharedFileAPIURL(file.ID, shareToken, password)) + submatches[2] + submatches[4] + ">"
	})
}

func buildSharedFileAPIURL(fileID int64, shareToken string, password string) string {
	q := url.Values{}
	q.Set("id", strconv.FormatInt(fileID, 10))
	q.Set("share_token", shareToken)
	if password != "" {
		q.Set("password", password)
	}
	return "/api/share/file?" + q.Encode()
}

func mergeShareFileResources(resources map[string][]string, fileRefs map[string]*domain.File) (map[string][]string, bool) {
	merged := cloneShareResources(resources)
	allowed := make(map[string]struct{}, len(merged["file"]))
	for _, id := range merged["file"] {
		allowed[id] = struct{}{}
	}

	changed := false
	for _, file := range fileRefs {
		id := strconv.FormatInt(file.ID, 10)
		if _, ok := allowed[id]; ok {
			continue
		}
		merged["file"] = append(merged["file"], id)
		allowed[id] = struct{}{}
		changed = true
	}

	if changed {
		sort.Strings(merged["file"])
	}

	return merged, changed
}

func cloneShareResources(resources map[string][]string) map[string][]string {
	cloned := make(map[string][]string, len(resources))
	for key, values := range resources {
		cloned[key] = append([]string(nil), values...)
	}
	return cloned
}

func buildSharePathCandidates(notePath string, rawRef string) []string {
	ref := strings.TrimSpace(strings.ReplaceAll(rawRef, "\\", "/"))
	if ref == "" || !isLocalSharePath(ref) {
		return nil
	}

	// Standard markdown image links require characters such as spaces or
	// non-ASCII to be percent-encoded (e.g. "图片/foo%201.jpg"), but the
	// canonical path stored in the file table is the literal Obsidian path
	// (e.g. "图片/foo 1.jpg"). Decode percent-encoding here so the DB lookup
	// matches regardless of which link form the note used.
	// 标准 Markdown 图片链接中的空格、非 ASCII 字符等需要百分号编码（如
	// "图片/foo%201.jpg"），但文件表里存的是 Obsidian 原始字面路径
	// （如 "图片/foo 1.jpg"）。这里解码百分号编码，让数据库查找在任何
	// 链接形式下都能命中。
	if decoded, err := url.PathUnescape(ref); err == nil && decoded != "" {
		ref = decoded
	}

	candidates := make([]string, 0, 2)
	addCandidate := func(candidate string) {
		candidate = normalizeShareVaultPath(candidate)
		if candidate == "" {
			return
		}
		for _, existing := range candidates {
			if existing == candidate {
				return
			}
		}
		candidates = append(candidates, candidate)
	}

	noteDir := normalizeShareVaultPath(path.Dir(strings.ReplaceAll(notePath, "\\", "/")))
	if noteDir == "." {
		noteDir = ""
	}
	if noteDir != "" {
		addCandidate(path.Join(noteDir, ref))
	} else {
		addCandidate(ref)
	}
	if strings.Contains(ref, "/") && !strings.HasPrefix(ref, "./") && !strings.HasPrefix(ref, "../") {
		addCandidate(ref)
	}

	return candidates
}

func normalizeShareVaultPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return ""
	}

	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "/" || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return strings.TrimPrefix(cleaned, "/")
}

func isLocalSharePath(ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}

	lowerRef := strings.ToLower(ref)
	switch {
	case strings.HasPrefix(ref, "#"):
		return false
	case strings.HasPrefix(ref, "/"):
		return false
	case strings.HasPrefix(lowerRef, "http://"):
		return false
	case strings.HasPrefix(lowerRef, "https://"):
		return false
	case strings.HasPrefix(lowerRef, "//"):
		return false
	case strings.HasPrefix(lowerRef, "data:"):
		return false
	case strings.HasPrefix(lowerRef, "mailto:"):
		return false
	case strings.HasPrefix(lowerRef, "tel:"):
		return false
	case strings.HasPrefix(lowerRef, "obsidian://"):
		return false
	default:
		return true
	}
}

// GetSharedFile retrieves shared file content
// GetSharedFile 获取分享的文件内容
func (s *shareService) GetSharedFile(ctx context.Context, shareToken string, fileID int64, password string) (content []byte, contentType string, mtime int64, etag string, fileName string, err error) {
	ridStr := strconv.FormatInt(fileID, 10)
	shareEntity, ok := verifiedShareEntityFromContext(ctx, ridStr, "file")
	if !ok {
		shareEntity, err = s.VerifyShare(ctx, shareToken, ridStr, "file", password)
		if err != nil {
			if cObj, ok := err.(*code.Code); ok {
				return nil, "", 0, "", "", cObj
			}
			return nil, "", 0, "", "", code.ErrorInvalidAuthToken.WithDetails(err.Error())
		}
	}

	// 1. Get resource owner's UID
	// 1. 获取资源所有者的 UID
	ownerUID := shareEntity.UID

	// 2. Confirm path hash (get file metadata from fileRepo)
	// 2. 确认路径哈希 (从 fileRepo 获取文件元数据)
	file, err := s.fileRepo.GetByID(ctx, fileID, ownerUID)
	if err != nil {
		return nil, "", 0, "", "", code.ErrorFileNotFound
	}

	if file.Action == domain.FileActionDelete {
		return nil, "", 0, "", "", code.ErrorFileNotFound
	}

	// Read physical file content
	// 读取物理文件内容
	content, err = os.ReadFile(file.SavePath)
	if err != nil {
		return nil, "", 0, "", "", code.ErrorFileReadFailed.WithDetails(err.Error())
	}

	// Identify file MIME type
	// 识别文件 MIME 类型
	ext := filepath.Ext(file.Path)
	contentType = mime.TypeByExtension(ext)
	if contentType == "" {
		// If extension cannot be identified, perform content sniffing
		// 如果扩展名识别不到, 进行内容嗅探
		contentType = http.DetectContentType(content)
	}

	// Compute etag in real-time using byte-based hash for consistency with binary files
	// 使用基于字节的哈希实时计算 etag，确保与二进制文件一致
	etag = util.EncodeHash32Bytes(content)

	return content, contentType, file.Mtime, etag, file.Path, nil

}

// GetSharedFileInfo retrieves shared file metadata and path for zero-copy download
// GetSharedFileInfo 获取分享文件的元数据和路径，用于零拷贝下载
func (s *shareService) GetSharedFileInfo(ctx context.Context, shareToken string, fileID int64, password string) (savePath string, contentType string, mtime int64, etag string, fileName string, err error) {
	ridStr := strconv.FormatInt(fileID, 10)
	shareEntity, ok := verifiedShareEntityFromContext(ctx, ridStr, "file")
	if !ok {
		shareEntity, err = s.VerifyShare(ctx, shareToken, ridStr, "file", password)
		if err != nil {
			if cObj, ok := err.(*code.Code); ok {
				return "", "", 0, "", "", cObj
			}
			return "", "", 0, "", "", code.ErrorInvalidAuthToken.WithDetails(err.Error())
		}
	}

	// 1. Get resource owner's UID
	ownerUID := shareEntity.UID

	// 2. Confirm path hash (get file metadata from fileRepo)
	file, err := s.fileRepo.GetByID(ctx, fileID, ownerUID)
	if err != nil {
		return "", "", 0, "", "", code.ErrorFileNotFound
	}

	if file.Action == domain.FileActionDelete {
		return "", "", 0, "", "", code.ErrorFileNotFound
	}

	// Identify file MIME type
	ext := filepath.Ext(file.Path)
	contentType = mime.TypeByExtension(ext)
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	// Use file's content hash as ETag
	etag = file.ContentHash
	if etag == "" {
		etag = file.PathHash
	}

	return file.SavePath, contentType, file.Mtime, etag, filepath.Base(file.Path), nil
}

// Shutdown shuts down the service and flushes remaining data
// Shutdown 关闭服务并同步最后的数据
func (s *shareService) Shutdown(ctx context.Context) error {
	s.ticker.Stop()
	close(s.stopCh)

	// Wait for periodic synchronization goroutine to end (i.e., last flush completed)
	// 等待定时同步协程结束（即最后一次 flush 完成）
	select {
	case <-s.doneCh:
		s.logger.Info("ShareService background flush loop stopped")
		return nil
	case <-ctx.Done():
		s.logger.Warn("ShareService shutdown timeout, some data might not be flushed")
		return ctx.Err()
	}
}
