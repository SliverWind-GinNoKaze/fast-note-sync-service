package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	stdpath "path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	appconfig "github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/safego"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// errNoChanges indicates that no changes were found after the Git sync check
// errNoChanges 表示 Git 同步检查后没有发现任何需要提交的变更
var errNoChanges = errors.New("no changes found")

const gitSyncBatchSize = 100

type gitSyncUIDContextKey struct{}

// WithGitSyncValidateUID attaches the authenticated user's UID to ctx so GitSyncService.Validate
// can securely look up the stored password for an existing config during edit-mode validation.
// WithGitSyncValidateUID 将已认证用户的 UID 附加到 ctx，供编辑态连接检测安全复用已存密码。
func WithGitSyncValidateUID(ctx context.Context, uid int64) context.Context {
	return context.WithValue(ctx, gitSyncUIDContextKey{}, uid)
}

func gitSyncUIDFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	if uid, ok := ctx.Value(gitSyncUIDContextKey{}).(int64); ok && uid > 0 {
		return uid
	}
	if user, ok := ctx.Value("user_token").(*pkgapp.UserEntity); ok && user != nil && user.UID > 0 {
		return user.UID
	}
	return 0
}

type runningGitSyncTask struct {
	token  uint64
	cancel context.CancelFunc
}

// GitSyncService defines the Git synchronization business service interface
// GitSyncService 定义 Git 同步业务服务接口
type GitSyncService interface {
	GetConfigs(ctx context.Context, uid int64) ([]*dto.GitSyncConfigDTO, error)
	GetConfig(ctx context.Context, uid int64, vaultID int64) (*dto.GitSyncConfigDTO, error)
	UpdateConfig(ctx context.Context, uid int64, params *dto.GitSyncConfigRequest) (*dto.GitSyncConfigDTO, error)
	DeleteConfig(ctx context.Context, uid int64, id int64) error
	Validate(ctx context.Context, params *dto.GitSyncValidateRequest) error
	ExecuteSync(ctx context.Context, uid int64, id int64) error
	CleanWorkspace(ctx context.Context, uid int64, configID int64) error
	ListHistory(ctx context.Context, uid int64, configID int64, pager *pkgapp.Pager) ([]*dto.GitSyncHistoryDTO, int64, error)
	NotifyUpdated(uid int64, vaultID int64)
	Shutdown(ctx context.Context) error
}

// gitSyncEnabledCacheTTL is the max time a "no enabled git sync config for this vault" cache
// entry is trusted before being re-verified against the DB, as a safety net alongside
// explicit invalidation on config write (UpdateConfig/DeleteConfig).
// gitSyncEnabledCacheTTL 是"该 vault 当前没有启用的 git 同步配置"缓存条目在被重新校验前的
// 最长信任时间，作为配置写入（UpdateConfig/DeleteConfig）时显式失效之外的兜底保险。
const gitSyncEnabledCacheTTL = 60 * time.Second

// gitSyncEnabledCacheKey identifies a (uid, vaultID) pair for the enabled-config cache.
// gitSyncEnabledCacheKey 标识 enabled-config 缓存中的 (uid, vaultID) 组合。
type gitSyncEnabledCacheKey struct {
	uid     int64
	vaultID int64
}

// gitSyncEnabledCacheEntry caches whether a vault currently has any enabled git sync config.
// gitSyncEnabledCacheEntry 缓存某个 vault 当前是否存在启用中的 git 同步配置。
type gitSyncEnabledCacheEntry struct {
	enabled  bool
	cachedAt time.Time
}

type gitSyncService struct {
	repo          domain.GitSyncRepository
	noteRepo      domain.NoteRepository
	folderRepo    domain.FolderRepository
	fileRepo      domain.FileRepository
	vaultRepo     domain.VaultRepository
	settingRepo   domain.SettingRepository
	gitConf       *appconfig.GitConfig
	logger        *zap.Logger
	mu            sync.Mutex
	running       map[int64]runningGitSyncTask // configID -> active run handle
	taskLocks     map[int64]*sync.Mutex        // configID -> per-config workspace serialization lock
	timers        map[int64]*time.Timer        // configID -> timer
	stopped       bool
	nextRunToken  atomic.Uint64
	workspaceRoot string // optional override for tests; defaults to storage/git_workspace
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	// enabledCache caches, per (uid, vaultID), whether NotifyUpdated found any enabled git
	// sync config on its last DB lookup, so writes to vaults without git sync configured
	// (the common case) skip the ListByVaultID query entirely.
	// enabledCache 按 (uid, vaultID) 缓存 NotifyUpdated 上次查库时是否找到启用的 git 同步配置，
	// 使未配置 git 同步的 vault（常见情况）的写入完全跳过 ListByVaultID 查询。
	enabledCache sync.Map    // gitSyncEnabledCacheKey -> *gitSyncEnabledCacheEntry
	gcTimer      *time.Timer // Timer for delayed GC // 延迟 GC 定时器
	gcMu         sync.Mutex  // Mutex for gcTimer // 保护 gcTimer 的互斥锁
}

// NewGitSyncService creates a GitSyncService instance
// NewGitSyncService 创建 GitSyncService 实例
func NewGitSyncService(repo domain.GitSyncRepository, noteRepo domain.NoteRepository, folderRepo domain.FolderRepository, fileRepo domain.FileRepository, vaultRepo domain.VaultRepository, settingRepo domain.SettingRepository, gitConf *appconfig.GitConfig, logger *zap.Logger) GitSyncService {
	if logger == nil {
		logger = zap.NewNop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &gitSyncService{
		repo:        repo,
		noteRepo:    noteRepo,
		folderRepo:  folderRepo,
		fileRepo:    fileRepo,
		vaultRepo:   vaultRepo,
		settingRepo: settingRepo,
		gitConf:     gitConf,
		logger:      logger,
		running:     make(map[int64]runningGitSyncTask),
		taskLocks:   make(map[int64]*sync.Mutex),
		timers:      make(map[int64]*time.Timer),
		ctx:         ctx,
		cancel:      cancel,
	}
}

func (s *gitSyncService) getTaskLock(configID int64) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taskLocks == nil {
		s.taskLocks = make(map[int64]*sync.Mutex)
	}
	lock, ok := s.taskLocks[configID]
	if !ok {
		lock = &sync.Mutex{}
		s.taskLocks[configID] = lock
	}
	return lock
}

func (s *gitSyncService) cancelConfigTaskAndTimer(configID int64) {
	s.mu.Lock()
	if old, ok := s.running[configID]; ok {
		old.cancel()
		delete(s.running, configID)
	}
	if timer, ok := s.timers[configID]; ok {
		timer.Stop()
		delete(s.timers, configID)
	}
	s.mu.Unlock()
}

func (s *gitSyncService) domainToDTO(conf *domain.GitSyncConfig) *dto.GitSyncConfigDTO {
	if conf == nil {
		return nil
	}
	res := &dto.GitSyncConfigDTO{
		ID:              conf.ID,
		UID:             conf.UID,
		RepoURL:         conf.RepoURL,
		Username:        conf.Username,
		Password:        "", // Do not expose Git password to frontend / 不回显 Git 密码给前端
		Branch:          conf.Branch,
		IsEnabled:       conf.IsEnabled,
		Delay:           conf.Delay,
		RetentionDays:   conf.RetentionDays,
		LastStatus:      conf.LastStatus,
		LastMessage:     conf.LastMessage,
		IncludeConfig:   conf.IncludeConfig,
		ConfigSyncRules: conf.ConfigSyncRules,
		CreatedAt:       timex.Time(conf.CreatedAt),
		UpdatedAt:       timex.Time(conf.UpdatedAt),
	}
	if conf.LastSyncTime != nil {
		res.LastSyncTime = timex.Time(*conf.LastSyncTime)
	}

	// Fetch vault name if possible
	if conf.VaultID > 0 {
		v, err := s.vaultRepo.GetByID(context.Background(), conf.VaultID, conf.UID)
		if err == nil {
			res.Vault = v.Name
		}
	}

	return res
}

func (s *gitSyncService) GetConfigs(ctx context.Context, uid int64) ([]*dto.GitSyncConfigDTO, error) {
	configs, err := s.repo.List(ctx, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	var res []*dto.GitSyncConfigDTO
	for _, c := range configs {
		res = append(res, s.domainToDTO(c))
	}
	return res, nil
}

func (s *gitSyncService) GetConfig(ctx context.Context, uid int64, vaultID int64) (*dto.GitSyncConfigDTO, error) {
	conf, err := s.repo.GetByVaultID(ctx, vaultID, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if conf == nil {
		return nil, code.ErrorVaultNotFound
	}
	return s.domainToDTO(conf), nil
}

func (s *gitSyncService) UpdateConfig(ctx context.Context, uid int64, params *dto.GitSyncConfigRequest) (*dto.GitSyncConfigDTO, error) {
	// Validate Repository URL security and format
	// 验证仓库 URL 的安全性和格式
	if err := s.validateRepoURL(params.RepoURL); err != nil {
		return nil, err
	}

	var conf *domain.GitSyncConfig
	var err error

	if params.ID > 0 {
		conf, err = s.repo.GetByID(ctx, params.ID, uid)
		if err != nil {
			return nil, code.ErrorDBQuery.WithDetails(err.Error())
		}
		if conf == nil {
			return nil, code.ErrorGitSyncNotFound
		}
	} else {
		conf = &domain.GitSyncConfig{
			UID: uid,
		}
	}

	oldVaultID := conf.VaultID

	if params.Vault != "" {
		v, err := s.vaultRepo.GetByName(ctx, params.Vault, uid)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, code.ErrorVaultNotFound
			}
			return nil, code.ErrorDBQuery.WithDetails(err.Error())
		}
		conf.VaultID = v.ID
	}

	conf.RepoURL = params.RepoURL
	conf.Username = params.Username
	// When editing an existing config, preserve the stored password/token if the client
	// omits Password (domainToDTO masks password on read).
	// 编辑已有配置时，如果前端未回填密码/Token（读取接口已脱敏），保留数据库中已存的密码。
	if params.ID == 0 || params.Password != "" {
		conf.Password = params.Password
	}
	conf.Branch = params.Branch
	if conf.Branch == "" {
		conf.Branch = "main"
	}
	conf.IsEnabled = params.IsEnabled
	conf.Delay = params.Delay
	conf.RetentionDays = params.RetentionDays
	conf.IncludeConfig = params.IncludeConfig
	conf.ConfigSyncRules = params.ConfigSyncRules

	saved, err := s.repo.Save(ctx, conf, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// 使 NotifyUpdated 的 enabled-config 缓存失效，让下一次调用立即感知最新的启用状态
	// Invalidate NotifyUpdated's enabled-config cache so the next call sees the latest enabled state immediately
	s.invalidateEnabledCache(uid, oldVaultID)
	s.invalidateEnabledCache(uid, saved.VaultID)

	return s.domainToDTO(saved), nil
}

func (s *gitSyncService) DeleteConfig(ctx context.Context, uid int64, id int64) error {
	// 1. Verification identity // 1. 验证身份
	conf, err := s.repo.GetByID(ctx, id, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if conf == nil {
		return code.ErrorGitSyncNotFound
	}

	s.cancelConfigTaskAndTimer(id)

	err = s.repo.Delete(ctx, id, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}

	// 使 NotifyUpdated 的 enabled-config 缓存失效，让下一次调用立即感知配置已被删除
	// Invalidate NotifyUpdated's enabled-config cache so the next call immediately sees the config is gone
	s.invalidateEnabledCache(uid, conf.VaultID)

	return nil
}

func (s *gitSyncService) Validate(ctx context.Context, params *dto.GitSyncValidateRequest) error {
	// Validate Repository URL security and format
	// 验证仓库 URL 的安全性和格式
	if err := s.validateRepoURL(params.RepoURL); err != nil {
		return err
	}

	branch := params.Branch
	if branch == "" {
		branch = "main"
	}

	username := params.Username
	password := params.Password
	if params.ID > 0 && password == "" {
		uid := params.UID
		if uid <= 0 {
			uid = gitSyncUIDFromContext(ctx)
		}
		if uid > 0 && s.repo != nil {
			existing, err := s.repo.GetByID(ctx, params.ID, uid)
			if err != nil {
				return code.ErrorDBQuery.WithDetails(err.Error())
			}
			if existing == nil {
				return code.ErrorGitSyncNotFound
			}
			password = existing.Password
		}
	}

	auth := buildGitAuth(username, password)

	// Try LsRemote to validate credentials and repo visibility
	rem := git.NewRemote(nil, &config.RemoteConfig{
		Name: "origin",
		URLs: []string{params.RepoURL},
	})

	refs, err := rem.ListContext(ctx, &git.ListOptions{
		Auth: auth,
	})
	if err != nil {
		if errors.Is(err, transport.ErrEmptyRemoteRepository) {
			// Remote is empty, validation success
			return nil
		}
		return code.ErrorGitSyncValidateFailed.WithDetails(err.Error())
	}

	// Check if branch exists
	branchRef := plumbing.NewBranchReferenceName(branch)
	found := false
	for _, ref := range refs {
		if ref.Name() == branchRef || ref.Name() == plumbing.HEAD {
			found = true
			break
		}
	}

	if !found {
		return code.ErrorGitSyncValidateFailed.WithDetails("Branch not found in remote")
	}

	return nil
}

func buildGitAuth(username, password string) transport.AuthMethod {
	if username == "" && password == "" {
		return nil
	}
	return &githttp.BasicAuth{
		Username: username,
		Password: password,
	}
}

func (s *gitSyncService) validateRepoURL(rawURL string) error {
	return validateRepoURLWithConfig(rawURL, s.gitConf)
}

// validateRepoURL validates git repository URL format and protocols to prevent file:// and SSRF
// validateRepoURL 校验 git 仓库 URL 格式和协议，防止 file:// 及 SSRF 漏洞
func validateRepoURL(rawURL string) error {
	return validateRepoURLWithConfig(rawURL, nil)
}

// validateRepoURLWithConfig validates git repository URL format, protocol, and SSRF policy
// taking into account optional AllowPrivateNetwork and AllowedHosts settings.
func validateRepoURLWithConfig(rawURL string, cfg *appconfig.GitConfig) error {
	if rawURL == "" {
		return code.ErrorGitSyncValidateFailed.WithDetails("repository URL is empty")
	}

	// 1. Check if it is scp-like SSH format (e.g., git@github.com:org/repo.git)
	// 1. 检查是否为 scp-like SSH 格式 (例如 git@github.com:org/repo.git)
	if strings.Contains(rawURL, "@") && strings.Contains(rawURL, ":") && !strings.Contains(rawURL, "://") {
		return nil
	}

	// 2. Parse URL standard way
	// 2. 使用标准方式解析 URL
	u, err := url.Parse(rawURL)
	if err != nil {
		return code.ErrorGitSyncValidateFailed.WithDetails("invalid repository URL format")
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme == "" {
		return code.ErrorGitSyncValidateFailed.WithDetails("repository URL must specify protocol (e.g., https/ssh)")
	}

	allowedSchemes := map[string]bool{
		"http":  true,
		"https": true,
		"ssh":   true,
		"git":   true,
	}

	if !allowedSchemes[scheme] {
		return code.ErrorGitSyncValidateFailed.WithDetails("unsupported git protocol: " + scheme)
	}

	// 3. For http/https, perform SSRF protection unless explicitly permitted by config
	// 3. 对于 http/https 协议，检测是否请求了私有 IP 段以进行 SSRF 防护（按配置放行受信任内网）
	if scheme == "http" || scheme == "https" {
		host := u.Hostname()
		if host == "" {
			return code.ErrorGitSyncValidateFailed.WithDetails("invalid hostname in repository URL")
		}
		if cfg != nil && cfg.AllowPrivateNetwork {
			return nil
		}
		if cfg != nil && isHostAllowed(host, cfg.AllowedHosts) {
			return nil
		}
		if isPrivateOrLocalHost(host) {
			return code.ErrorGitSyncValidateFailed.WithDetails("private network access not allowed for repository URL")
		}
	}

	return nil
}

// isHostAllowed checks whether host matches any entry in allowedHosts.
// Supported entries: exact hostname (case-insensitive), wildcard domain (*.corp.local),
// IP address (192.168.1.10 / ::1), or CIDR range (192.168.1.0/24 / fd00::/8).
func isHostAllowed(host string, allowedHosts []string) bool {
	if len(allowedHosts) == 0 {
		return false
	}
	hostLower := strings.ToLower(strings.TrimSpace(host))
	hostIP := net.ParseIP(hostLower)

	var cidrs []*net.IPNet
	var allowedIPs []net.IP

	for _, rawEntry := range allowedHosts {
		entry := strings.ToLower(strings.TrimSpace(rawEntry))
		if entry == "" {
			continue
		}

		// CIDR match
		if strings.Contains(entry, "/") {
			if _, ipNet, err := net.ParseCIDR(entry); err == nil {
				cidrs = append(cidrs, ipNet)
				if hostIP != nil && ipNet.Contains(hostIP) {
					return true
				}
			}
			continue
		}

		// Strip optional host:port for non-IPv6 entries (or bracketed [ipv6]:port)
		if strings.HasPrefix(entry, "[") {
			if h, _, err := net.SplitHostPort(entry); err == nil {
				entry = h
			} else {
				entry = strings.Trim(entry, "[]")
			}
		} else if strings.Count(entry, ":") == 1 {
			if h, _, err := net.SplitHostPort(entry); err == nil {
				entry = h
			}
		}

		// Exact IP match
		if entryIP := net.ParseIP(entry); entryIP != nil {
			allowedIPs = append(allowedIPs, entryIP)
			if hostIP != nil && hostIP.Equal(entryIP) {
				return true
			}
			continue
		}

		// Wildcard domain suffix match (e.g. *.internal.corp)
		if strings.HasPrefix(entry, "*.") {
			suffix := entry[1:] // ".internal.corp"
			if len(hostLower) > len(suffix) && strings.HasSuffix(hostLower, suffix) {
				return true
			}
			continue
		}

		// Exact hostname match
		if hostLower == entry {
			return true
		}
	}

	// If host is a domain name and IP/CIDR allowlist entries were configured,
	// allow it if every resolved private IP is covered by the IP/CIDR allowlist.
	if hostIP == nil && (len(cidrs) > 0 || len(allowedIPs) > 0) {
		ips, err := net.LookupIP(hostLower)
		if err != nil || len(ips) == 0 {
			return false
		}
		for _, ip := range ips {
			if !isPrivateOrLocalIP(ip) {
				continue
			}
			matched := false
			for _, ipNet := range cidrs {
				if ipNet.Contains(ip) {
					matched = true
					break
				}
			}
			if !matched {
				for _, aip := range allowedIPs {
					if aip.Equal(ip) {
						matched = true
						break
					}
				}
			}
			if !matched {
				return false
			}
		}
		return true
	}

	return false
}

// isPrivateOrLocalHost checks if hostname resolves to loopback or private ranges
// isPrivateOrLocalHost 检查主机名是否解析为回环或私有 IP 网段
func isPrivateOrLocalHost(host string) bool {
	if strings.ToLower(host) == "localhost" {
		return true
	}

	if ip := net.ParseIP(host); ip != nil {
		return isPrivateOrLocalIP(ip)
	}

	ips, err := net.LookupIP(host)
	if err != nil {
		return false
	}

	for _, ip := range ips {
		if isPrivateOrLocalIP(ip) {
			return true
		}
	}
	return false
}

// isPrivateOrLocalIP checks if net.IP is loopback, link-local, or private
// isPrivateOrLocalIP 检查 net.IP 是否属于回环、链路本地或私网 IP
func isPrivateOrLocalIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}

	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 10 ||
			(ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31) ||
			(ip4[0] == 192 && ip4[1] == 168)
	}

	if ip6 := ip.To16(); ip6 != nil {
		return (ip6[0] & 0xfe) == 0xfc
	}
	return false
}

func (s *gitSyncService) ExecuteSync(ctx context.Context, uid int64, id int64) error {
	conf, err := s.repo.GetByID(ctx, id, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if conf == nil {
		return code.ErrorGitSyncNotFound
	}

	// Strategy: For sync/mirror sync, directly cancel the old task and start a new one.
	// Per-configID serialization mutex ensures the old run exits before the new run touches the workspace.
	// 策略：同步/镜像同步取消旧任务，并通过按 configID 的互斥锁保证旧任务彻底退出后才开始新一轮同步。
	s.mu.Lock()
	if s.stopped || s.ctx.Err() != nil {
		s.mu.Unlock()
		return s.ctx.Err()
	}
	if s.running == nil {
		s.running = make(map[int64]runningGitSyncTask)
	}
	if old, running := s.running[id]; running {
		s.logger.Info("Cancelling existing Git sync task to start a newer one", zap.Int64("uid", uid), zap.Int64("configId", id))
		old.cancel()
		delete(s.running, id)
	}

	// Create context for new task
	// 为新任务创建 context
	taskCtx, taskCancel := context.WithCancel(s.ctx)
	runToken := s.nextRunToken.Add(1)
	s.running[id] = runningGitSyncTask{
		token:  runToken,
		cancel: taskCancel,
	}
	s.wg.Add(1)
	s.mu.Unlock()

	taskMu := s.getTaskLock(id)
	// Run in background
	safego.Go(s.logger, func() {
		defer func() {
			s.mu.Lock()
			if cur, ok := s.running[id]; ok && cur.token == runToken {
				delete(s.running, id)
			}
			s.mu.Unlock()
			taskCancel()
			s.wg.Done()
		}()

		// Serialize execution per configID so old cancelled goroutine finishes cleanly before new run starts.
		taskMu.Lock()
		defer taskMu.Unlock()

		// If this run was superseded or service shut down while waiting on the lock, abort cleanly.
		if taskCtx.Err() != nil {
			return
		}

		// Reload latest config snapshot after acquiring lock so we see updated LastSyncTime / settings.
		runConf := conf
		if latest, getErr := s.repo.GetByID(taskCtx, id, uid); getErr == nil && latest != nil {
			runConf = latest
		}

		s.syncTask(taskCtx, runConf)
	})

	return nil
}

func (s *gitSyncService) CleanWorkspace(ctx context.Context, uid int64, configID int64) error {
	if configID > 0 {
		// 1. Verify config ownership // 1. 验证配置归属
		conf, err := s.repo.GetByID(ctx, configID, uid)
		if err != nil {
			return code.ErrorDBQuery.WithDetails(err.Error())
		}
		if conf == nil {
			return code.ErrorGitSyncNotFound
		}

		// Cancel any active sync task/timer and wait for its workspace lock to release before cleaning.
		// 先取消运行中任务和定时器，等待工作区互斥锁释放后再重置 DB 和删除目录。
		s.cancelConfigTaskAndTimer(configID)
		taskMu := s.getTaskLock(configID)
		taskMu.Lock()
		defer taskMu.Unlock()

		// Re-fetch after acquiring lock to avoid overwriting concurrently modified config fields
		if latest, getErr := s.repo.GetByID(ctx, configID, uid); getErr == nil && latest != nil {
			conf = latest
		}

		conf.LastSyncTime = nil
		conf.LastStatus = domain.GitSyncStatusIdle
		conf.LastMessage = ""

		_, err = s.repo.Save(ctx, conf, uid)
		if err != nil {
			return code.ErrorDBQuery.WithDetails(err.Error())
		}

		// 2. Delete History // 2. 删除历史记录
		_ = s.repo.DeleteHistory(ctx, uid, configID)

		// 3. Remove physical workspace // 3. 删除物理工作区
		path := s.getWorkspacePath(uid, configID)
		err = os.RemoveAll(path)
		if err != nil {
			s.logger.Warn("Failed to cleanup physical workspace", zap.String("path", path), zap.Error(err))
		}
	} else {
		// 1. List user's configs, cancel all running tasks, and lock them in deterministic ID order
		configs, err := s.repo.List(ctx, uid)
		if err != nil {
			return code.ErrorDBQuery.WithDetails(err.Error())
		}

		configIDs := make([]int64, 0, len(configs))
		for _, conf := range configs {
			configIDs = append(configIDs, conf.ID)
			s.cancelConfigTaskAndTimer(conf.ID)
		}
		sort.Slice(configIDs, func(i, j int) bool { return configIDs[i] < configIDs[j] })

		acquiredLocks := make([]*sync.Mutex, 0, len(configIDs))
		for _, cid := range configIDs {
			lk := s.getTaskLock(cid)
			lk.Lock()
			acquiredLocks = append(acquiredLocks, lk)
		}
		defer func() {
			for i := len(acquiredLocks) - 1; i >= 0; i-- {
				acquiredLocks[i].Unlock()
			}
		}()

		for _, conf := range configs {
			conf.LastSyncTime = nil
			conf.LastStatus = domain.GitSyncStatusIdle
			conf.LastMessage = ""
			_, _ = s.repo.Save(ctx, conf, uid)
		}

		// 2. Delete All History for user // 2. 删除用户的所有历史记录
		_ = s.repo.DeleteHistory(ctx, uid, 0)

		// 3. Remove all physical workspaces for user // 3. 删除用户的所有物理工作区
		path := s.getUserWorkspacePath(uid)
		err = os.RemoveAll(path)
		if err != nil {
			s.logger.Warn("Failed to cleanup user workspaces", zap.String("path", path), zap.Error(err))
		}
	}

	return nil
}

func (s *gitSyncService) ListHistory(ctx context.Context, uid int64, configID int64, pager *pkgapp.Pager) ([]*dto.GitSyncHistoryDTO, int64, error) {
	histories, count, err := s.repo.ListHistory(ctx, uid, configID, pager.Page, pager.PageSize)
	if err != nil {
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}
	var res []*dto.GitSyncHistoryDTO
	for _, h := range histories {
		res = append(res, s.historyToDTO(h))
	}
	return res, count, nil
}

func (s *gitSyncService) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	if s.cancel != nil {
		s.cancel()
	}
	for _, run := range s.running {
		run.cancel()
	}
	for _, timer := range s.timers {
		timer.Stop()
	}
	s.timers = make(map[int64]*time.Timer)
	s.mu.Unlock()

	s.gcMu.Lock()
	if s.gcTimer != nil {
		s.gcTimer.Stop()
	}
	s.gcMu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Internal methods // 内部方法

func (s *gitSyncService) historyToDTO(h *domain.GitSyncHistory) *dto.GitSyncHistoryDTO {
	if h == nil {
		return nil
	}
	return &dto.GitSyncHistoryDTO{
		ID:        h.ID,
		ConfigID:  h.ConfigID,
		StartTime: timex.Time(h.StartTime),
		EndTime:   timex.Time(h.EndTime),
		Status:    h.Status,
		Message:   h.Message,
		CreatedAt: timex.Time(h.CreatedAt),
	}
}

func (s *gitSyncService) getWorkspacePath(uid, configID int64) string {
	return filepath.Join(s.getUserWorkspacePath(uid), fmt.Sprintf("%d", configID))
}

func (s *gitSyncService) getUserWorkspacePath(uid int64) string {
	root := s.workspaceRoot
	if root == "" {
		root = filepath.Join("storage", "git_workspace")
	}
	return filepath.Join(root, fmt.Sprintf("%d", uid))
}

func (s *gitSyncService) syncTask(ctx context.Context, conf *domain.GitSyncConfig) {
	startTime := time.Now()
	s.logger.Info("Starting Git sync task", zap.Int64("configId", conf.ID), zap.Int64("uid", conf.UID))

	// Record status before running to recover if there are no changes
	// 记录运行前的状态，以便无变更时恢复
	prevStatus := conf.LastStatus

	// Update Config Status to Running
	conf.LastStatus = domain.GitSyncStatusRunning
	_, _ = s.repo.Save(ctx, conf, conf.UID)

	syncStart, err := s.doSync(ctx, conf)

	// No changes: restore original status, trigger Save only to update updated_at
	// Without writing history, without changing last_sync_time / last_status / last_message
	// 无变更：恢复原始状态，只触发 Save 更新 updated_at
	// 不写 history，不改 last_sync_time / last_status / last_message
	if errors.Is(err, errNoChanges) {
		s.logger.Info("No changes found, skipping history and status update", zap.Int64("configId", conf.ID))
		conf.LastStatus = prevStatus
		_, _ = s.repo.Save(context.Background(), conf, conf.UID)
		return
	}

	endTime := time.Now()
	var finalStatus int64
	var message string

	if ctx.Err() != nil {
		finalStatus = domain.GitSyncStatusShutdown
		message = "Sync stopped by system shutdown"
		if err != nil {
			message += ": " + err.Error()
		}
	} else if err != nil {
		s.logger.Error("Git sync task failed", zap.Int64("configId", conf.ID), zap.Error(err))
		finalStatus = domain.GitSyncStatusFailed
		message = err.Error()
	} else {
		s.logger.Info("Git sync task success", zap.Int64("configId", conf.ID))
		finalStatus = domain.GitSyncStatusSuccess
		message = "Sync completed at " + endTime.Format("2006-01-02 15:04:05")
		// Record the snapshot timestamp captured BEFORE DB export (not endTime), so any writes
		// arriving during mirroring/commit/push are never skipped on the next incremental sync.
		// 回写导出 DB 之前捕获的快照时间 syncStart（而非 endTime），避免同步窗口期内的变更被永久跳过。
		watermark := syncStart
		if watermark.IsZero() {
			watermark = startTime
		}
		conf.LastSyncTime = &watermark
	}

	// Update Config Final Status
	conf.LastStatus = finalStatus
	conf.LastMessage = message
	_, _ = s.repo.Save(context.Background(), conf, conf.UID)

	// Create History Record
	h := &domain.GitSyncHistory{
		ConfigID:  conf.ID,
		UID:       conf.UID,
		StartTime: startTime,
		EndTime:   endTime,
		Status:    finalStatus,
		Message:   message,
	}
	_, _ = s.repo.CreateHistory(context.Background(), h, conf.UID)

	// Automatically clean up expired history records
	// 自动清理过期历史记录
	if conf.RetentionDays != 0 {
		var cutoffTime time.Time
		if conf.RetentionDays == -1 {
			// -1 means retain only the current latest record
			// -1 表示仅保留当前最新的一条记录
			cutoffTime = startTime
		} else if conf.RetentionDays > 0 {
			// > 0 means clean up records exceeding specified days
			// > 0 表示清理超过指定天数的记录
			cutoffTime = time.Now().AddDate(0, 0, -int(conf.RetentionDays))
		}

		if !cutoffTime.IsZero() {
			if err := s.repo.DeleteOldHistory(context.Background(), conf.UID, conf.ID, cutoffTime); err != nil {
				s.logger.Error("Failed to delete old git sync history", zap.Error(err), zap.Int64("configId", conf.ID))
			}
		}
	}

	// Schedule delayed memory release after task completion (addressing Issue #113)
	// Return virtual memory to OS 30 minutes after high-pressure sync ends to avoid frequent operations
	// 任务结束后调度延迟内存释放 (针对 Issue #113)
	// 高压同步结束后 30 分钟再归还虚拟内存给操作系统，避免频繁操作
	s.scheduleGC()
}

// scheduleGC schedules a delayed GC and FreeOSMemory call (debounced)
// scheduleGC 调度一个延迟的 GC 和内存释放操作（防抖）
func (s *gitSyncService) scheduleGC() {
	s.gcMu.Lock()
	defer s.gcMu.Unlock()

	if s.gcTimer != nil {
		s.gcTimer.Stop()
	}

	s.gcTimer = time.AfterFunc(30*time.Minute, func() {
		s.logger.Info("Triggering delayed background GC and memory release to OS")
		runtime.GC()
		debug.FreeOSMemory()
	})
}

func isNonFastForwardErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, git.ErrNonFastForwardUpdate) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "non-fast-forward") || strings.Contains(msg, "non fast-forward")
}

// openOrInitWorkspaceRepo opens an existing local workspace repo (syncing its remote URL and branch)
// or clones/initializes a fresh workspace repo if none exists or the existing one is corrupted.
func (s *gitSyncService) openOrInitWorkspaceRepo(
	ctx context.Context,
	conf *domain.GitSyncConfig,
	wsPath string,
	branch string,
	branchRef plumbing.ReferenceName,
	auth transport.AuthMethod,
) (*git.Repository, bool, error) {
	cloneOrInit := func() (*git.Repository, error) {
		s.logger.Info("Initializing local git repo", zap.String("path", wsPath), zap.String("branch", branch))
		_ = os.RemoveAll(wsPath)
		r, err := git.PlainCloneContext(ctx, wsPath, false, &git.CloneOptions{
			URL:           conf.RepoURL,
			Auth:          auth,
			ReferenceName: branchRef,
			SingleBranch:  true,
			Tags:          git.NoTags,
		})
		if err != nil {
			if errors.Is(err, transport.ErrEmptyRemoteRepository) || errors.Is(err, plumbing.ErrReferenceNotFound) {
				s.logger.Info("Remote repository is empty or target branch missing, initializing locally",
					zap.String("path", wsPath),
					zap.String("branch", branch))
				_ = os.RemoveAll(wsPath)
				r, err = git.PlainInit(wsPath, false)
				if err != nil {
					return nil, fmt.Errorf("git init failed: %w", err)
				}
				if _, err = r.CreateRemote(&config.RemoteConfig{
					Name: "origin",
					URLs: []string{conf.RepoURL},
				}); err != nil {
					return nil, fmt.Errorf("create remote failed: %w", err)
				}
				// Explicitly point HEAD to conf.Branch so the initial commit and push target the configured branch.
				if err := r.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branchRef)); err != nil {
					return nil, fmt.Errorf("set HEAD branch failed: %w", err)
				}
				return r, nil
			}
			return nil, fmt.Errorf("git clone failed: %w", err)
		}
		return r, nil
	}

	if _, err := os.Stat(filepath.Join(wsPath, ".git")); os.IsNotExist(err) {
		r, err := cloneOrInit()
		return r, true, err
	}

	r, err := git.PlainOpen(wsPath)
	if err != nil {
		s.logger.Warn("Failed to open existing git workspace, re-initializing", zap.String("path", wsPath), zap.Error(err))
		r, err = cloneOrInit()
		return r, true, err
	}

	// Ensure origin remote URL matches current config
	if err := s.ensureOriginRemoteURL(r, conf.RepoURL); err != nil {
		return nil, false, err
	}

	// Ensure workspace HEAD is on conf.Branch
	branchSwitched, err := s.ensureTargetBranch(ctx, r, branch, branchRef, auth)
	if err != nil {
		return nil, false, err
	}

	return r, branchSwitched, nil
}

func (s *gitSyncService) ensureOriginRemoteURL(r *git.Repository, repoURL string) error {
	rem, err := r.Remote("origin")
	if err != nil {
		if errors.Is(err, git.ErrRemoteNotFound) {
			_, err = r.CreateRemote(&config.RemoteConfig{
				Name: "origin",
				URLs: []string{repoURL},
			})
			if err != nil {
				return fmt.Errorf("create origin remote failed: %w", err)
			}
			return nil
		}
		return fmt.Errorf("inspect origin remote failed: %w", err)
	}

	urls := rem.Config().URLs
	if len(urls) > 0 && urls[0] == repoURL {
		return nil
	}

	s.logger.Info("Updating origin remote URL in existing workspace", zap.String("newUrl", repoURL))
	if err := r.DeleteRemote("origin"); err != nil {
		return fmt.Errorf("delete old origin remote failed: %w", err)
	}
	if _, err := r.CreateRemote(&config.RemoteConfig{
		Name: "origin",
		URLs: []string{repoURL},
	}); err != nil {
		return fmt.Errorf("recreate origin remote failed: %w", err)
	}
	return nil
}

func (s *gitSyncService) ensureTargetBranch(
	ctx context.Context,
	r *git.Repository,
	branch string,
	branchRef plumbing.ReferenceName,
	auth transport.AuthMethod,
) (bool, error) {
	head, err := r.Head()
	if err != nil {
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			// Unborn HEAD (empty local repo): make sure symbolic HEAD points to conf.Branch
			if setErr := r.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branchRef)); setErr != nil {
				return false, fmt.Errorf("set unborn HEAD branch failed: %w", setErr)
			}
			return false, nil
		}
		return false, fmt.Errorf("read HEAD failed: %w", err)
	}

	if head.Name() == branchRef {
		return false, nil
	}

	s.logger.Info("Switching workspace branch to match config",
		zap.String("from", head.Name().Short()),
		zap.String("to", branch))

	wt, err := r.Worktree()
	if err != nil {
		return false, err
	}

	// If the local branch already exists, switch to it directly.
	if _, refErr := r.Reference(branchRef, true); refErr == nil {
		if err := wt.Checkout(&git.CheckoutOptions{
			Branch: branchRef,
			Force:  true,
		}); err != nil {
			return false, fmt.Errorf("checkout branch %s failed: %w", branch, err)
		}
		return true, nil
	}

	// Try fetching target branch from remote first.
	remoteTrackingRef := plumbing.NewRemoteReferenceName("origin", branch)
	fetchErr := r.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin",
		Auth:       auth,
		RefSpecs: []config.RefSpec{
			config.RefSpec(fmt.Sprintf("+%s:%s", branchRef, remoteTrackingRef)),
		},
		Force: true,
		Tags:  git.NoTags,
	})
	if fetchErr == nil || errors.Is(fetchErr, git.NoErrAlreadyUpToDate) {
		if remoteRef, refErr := r.Reference(remoteTrackingRef, true); refErr == nil {
			if err := wt.Checkout(&git.CheckoutOptions{
				Hash:   remoteRef.Hash(),
				Branch: branchRef,
				Create: true,
				Force:  true,
			}); err != nil {
				return false, fmt.Errorf("checkout fetched branch %s failed: %w", branch, err)
			}
			return true, nil
		}
	}

	// Remote does not have the target branch yet; create local branch from current HEAD.
	if err := wt.Checkout(&git.CheckoutOptions{
		Branch: branchRef,
		Create: true,
		Force:  true,
	}); err != nil {
		return false, fmt.Errorf("create branch %s failed: %w", branch, err)
	}
	return true, nil
}

// resetWorkspaceToRemote self-heals a diverged/dirty workspace by fetching the remote target
// branch baseline and hard-resetting the local branch + worktree to match it.
func (s *gitSyncService) resetWorkspaceToRemote(
	ctx context.Context,
	r *git.Repository,
	wt *git.Worktree,
	branch string,
	branchRef plumbing.ReferenceName,
	auth transport.AuthMethod,
) error {
	remoteTrackingRef := plumbing.NewRemoteReferenceName("origin", branch)
	fetchErr := r.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin",
		Auth:       auth,
		RefSpecs: []config.RefSpec{
			config.RefSpec(fmt.Sprintf("+%s:%s", branchRef, remoteTrackingRef)),
		},
		Force: true,
		Tags:  git.NoTags,
	})
	if fetchErr != nil && !errors.Is(fetchErr, git.NoErrAlreadyUpToDate) {
		if errors.Is(fetchErr, transport.ErrEmptyRemoteRepository) || errors.Is(fetchErr, plumbing.ErrReferenceNotFound) {
			// Remote branch doesn't exist yet; nothing to reset to.
			return nil
		}
		return fmt.Errorf("git fetch for reset failed: %w", fetchErr)
	}

	remoteRef, err := r.Reference(remoteTrackingRef, true)
	if err != nil {
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			return nil
		}
		return fmt.Errorf("resolve remote tracking ref failed: %w", err)
	}

	if err := r.Storer.SetReference(plumbing.NewHashReference(branchRef, remoteRef.Hash())); err != nil {
		return fmt.Errorf("update local branch ref failed: %w", err)
	}
	if err := r.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branchRef)); err != nil {
		return fmt.Errorf("update HEAD ref failed: %w", err)
	}
	if err := wt.Reset(&git.ResetOptions{
		Commit: remoteRef.Hash(),
		Mode:   git.HardReset,
	}); err != nil {
		return fmt.Errorf("git hard reset failed: %w", err)
	}
	return nil
}

func (s *gitSyncService) doSync(ctx context.Context, conf *domain.GitSyncConfig) (time.Time, error) {
	wsPath := s.getWorkspacePath(conf.UID, conf.ID)
	auth := buildGitAuth(conf.Username, conf.Password)

	branch := conf.Branch
	if branch == "" {
		branch = "main"
	}
	branchRef := plumbing.NewBranchReferenceName(branch)

	// 1. Open or Init Local Repo // 1. 检查/初始化本地仓库
	r, needFullMirror, err := s.openOrInitWorkspaceRepo(ctx, conf, wsPath, branch, branchRef, auth)
	if err != nil {
		return time.Time{}, err
	}

	wt, err := r.Worktree()
	if err != nil {
		return time.Time{}, err
	}

	// 2. Pull latest (with automatic self-healing on non-fast-forward / dirty workspace)
	// 2. 拉取最新变更（遇到 non-fast-forward 或脏工作区时自动 Fetch + HardReset 自愈）
	s.logger.Info("Pulling latest changes", zap.Int64("configId", conf.ID), zap.String("branch", branch))
	err = wt.PullContext(ctx, &git.PullOptions{
		RemoteName:    "origin",
		Auth:          auth,
		ReferenceName: branchRef,
		SingleBranch:  true,
		Force:         true,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		if errors.Is(err, transport.ErrEmptyRemoteRepository) || errors.Is(err, git.ErrRemoteNotFound) || errors.Is(err, plumbing.ErrReferenceNotFound) {
			s.logger.Info("Remote is empty or branch not found, skipping pull", zap.Int64("configId", conf.ID))
		} else if isNonFastForwardErr(err) || errors.Is(err, git.ErrUnstagedChanges) || errors.Is(err, git.ErrWorktreeNotClean) {
			s.logger.Warn("Pull failed with diverged/dirty workspace, resetting to remote baseline and re-mirroring",
				zap.Int64("configId", conf.ID),
				zap.Error(err))
			if resetErr := s.resetWorkspaceToRemote(ctx, r, wt, branch, branchRef, auth); resetErr != nil {
				return time.Time{}, fmt.Errorf("git pull failed (%v) and reset failed: %w", err, resetErr)
			}
			needFullMirror = true
		} else {
			return time.Time{}, fmt.Errorf("git pull failed: %w", err)
		}
	}

	pullUpToDate := errors.Is(err, git.NoErrAlreadyUpToDate)
	push := func(syncStart time.Time, committed bool) (time.Time, error) {
		if !committed {
			// An interrupted push leaves a clean worktree with HEAD ahead of origin.
			// 上次提交成功、推送失败时工作区仍是干净的，比较分支后再决定是否跳过。
			if !pullUpToDate {
				return syncStart, errNoChanges
			}
			head, err := r.Head()
			if err != nil {
				return time.Time{}, fmt.Errorf("resolve workspace HEAD: %w", err)
			}
			remote, err := r.Reference(plumbing.NewRemoteReferenceName("origin", branch), true)
			if err != nil {
				return time.Time{}, fmt.Errorf("resolve origin tracking branch: %w", err)
			}
			if head.Hash() == remote.Hash() {
				return syncStart, errNoChanges
			}
		}

		s.logger.Info("Pushing changes", zap.Int64("configId", conf.ID), zap.String("branch", branch))
		refSpec := config.RefSpec(fmt.Sprintf("%s:%s", branchRef, branchRef))
		err := r.PushContext(ctx, &git.PushOptions{
			RemoteName: "origin",
			Auth:       auth,
			RefSpecs:   []config.RefSpec{refSpec},
		})
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return time.Time{}, err
		}
		return syncStart, nil
	}

	mirrorAndPush := func(since *time.Time) (time.Time, error) {
		// Record snapshot timestamp BEFORE reading DB so concurrent writes during sync are never lost.
		// 在导出 DB 前记录快照时间戳，确保同步窗口期内的更新不会被下一次增量同步跳过。
		syncStart := time.Now()

		// 3. Extract DB content to Workspace // 3. 提取 DB 内容到工作区
		changed, err := s.mirrorNotesToWorkspace(ctx, conf, wsPath, since)
		if err != nil {
			return time.Time{}, fmt.Errorf("mirror to workspace failed: %w", err)
		}

		if !changed {
			return push(syncStart, false)
		}

		// 4. Commit and Push // 4. 提交并推送
		status, err := wt.Status()
		if err != nil {
			return time.Time{}, err
		}
		if status.IsClean() {
			return push(syncStart, false)
		}

		if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
			return time.Time{}, err
		}

		name := "FNS Service"
		email := "fns@email.com"
		if s.gitConf != nil {
			if s.gitConf.Name != "" {
				name = s.gitConf.Name
			}
			if s.gitConf.Email != "" {
				email = s.gitConf.Email
			}
		}

		_, err = wt.Commit("Update from Sync Service", &git.CommitOptions{
			Author: &object.Signature{
				Name:  name,
				Email: email,
				When:  time.Now(),
			},
		})
		if err != nil {
			return time.Time{}, err
		}

		return push(syncStart, true)
	}

	since := conf.LastSyncTime
	if needFullMirror {
		since = nil
	}

	syncStart, err := mirrorAndPush(since)
	if err != nil {
		if errors.Is(err, errNoChanges) {
			return syncStart, errNoChanges
		}
		if isNonFastForwardErr(err) {
			// Remote advanced concurrently or local repo had residual unpushed commits:
			// reset cleanly to remote baseline and re-export full DB state once.
			s.logger.Warn("Push failed with non-fast-forward, resetting workspace to remote baseline and retrying once",
				zap.Int64("configId", conf.ID),
				zap.Error(err))
			if resetErr := s.resetWorkspaceToRemote(ctx, r, wt, branch, branchRef, auth); resetErr != nil {
				return time.Time{}, fmt.Errorf("git push failed (%v) and reset failed: %w", err, resetErr)
			}
			syncStart, err = mirrorAndPush(nil)
			if err != nil {
				if errors.Is(err, errNoChanges) {
					return syncStart, errNoChanges
				}
				return time.Time{}, fmt.Errorf("git push failed after reset retry: %w", err)
			}
			return syncStart, nil
		}
		return time.Time{}, fmt.Errorf("git push failed: %w", err)
	}

	return syncStart, nil
}

func (s *gitSyncService) mirrorNotesToWorkspace(ctx context.Context, conf *domain.GitSyncConfig, wsPath string, lastSyncTime *time.Time) (bool, error) {
	v, err := s.vaultRepo.GetByID(ctx, conf.VaultID, conf.UID)
	if err != nil {
		return false, err
	}
	if v == nil {
		return false, fmt.Errorf("vault not found")
	}

	var ts int64
	if lastSyncTime != nil {
		ts = lastSyncTime.UnixMilli()
		s.logger.Info("Performing incremental sync to workspace", zap.Int64("configId", conf.ID), zap.Int64("sinceTs", ts))
	} else {
		s.logger.Info("Performing initial full sync to workspace (using unified incremental method)", zap.Int64("configId", conf.ID))
	}

	var actuallyChanged bool

	for offset := 0; ; offset += gitSyncBatchSize {
		notes, err := s.noteRepo.ListByUpdatedTimestampPage(ctx, ts, v.ID, conf.UID, offset, gitSyncBatchSize)
		if err != nil {
			return false, err
		}
		if len(notes) == 0 {
			break
		}

		batchChanged, err := s.processNotesBatch(notes, wsPath)
		if err != nil {
			return false, err
		}
		if batchChanged {
			actuallyChanged = true
		}

		if len(notes) < gitSyncBatchSize {
			break
		}
	}

	for offset := 0; ; offset += gitSyncBatchSize {
		files, err := s.fileRepo.ListByUpdatedTimestampPage(ctx, ts, v.ID, conf.UID, offset, gitSyncBatchSize)
		if err != nil {
			return false, err
		}
		if len(files) == 0 {
			break
		}

		batchChanged, err := s.processFilesBatch(files, conf, wsPath)
		if err != nil {
			return false, err
		}
		if batchChanged {
			actuallyChanged = true
		}

		if len(files) < gitSyncBatchSize {
			break
		}
	}

	if conf.IncludeConfig && len(conf.ConfigSyncRules) > 0 {
		settingsChanged, err := s.mirrorSettingsToWorkspace(ctx, conf, wsPath, lastSyncTime)
		if err != nil {
			return false, fmt.Errorf("mirror settings to workspace failed: %w", err)
		}
		if settingsChanged {
			actuallyChanged = true
		}
	}

	return actuallyChanged, nil
}

func (s *gitSyncService) mirrorSettingsToWorkspace(ctx context.Context, conf *domain.GitSyncConfig, wsPath string, lastSyncTime *time.Time) (bool, error) {
	v, err := s.vaultRepo.GetByID(ctx, conf.VaultID, conf.UID)
	if err != nil {
		return false, err
	}
	if v == nil {
		return false, fmt.Errorf("vault not found")
	}

	var ts int64
	if lastSyncTime != nil {
		ts = lastSyncTime.UnixMilli()
	}

	var actuallyChanged bool

	// Fetch all settings for the vault
	settings, err := s.settingRepo.ListByUpdatedTimestamp(ctx, ts, v.ID, conf.UID)
	if err != nil {
		return false, err
	}

	if len(settings) == 0 {
		return false, nil
	}

	batchChanged, err := s.processSettingsBatch(settings, conf, wsPath)
	if err != nil {
		return false, err
	}
	if batchChanged {
		actuallyChanged = true
	}

	return actuallyChanged, nil
}

// safeWorkspacePath ensures relPath resolves strictly inside wsPath and never touches .git metadata/hooks.
// safeWorkspacePath 确保 relPath 严格解析在 wsPath 目录内，且禁止写入或删除 .git 元数据/钩子目录。
func safeWorkspacePath(wsPath, relPath string) (string, error) {
	fullPath, err := util.SafeJoin(wsPath, relPath)
	if err != nil {
		return "", fmt.Errorf("unsafe workspace path %q: %w", relPath, err)
	}
	cleaned := stdpath.Clean(relPath)
	firstSeg := strings.SplitN(cleaned, "/", 2)[0]
	if strings.EqualFold(firstSeg, ".git") {
		return "", fmt.Errorf("refusing to access .git path %q", relPath)
	}
	return fullPath, nil
}

func (s *gitSyncService) processSettingsBatch(settings []*domain.Setting, conf *domain.GitSyncConfig, wsPath string) (bool, error) {
	var actuallyChanged bool

	for _, st := range settings {
		// Filter by rules
		matched := false
		for _, rule := range conf.ConfigSyncRules {
			if rule == "" {
				continue
			}
			// Prefix match for directories, exact match for files
			if st.Path == rule || (len(st.Path) > len(rule) && st.Path[:len(rule)] == rule && (rule[len(rule)-1] == '/' || st.Path[len(rule)] == '/')) {
				matched = true
				break
			}
		}

		if !matched {
			continue
		}

		fullPath, err := safeWorkspacePath(wsPath, st.Path)
		if err != nil {
			return false, err
		}

		if st.Action == domain.SettingActionDelete {
			if _, err := os.Stat(fullPath); err == nil {
				_ = os.Remove(fullPath)
				actuallyChanged = true
			}
			continue
		}

		_ = os.MkdirAll(filepath.Dir(fullPath), 0755)

		// Check if content is different before writing (use os.ReadFile to close FD immediately before WriteFile)
		if oldContent, err := os.ReadFile(fullPath); err == nil {
			if string(oldContent) == st.Content {
				continue // Skip writing if content is identical
			}
		}

		if err := os.WriteFile(fullPath, []byte(st.Content), 0644); err != nil {
			return false, fmt.Errorf("failed to write setting to workspace: %w", err)
		} else {
			actuallyChanged = true
			if st.Mtime > 0 {
				mt := time.UnixMilli(st.Mtime)
				_ = os.Chtimes(fullPath, mt, mt)
			}
		}
	}

	return actuallyChanged, nil
}

func (s *gitSyncService) processNotesBatch(notes []*domain.Note, wsPath string) (bool, error) {
	var actuallyChanged bool

	for _, n := range notes {
		targetPath := n.Path
		if filepath.Ext(targetPath) == "" {
			targetPath += ".md"
		}
		fullPath, err := safeWorkspacePath(wsPath, targetPath)
		if err != nil {
			return false, err
		}

		if n.Action == domain.NoteActionDelete {
			if _, err := os.Stat(fullPath); err == nil {
				_ = os.Remove(fullPath)
				actuallyChanged = true
			}
			continue
		}

		_ = os.MkdirAll(filepath.Dir(fullPath), 0755)

		// Check if content is different before writing (use os.ReadFile to close FD immediately before WriteFile)
		if oldContent, err := os.ReadFile(fullPath); err == nil {
			if string(oldContent) == n.Content {
				continue // Skip writing if content is identical
			}
		}

		if err := os.WriteFile(fullPath, []byte(n.Content), 0644); err != nil {
			return false, fmt.Errorf("failed to write note to workspace: %w", err)
		} else {
			actuallyChanged = true
			if n.Mtime > 0 {
				mt := time.UnixMilli(n.Mtime)
				_ = os.Chtimes(fullPath, mt, mt)
			}
		}
	}

	return actuallyChanged, nil
}

func (s *gitSyncService) processFilesBatch(files []*domain.File, conf *domain.GitSyncConfig, wsPath string) (bool, error) {
	var actuallyChanged bool

	for _, f := range files {
		fullPath, err := safeWorkspacePath(wsPath, f.Path)
		if err != nil {
			return false, err
		}

		if f.Action == domain.FileActionDelete {
			if _, err := os.Stat(fullPath); err == nil {
				_ = os.Remove(fullPath)
				actuallyChanged = true
			}
			continue
		}

		_ = os.MkdirAll(filepath.Dir(fullPath), 0755)

		// Add physical file existence check to prevent source not existing from causing copyFileIfDifferent error interruption
		// 增加物理文件存在性检查，防止 src 不存在导致 copyFileIfDifferent 报错中断
		if _, err := os.Stat(f.SavePath); os.IsNotExist(err) {
			s.logger.Warn("Attachment file not found in storage, skipping mirror for this file",
				zap.Int64("uid", conf.UID),
				zap.Int64("vaultId", conf.VaultID),
				zap.String("path", f.Path),
				zap.String("savePath", f.SavePath))
			continue
		}

		copyChanged, err := s.copyFileIfDifferent(f.SavePath, fullPath)
		if err != nil {
			return false, fmt.Errorf("failed to copy attachment to workspace: %w", err)
		} else if copyChanged {
			actuallyChanged = true
			if f.Mtime > 0 {
				mt := time.UnixMilli(f.Mtime)
				_ = os.Chtimes(fullPath, mt, mt)
			}
		}
	}

	return actuallyChanged, nil
}

func (s *gitSyncService) copyFileIfDifferent(src, dst string) (bool, error) {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return false, err
	}

	dstInfo, err := os.Stat(dst)
	if err == nil {
		if srcInfo.Size() == dstInfo.Size() {
			// Sizes match, we could do deep comparison, but for sync service
			// relying on size and potentially mtime/hash in DB is safer and faster.
			// Here we assume if size matches, it's likely same (simplification to avoid full read).
			// If we really need deep compare, we should use streaming hash.
			return false, nil
		}
	}

	// Streaming copy
	srcFile, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return false, err
	}
	defer dstFile.Close()

	_, err = io.Copy(dstFile, srcFile)
	if err != nil {
		return false, err
	}

	return true, nil
}

func (s *gitSyncService) NotifyUpdated(uid int64, vaultID int64) {
	s.logger.Debug("NotifyUpdated called", zap.Int64("uid", uid), zap.Int64("vaultID", vaultID))

	cacheKey := gitSyncEnabledCacheKey{uid: uid, vaultID: vaultID}
	if v, ok := s.enabledCache.Load(cacheKey); ok {
		entry := v.(*gitSyncEnabledCacheEntry)
		if !entry.enabled && time.Since(entry.cachedAt) < gitSyncEnabledCacheTTL {
			// 缓存命中：该 vault 近期没有启用的 git 同步配置，跳过查库
			// Cache hit: this vault had no enabled git sync config recently, skip the DB query
			return
		}
	}

	configs, err := s.repo.ListByVaultID(context.Background(), vaultID, uid)
	if err != nil {
		s.logger.Error("NotifyUpdated: failed to list configs by vaultID", zap.Int64("uid", uid), zap.Int64("vaultID", vaultID), zap.Error(err))
		return
	}

	s.logger.Debug("NotifyUpdated: found configs", zap.Int64("uid", uid), zap.Int64("vaultID", vaultID), zap.Int("count", len(configs)))

	anyEnabled := false
	for _, conf := range configs {
		if !conf.IsEnabled || conf.Delay <= 0 {
			s.logger.Debug("NotifyUpdated: skipping config", zap.Int64("configId", conf.ID), zap.Bool("isEnabled", conf.IsEnabled), zap.Int64("delay", conf.Delay))
			continue
		}
		anyEnabled = true

		s.mu.Lock()
		if timer, ok := s.timers[conf.ID]; ok {
			timer.Stop()
			s.logger.Debug("NotifyUpdated: reset existing timer", zap.Int64("configId", conf.ID))
		}

		id := conf.ID
		configUid := uid
		s.logger.Info("NotifyUpdated: scheduling delayed sync", zap.Int64("configId", id), zap.Int64("delay", conf.Delay))
		var curTimer *time.Timer
		curTimer = time.AfterFunc(time.Duration(conf.Delay)*time.Second, func() {
			s.mu.Lock()
			if s.timers[id] == curTimer {
				delete(s.timers, id)
			}
			s.mu.Unlock()

			ctx := context.Background()
			_ = s.ExecuteSync(ctx, configUid, id)
		})
		s.timers[id] = curTimer
		s.mu.Unlock()
	}

	s.enabledCache.Store(cacheKey, &gitSyncEnabledCacheEntry{enabled: anyEnabled, cachedAt: time.Now()})
}

// invalidateEnabledCache drops the cached enabled-config state for (uid, vaultID), forcing
// the next NotifyUpdated call to re-query the DB instead of trusting a stale cached value.
// invalidateEnabledCache 清除 (uid, vaultID) 缓存的 enabled-config 状态，
// 使下一次 NotifyUpdated 调用重新查库，而不是信任过期的缓存值。
func (s *gitSyncService) invalidateEnabledCache(uid, vaultID int64) {
	if vaultID <= 0 {
		return
	}
	s.enabledCache.Delete(gitSyncEnabledCacheKey{uid: uid, vaultID: vaultID})
}
