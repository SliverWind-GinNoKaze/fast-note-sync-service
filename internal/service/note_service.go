// Package service implements the business logic layer
// Package service 实现业务逻辑层
package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/keyedmutex"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"
	"github.com/haierkeys/fast-note-sync-service/pkg/timex"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

// NoteService defines the note business service interface
// NoteService 定义笔记业务服务接口
type NoteService interface {
	// Get retrieves a single note
	// Get 获取单条笔记
	Get(ctx context.Context, uid int64, params *dto.NoteGetRequest) (*dto.NoteDTO, error)

	// UpdateCheck checks if note needs updating
	// UpdateCheck 检查笔记是否需要更新
	UpdateCheck(ctx context.Context, uid int64, params *dto.NoteUpdateCheckRequest) (string, *dto.NoteDTO, error)

	// UpdateCheckWithNote is like UpdateCheck but also returns the raw domain.Note fetched
	// during the check, letting callers that immediately call ModifyOrCreate reuse it and
	// avoid a duplicate lookup.
	// UpdateCheckWithNote 与 UpdateCheck 相同，但额外返回检查过程中查到的 domain.Note，
	// 便于紧接着调用 ModifyOrCreate 的调用方复用，避免重复查询。
	UpdateCheckWithNote(ctx context.Context, uid int64, params *dto.NoteUpdateCheckRequest) (string, *domain.Note, *dto.NoteDTO, error)

	// ModifyOrCreate creates or modifies a note. existingNote is optional: pass the note
	// already fetched via UpdateCheckWithNote (for the same pathHash) to skip the internal
	// lookup; omit it (or pass nil) to look it up as before.
	// ModifyOrCreate 创建或修改笔记。existingNote 为可选参数：传入已通过 UpdateCheckWithNote
	// 查到的 note（针对同一 pathHash）可跳过内部查询；不传（或传 nil）则按原逻辑查询。
	ModifyOrCreate(ctx context.Context, uid int64, params *dto.NoteModifyOrCreateRequest, mtimeCheck bool, existingNote ...*domain.Note) (bool, *dto.NoteDTO, error)

	// Delete deletes a note
	// Delete 删除笔记
	Delete(ctx context.Context, uid int64, params *dto.NoteDeleteRequest) (*dto.NoteDTO, error)

	// Restore restores a note (from recycle bin)
	// Restore 恢复笔记（从回收站恢复）
	Restore(ctx context.Context, uid int64, params *dto.NoteRestoreRequest) (*dto.NoteDTO, error)

	// Rename renames a note
	// Rename 重命名笔记
	Rename(ctx context.Context, uid int64, params *dto.NoteRenameRequest) (*dto.NoteDTO, *dto.NoteDTO, error)

	// List retrieves note list
	// List 获取笔记列表
	List(ctx context.Context, uid int64, params *dto.NoteListRequest, pager *app.Pager) ([]*dto.NoteNoContentDTO, int, error)

	// ListByLastTime retrieves notes updated after lastTime
	// ListByLastTime 获取在 lastTime 之后更新的笔记
	ListByLastTime(ctx context.Context, uid int64, params *dto.NoteSyncRequest) ([]*dto.NoteDTO, error)

	// GetByID retrieves a single note by ID, including full content
	// GetByID 根据 ID 获取单条笔记（含正文）
	GetByID(ctx context.Context, uid, id int64) (*dto.NoteDTO, error)

	// ExistsBatch checks, in a single batch query, whether each of the given pathHashes
	// currently exists and is not soft-deleted. Used to avoid per-item existence checks
	// (N+1) before batch-processing client-reported deletions.
	// ExistsBatch 单次批量查询一组 pathHash 是否存在且未被软删除。
	// 用于批量处理客户端上报删除前，避免逐条存在性检查造成的 N+1。
	ExistsBatch(ctx context.Context, uid int64, vault string, pathHashes []string) (map[string]bool, error)

	// Sync syncs notes (alias for ListByLastTime, used for WebSocket sync)
	// Sync 同步笔记（ListByLastTime 的别名，用于 WebSocket 同步）
	Sync(ctx context.Context, uid int64, params *dto.NoteSyncRequest) ([]*dto.NoteDTO, error)

	// CountSizeSum counts total number and size of notes in a vault
	// CountSizeSum 统计 vault 中笔记总数与总大小
	CountSizeSum(ctx context.Context, vaultID int64, uid int64) error

	// Cleanup cleans up expired soft-deleted notes
	// Cleanup 清理过期的软删除笔记
	Cleanup(ctx context.Context, uid int64) error

	// CleanupByTime cleans up expired soft-deleted notes for all users by cutoff time
	// CleanupByTime 按截止时间清理所有用户的过期软删除笔记
	CleanupByTime(ctx context.Context, cutoffTime int64) error

	// ListNeedSnapshot retrieves notes that need snapshot
	// ListNeedSnapshot 获取需要快照的笔记
	ListNeedSnapshot(ctx context.Context, uid int64) ([]*dto.NoteDTO, error)

	// Migrate migrates note history records
	// Migrate 迁移笔记历史记录
	Migrate(ctx context.Context, oldNoteID, newNoteID int64, uid int64) error

	// MigratePush submits note migration task
	// MigratePush 提交笔记迁移任务
	MigratePush(oldNoteID, newNoteID int64, uid int64)

	// WithClient sets client info
	// WithClient 设置客户端信息
	WithClient(clientType, name, version string) NoteService

	// PatchFrontmatter patches note frontmatter
	// PatchFrontmatter 修改笔记 Frontmatter
	PatchFrontmatter(ctx context.Context, uid int64, params *dto.NotePatchFrontmatterRequest) (*dto.NoteDTO, error)

	// AppendContent appends content to a note
	// AppendContent 在笔记末尾追加内容
	AppendContent(ctx context.Context, uid int64, params *dto.NoteAppendRequest) (*dto.NoteDTO, error)

	// PrependContent prepends content to a note
	// PrependContent 在笔记开头插入内容
	PrependContent(ctx context.Context, uid int64, params *dto.NotePrependRequest) (*dto.NoteDTO, error)

	// ReplaceContent performs find/replace in a note
	// ReplaceContent 在笔记中执行替换
	ReplaceContent(ctx context.Context, uid int64, params *dto.NoteReplaceRequest) (*dto.NoteReplaceResponse, error)

	// UpdateNoteLinks extracts wiki links from content and updates the link index
	// UpdateNoteLinks 从内容中提取 Wiki 链接并更新链接索引
	UpdateNoteLinks(ctx context.Context, noteID int64, content string, vaultID, uid int64)

	// RecycleClear cleans up the recycle bin
	// RecycleClear 清理回收站
	RecycleClear(ctx context.Context, uid int64, params *dto.NoteRecycleClearRequest) error

	// CleanDuplicateNotes cleans up duplicate note records
	// CleanDuplicateNotes 清理重复的笔记记录
	CleanDuplicateNotes(ctx context.Context, uid int64, vaultID int64) error

	// CleanDuplicateNotesAll cleans up duplicate note records for all users
	// CleanDuplicateNotesAll 清理所有用户的重复笔记记录
	CleanDuplicateNotesAll(ctx context.Context) error
}

// noteService implementation of NoteService interface
// noteService 实现 NoteService 接口
type noteService struct {
	userRepo       domain.UserRepository        // User repository // 用户仓库
	noteRepo       domain.NoteRepository        // Note repository // 笔记仓库
	noteLinkRepo   domain.NoteLinkRepository    // Note link repository // 笔记链接仓库
	fileRepo       domain.FileRepository        // File repository // 文件仓库
	shareRepo      domain.UserShareRepository   // Share repository for auto-revoke on delete // 分享仓库（删除时自动撤销）
	historyRepo    domain.NoteHistoryRepository // Note history repository // 笔记历史仓库（rename 时迁移历史归属）
	vaultService   VaultService                 // Vault service // 仓库服务
	folderService  FolderService                // Folder service // 文件夹服务
	syncLogService SyncLogService               // Sync log service // 同步日志服务
	sf             *singleflight.Group          // Singleflight group // 并发请求合并组
	kmu            *keyedmutex.KeyedMutex       // Per-key mutex for write paths that must not share results across callers // 用于写路径的按 key 互斥锁，避免调用方之间共享结果
	clientType     string                       // Client type // 客户端类型
	clientName     string                       // Client name // 客户端名称
	clientVer      string                       // Client version // 客户端版本
	config         *ServiceConfig               // Service configuration // 服务配置
	backupService  BackupService                // Backup service // 备份服务
	gitSyncService GitSyncService               // Git sync service // Git 同步服务
	countTimers    *sync.Map                    // Timers for CountSizeSum debounce // CountSizeSum 防抖计时器
}

// NewNoteService creates NoteService instance
// NewNoteService 创建 NoteService 实例
func NewNoteService(userRepo domain.UserRepository, noteRepo domain.NoteRepository, noteLinkRepo domain.NoteLinkRepository, fileRepo domain.FileRepository, shareRepo domain.UserShareRepository, historyRepo domain.NoteHistoryRepository, vaultSvc VaultService, folderSvc FolderService, backupSvc BackupService, gitSyncSvc GitSyncService, syncLogSvc SyncLogService, config *ServiceConfig) NoteService {
	return &noteService{
		userRepo:       userRepo,
		noteRepo:       noteRepo,
		noteLinkRepo:   noteLinkRepo,
		fileRepo:       fileRepo,
		shareRepo:      shareRepo,
		historyRepo:    historyRepo,
		vaultService:   vaultSvc,
		folderService:  folderSvc,
		backupService:  backupSvc,
		gitSyncService: gitSyncSvc,
		syncLogService: syncLogSvc,
		sf:             &singleflight.Group{},
		kmu:            keyedmutex.New(),
		config:         config,
		countTimers:    &sync.Map{},
	}
}

// WithClient sets client info, returns new NoteService instance
// WithClient 设置客户端信息，返回新 NoteService 实例
func (s *noteService) WithClient(clientType, name, version string) NoteService {
	ns := *s
	ns.clientType = clientType
	ns.clientName = name
	ns.clientVer = version
	return &ns
}

// domainToDTO converts domain model to DTO
// domainToDTO 将领域模型转换为 DTO
func (s *noteService) domainToDTO(note *domain.Note) *dto.NoteDTO {
	if note == nil {
		return nil
	}
	return &dto.NoteDTO{
		ID:               note.ID,
		Action:           string(note.Action),
		Path:             note.Path,
		PathHash:         note.PathHash,
		Content:          note.Content,
		ContentHash:      note.ContentHash,
		Version:          note.Version,
		Size:             note.Size,
		Ctime:            note.Ctime,
		Mtime:            note.Mtime,
		ClientName:       note.ClientName,
		ClientType:       note.ClientType,
		ClientVersion:    note.ClientVersion,
		UpdatedTimestamp: note.UpdatedTimestamp,
		UpdatedAt:        timex.Time(note.UpdatedAt),
		CreatedAt:        timex.Time(note.CreatedAt),
	}
}

// domainToNoContentDTO converts domain model to DTO without content
// domainToNoContentDTO 将领域模型转换为不含内容的 DTO
func (s *noteService) domainToNoContentDTO(note *domain.Note) *dto.NoteNoContentDTO {
	if note == nil {
		return nil
	}
	return &dto.NoteNoContentDTO{
		ID:               note.ID,
		Action:           string(note.Action),
		Path:             note.Path,
		PathHash:         note.PathHash,
		Version:          note.Version,
		Size:             note.Size,
		Ctime:            note.Ctime,
		Mtime:            note.Mtime,
		ClientName:       note.ClientName,
		ClientType:       note.ClientType,
		ClientVersion:    note.ClientVersion,
		UpdatedTimestamp: note.UpdatedTimestamp,
		UpdatedAt:        timex.Time(note.UpdatedAt),
		CreatedAt:        timex.Time(note.CreatedAt),
	}
}

// Get retrieves a single note
// Get 获取单条笔记
func (s *noteService) Get(ctx context.Context, uid int64, params *dto.NoteGetRequest) (*dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	// Use VaultService.MustGetID to retrieve VaultID
	// 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err
	}

	note, err := s.noteRepo.GetByPathHashIncludeRecycle(ctx, params.PathHash, vaultID, uid, params.IsRecycle)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorNoteNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	return s.domainToDTO(note), nil
}

// UpdateCheck checks if note needs updating
// UpdateCheck 检查笔记是否需要更新
func (s *noteService) UpdateCheck(ctx context.Context, uid int64, params *dto.NoteUpdateCheckRequest) (string, *dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)
	params.Mtime = util.NormalizeTimestampMillis(params.Mtime)
	params.Ctime = util.NormalizeTimestampMillis(params.Ctime)

	// Use VaultService.MustGetID to retrieve VaultID
	// 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return "", nil, err
	}

	note, err := s.noteRepo.GetAllByPathHash(ctx, params.PathHash, vaultID, uid)
	if note == nil && err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		note, _ = s.noteRepo.GetMetaByPathHash(ctx, params.PathHash, vaultID, uid, true)
	}
	mode, noteDTO, err := s.evalUpdateCheck(ctx, uid, note, params)
	return mode, noteDTO, err
}

// UpdateCheckWithNote 行为与 UpdateCheck 完全一致，额外返回底层查到的 domain.Note（含软删除记录），
// 供紧随其后调用 ModifyOrCreate 的调用方复用，避免对同一行数据重复查询。
// UpdateCheckWithNote behaves exactly like UpdateCheck, but additionally returns the underlying
// domain.Note (including soft-deleted records) fetched during the check, so that callers which
// immediately follow up with ModifyOrCreate can reuse it instead of issuing a duplicate lookup.
func (s *noteService) UpdateCheckWithNote(ctx context.Context, uid int64, params *dto.NoteUpdateCheckRequest) (string, *domain.Note, *dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)
	params.Mtime = util.NormalizeTimestampMillis(params.Mtime)
	params.Ctime = util.NormalizeTimestampMillis(params.Ctime)

	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return "", nil, nil, err
	}

	note, err := s.noteRepo.GetAllByPathHash(ctx, params.PathHash, vaultID, uid)
	if note == nil && err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		note, _ = s.noteRepo.GetMetaByPathHash(ctx, params.PathHash, vaultID, uid, true)
	}
	mode, noteDTO, err := s.evalUpdateCheck(ctx, uid, note, params)
	return mode, note, noteDTO, err
}

// evalUpdateCheck 是 UpdateCheck / UpdateCheckWithNote 共用的判定逻辑，接受已查到的 note（可能为 nil）
// evalUpdateCheck is the decision logic shared by UpdateCheck / UpdateCheckWithNote, taking an
// already-fetched note (may be nil)
func (s *noteService) evalUpdateCheck(ctx context.Context, uid int64, note *domain.Note, params *dto.NoteUpdateCheckRequest) (string, *dto.NoteDTO, error) {
	if note != nil {
		noteDTO := s.domainToDTO(note)
		// Check if note is deleted (tombstone time arbitration, PR #480)
		// 检查笔记是否已删除（软删墓碑时间仲裁，PR #480）
		if note.Action == domain.NoteActionDelete {
			if isStaleOverTombstone(params.Mtime, params.Ctime, note.UpdatedTimestamp) {
				return "Delete", noteDTO, nil
			}
			return "Create", nil, nil
		}
		if note.ContentHash == params.ContentHash {
			// Notify user to update mtime when user mtime is less than server mtime
			// 当用户 mtime 小于服务端 mtime 时，通知用户更新 mtime
			if params.Mtime < note.Mtime {
				return "UpdateMtime", noteDTO, nil
			} else if params.Mtime > note.Mtime {
				if err := s.noteRepo.UpdateMtime(ctx, params.Mtime, note.ID, uid); err != nil {
					// Non-critical update failed, log warning but do not block flow
					// 非关键更新失败，记录警告日志但不阻断流程
					zap.L().Warn("UpdateMtime failed for note",
						zap.Int64(logger.FieldUID, uid),
						zap.Int64("noteId", note.ID),
						zap.Int64("mtime", params.Mtime),
						zap.String(logger.FieldMethod, "NoteService.UpdateCheck"),
						zap.Error(err),
					)
				}
			}
			return "", noteDTO, nil
		}
		return "UpdateContent", noteDTO, nil
	}
	return "Create", nil, nil
}

// ModifyOrCreate creates or modifies a note. existingNote is optional: pass the note
// already fetched via UpdateCheckWithNote (for the same pathHash) to skip the internal
// lookup; omit it (or pass nil) to look it up as before.
// ModifyOrCreate 创建或修改笔记。existingNote 为可选的已查到的 note（例如来自同一 pathHash 的
// UpdateCheckWithNote），复用以避免重复查询。
func (s *noteService) ModifyOrCreate(ctx context.Context, uid int64, params *dto.NoteModifyOrCreateRequest, mtimeCheck bool, existingNote ...*domain.Note) (bool, *dto.NoteDTO, error) {
	if !validVaultPath(params.Path) {
		return false, nil, code.ErrorInvalidPath
	}
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)
	params.Mtime = util.NormalizeTimestampMillis(params.Mtime)
	params.Ctime = util.NormalizeTimestampMillis(params.Ctime)

	// Use VaultService.MustGetID to retrieve VaultID
	// 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return false, nil, err
	}

	var preFetchedNote *domain.Note
	if len(existingNote) > 0 {
		preFetchedNote = existingNote[0]
	}

	key := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, params.PathHash)

	// Per-key mutex instead of singleflight.Do: singleflight would let a losing
	// concurrent caller silently skip its own write and reuse another caller's
	// result, dropping data. A keyed mutex serializes same-key calls while still
	// running every caller's closure exactly once.
	// 用按 key 的互斥锁替代 singleflight.Do：singleflight 会让并发中落败的调用方
	// 静默跳过自己的写入、直接复用另一个调用方的结果，导致数据丢失。按 key 的互斥锁
	// 让同一 key 的调用互相串行，但每个调用方的闭包都会真正执行一次。
	unlock, uncontended := s.kmu.TryLock(key)
	if !uncontended {
		// Key is currently held/awaited by another caller, so any note snapshot
		// pre-fetched before this call may already be stale; force a fresh lookup.
		// key 当前正被其他调用方持有或等待，调用前预取的 note 快照可能已过期，强制重新查询。
		preFetchedNote = nil
		unlock = s.kmu.Lock(key)
	}
	defer unlock()

	return s.modifyOrCreateLocked(ctx, uid, vaultID, params, mtimeCheck, preFetchedNote)
}

// modifyOrCreateLocked executes the create/modify logic while the caller already holds s.kmu for (uid, vaultID, params.PathHash).
// modifyOrCreateLocked 在调用方已持有 s.kmu 锁的情况下执行笔记创建或更新逻辑，供 ModifyOrCreate 及读-改-写方法复用。
func (s *noteService) modifyOrCreateLocked(ctx context.Context, uid, vaultID int64, params *dto.NoteModifyOrCreateRequest, mtimeCheck bool, preFetchedNote *domain.Note) (bool, *dto.NoteDTO, error) {
	var isNew bool
	note := preFetchedNote
	if note == nil {
		var lookupErr error
		note, lookupErr = s.noteRepo.GetAllByPathHash(ctx, params.PathHash, vaultID, uid)
		if note == nil && lookupErr != nil && !errors.Is(lookupErr, gorm.ErrRecordNotFound) {
			// Fallback to metadata lookup so ghost notes with missing content.txt are repaired instead of duplicated
			note, _ = s.noteRepo.GetMetaByPathHash(ctx, params.PathHash, vaultID, uid, true)
		}
	}

	if note != nil {
		isNew = false

		// Tombstone time arbitration: prevent stale offline clients from resurrecting deleted notes (PR #480).
		// 软删墓碑时间仲裁：拒绝陈旧客户端复活已删除笔记，返回已删除 DTO 供 WS 收敛（PR #480）。
		if mtimeCheck && note.Action == domain.NoteActionDelete && isStaleOverTombstone(params.Mtime, params.Ctime, note.UpdatedTimestamp) {
			return false, s.domainToDTO(note), nil
		}

		// If createOnly is set and note exists (not deleted), return error
		if note.Action != domain.NoteActionDelete && params.CreateOnly {
			return false, nil, code.ErrorNoteExist
		}

		// Check if content is consistent, excluding notes marked as deleted (#504, PR #513)
		// 内容与 mtime 均一致时返回现有 DTO（不再返回 nil 导致调用方空指针 panic）
		if mtimeCheck && note.Action != domain.NoteActionDelete && note.Mtime == params.Mtime && note.ContentHash == params.ContentHash {
			return isNew, s.domainToDTO(note), nil
		}

		// If content is consistent but modification time is different, only update modification time (excluding deleted notes)
		// 检查内容是否一致但修改时间不同，则只更新修改时间（排除已删除笔记）
		if mtimeCheck && note.Action != domain.NoteActionDelete && note.Mtime < params.Mtime && note.ContentHash == params.ContentHash {
			err := s.noteRepo.UpdateActionMtime(ctx, domain.NoteActionModify, params.Mtime, note.ID, uid)
			if err != nil {
				return false, nil, code.ErrorDBQuery.WithDetails(err.Error())
			}
			note.Action = domain.NoteActionModify
			note.Mtime = params.Mtime
			// Log mtime-only update // 记录仅 mtime 变更日志
			if s.syncLogService != nil {
				s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionModify, "mtime", note.Path, note.PathHash, s.clientType, s.clientName, s.clientVer, note.Size)
			}
			return isNew, s.domainToDTO(note), nil
		}

		// Set action // 设置 action
		var action domain.NoteAction
		if note.Action == domain.NoteActionDelete {
			action = domain.NoteActionCreate
		} else {
			action = domain.NoteActionModify
		}

		// Update note // 更新笔记
		note.VaultID = vaultID
		note.Path = params.Path
		note.PathHash = params.PathHash
		note.Content = params.Content
		note.ContentHash = params.ContentHash
		note.ClientName = s.clientName
		note.ClientType = s.clientType
		note.ClientVersion = s.clientVer
		note.Size = int64(len(params.Content))
		note.Mtime = params.Mtime
		note.Ctime = params.Ctime
		note.Action = action
		note.Rename = 0
		note.Version++ // Increment version on content change // 内容变更时递增版本号

		updated, err := s.noteRepo.Update(ctx, note, uid)
		if err != nil {
			return false, nil, code.ErrorDBQuery.WithDetails(err.Error())
		}

		// Log content modify // 记录内容变更日志
		if s.syncLogService != nil {
			s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionModify, "content,mtime", updated.Path, updated.PathHash, s.clientType, s.clientName, s.clientVer, updated.Size)
		}

		if s.folderService != nil {
			go s.folderService.SyncResourceFID(context.Background(), uid, vaultID, []int64{updated.ID}, nil)
		}
		go s.CountSizeSum(context.Background(), vaultID, uid)
		go s.UpdateNoteLinks(context.Background(), updated.ID, params.Content, vaultID, uid)
		NoteHistoryDelayPush(updated.ID, uid)

		if s.backupService != nil {
			go s.backupService.NotifyUpdated(uid)
		}
		if s.gitSyncService != nil {
			go s.gitSyncService.NotifyUpdated(uid, vaultID)
		}

		return isNew, s.domainToDTO(updated), nil
	}

	// Create new note // 创建新笔记
	isNew = true
	newNote := &domain.Note{
		VaultID:       vaultID,
		Path:          params.Path,
		PathHash:      params.PathHash,
		Content:       params.Content,
		ContentHash:   params.ContentHash,
		ClientName:    s.clientName,
		ClientType:    s.clientType,
		ClientVersion: s.clientVer,
		Size:          int64(len(params.Content)),
		Mtime:         params.Mtime,
		Ctime:         params.Ctime,
		Action:        domain.NoteActionCreate,
	}

	created, err := s.noteRepo.Create(ctx, newNote, uid)
	if err != nil {
		return false, nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Log create // 记录新建日志
	if s.syncLogService != nil {
		s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionCreate, "", created.Path, created.PathHash, s.clientType, s.clientName, s.clientVer, created.Size)
	}

	if s.folderService != nil {
		go s.folderService.SyncResourceFID(context.Background(), uid, vaultID, []int64{created.ID}, nil)
	}
	go s.CountSizeSum(context.Background(), vaultID, uid)
	go s.UpdateNoteLinks(context.Background(), created.ID, params.Content, vaultID, uid)
	NoteHistoryDelayPush(created.ID, uid)
	if s.backupService != nil {
		go s.backupService.NotifyUpdated(uid)
	}
	if s.gitSyncService != nil {
		go s.gitSyncService.NotifyUpdated(uid, vaultID)
	}

	return isNew, s.domainToDTO(created), nil
}

// Delete deletes a note idempotently using metadata lookup so ghost notes can also be deleted (#522, PR #478)
// Delete 使用元数据查询幂等软删除笔记（不因 content.txt 缺失失败，同时清理出链，#522, PR #478）
func (s *noteService) Delete(ctx context.Context, uid int64, params *dto.NoteDeleteRequest) (*dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	// Use VaultService.MustGetID to retrieve VaultID // 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err // VaultService 已返回 code.Error
	}

	key := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, params.PathHash)
	unlock := s.kmu.Lock(key)
	defer unlock()

	note, err := s.noteRepo.GetMetaByPathHash(ctx, params.PathHash, vaultID, uid, true)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Idempotent delete: already absent on server // 幂等删除：服务端已不存在该记录
			return &dto.NoteDTO{
				Action:           string(domain.NoteActionDelete),
				Path:             params.Path,
				PathHash:         params.PathHash,
				UpdatedTimestamp: timex.Now().UnixMilli(),
			}, nil
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	if note == nil {
		return &dto.NoteDTO{
			Action:           string(domain.NoteActionDelete),
			Path:             params.Path,
			PathHash:         params.PathHash,
			UpdatedTimestamp: timex.Now().UnixMilli(),
		}, nil
	}
	if note.Action == domain.NoteActionDelete {
		// Idempotent delete: already soft-deleted // 幂等删除：已处于软删除状态
		return s.domainToDTO(note), nil
	}

	// Update to deleted status // 更新为删除状态
	note.Action = domain.NoteActionDelete
	note.ClientName = s.clientName
	note.ClientType = s.clientType
	note.ClientVersion = s.clientVer
	note.Rename = 0

	err = s.noteRepo.UpdateDelete(ctx, note, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// If note has active share, automatically revoke (to prevent count residue) // 若笔记有 active 分享，自动撤销（防止计数残留）
	if s.shareRepo != nil {
		if err := s.shareRepo.UpdateStatusByRes(ctx, uid, "note", note.ID, domain.UserShareStatusRevoked); err != nil {
			zap.L().Warn("Failed to revoke share on note deletion",
				zap.Int64("uid", uid),
				zap.Int64("noteId", note.ID),
				zap.String("pathHash", params.PathHash),
				zap.Error(err),
			)
		}
	}

	// Clean up outlinks for the deleted note // 清理已删除笔记的出链记录
	if s.noteLinkRepo != nil {
		if err := s.noteLinkRepo.DeleteBySourceNoteID(ctx, note.ID, uid); err != nil {
			zap.L().Warn("Failed to delete note links on note deletion",
				zap.Int64("uid", uid),
				zap.Int64("noteId", note.ID),
				zap.String("pathHash", params.PathHash),
				zap.Error(err),
			)
		}
	}

	// Log soft delete // 记录软删除日志
	if s.syncLogService != nil {
		s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionSoftDelete, "", note.Path, note.PathHash, s.clientType, s.clientName, s.clientVer, note.Size)
	}

	// note 已经是 UpdateDelete 写入后的准确状态（UpdateDelete 会把实际写入的
	// UpdatedTimestamp 回写到 note 上），无需重新查库
	// note already reflects the post-write state (UpdateDelete writes the persisted
	// UpdatedTimestamp back onto it), no re-query needed
	NoteHistoryDelayPush(note.ID, uid)
	if s.backupService != nil {
		go s.backupService.NotifyUpdated(uid)
	}
	if s.gitSyncService != nil {
		go s.gitSyncService.NotifyUpdated(uid, vaultID)
	}

	return s.domainToDTO(note), nil
}

// Restore restores a note (from recycle bin)
// Restore 恢复笔记（从回收站恢复）
func (s *noteService) Restore(ctx context.Context, uid int64, params *dto.NoteRestoreRequest) (*dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	// Use VaultService.MustGetID to retrieve VaultID // 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err // VaultService 已返回 code.Error
	}

	// Get note from recycle bin // 从回收站获取笔记
	note, err := s.noteRepo.GetByPathHashIncludeRecycle(ctx, params.PathHash, vaultID, uid, true)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorNoteNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Check if note is deleted // 检查笔记是否已删除
	if note.Action != domain.NoteActionDelete {
		return nil, code.ErrorNoteNotFound
	}

	// Update to modified status and update modification time // 更新为修改状态 并更新修改时间
	note.Action = domain.NoteActionModify
	note.ClientName = s.clientName
	note.ClientType = s.clientType
	note.ClientVersion = s.clientVer
	note.Mtime = time.Now().UnixMilli()
	note.Rename = 0

	err = s.noteRepo.UpdateDelete(ctx, note, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Log restore // 记录恢复日志
	if s.syncLogService != nil {
		s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionRestore, "", note.Path, note.PathHash, s.clientType, s.clientName, s.clientVer, note.Size)
	}

	// Re-fetch the updated note
	// 重新获取更新后的笔记
	updated, err := s.noteRepo.GetByID(ctx, note.ID, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	if s.folderService != nil {
		go s.folderService.SyncResourceFID(context.Background(), uid, vaultID, []int64{updated.ID}, nil)
	}
	go s.CountSizeSum(context.Background(), vaultID, uid)
	go s.UpdateNoteLinks(context.Background(), updated.ID, updated.Content, vaultID, uid)

	NoteHistoryDelayPush(updated.ID, uid)
	if s.backupService != nil {
		go s.backupService.NotifyUpdated(uid)
	}
	if s.gitSyncService != nil {
		go s.gitSyncService.NotifyUpdated(uid, vaultID)
	}

	return s.domainToDTO(updated), nil
}

// Rename renames a note
// Rename 重命名笔记
func (s *noteService) Rename(ctx context.Context, uid int64, params *dto.NoteRenameRequest) (*dto.NoteDTO, *dto.NoteDTO, error) {
	if !validVaultPath(params.Path) {
		return nil, nil, code.ErrorInvalidPath
	}
	if params.OldPath != "" && !validVaultPath(params.OldPath) {
		return nil, nil, code.ErrorInvalidPath
	}
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, nil, err
	}

	newPath, newPathHash := normalizePathAndHash(params.Path, params.PathHash)
	oldPath, oldPathHash := normalizePathAndHash(params.OldPath, params.OldPathHash)
	if newPath == "" || oldPath == "" {
		return nil, nil, code.ErrorInvalidParams.WithDetails("path and oldPath are required")
	}

	// Share the same keyedmutex namespace as ModifyOrCreate and lock in lexicographical order
	// 与 ModifyOrCreate 共享同一按 key 互斥锁命名空间，并按字典序锁定新旧 pathHash
	oldKey := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, oldPathHash)
	newKey := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, newPathHash)
	unlock := lockTwoKeys(s.kmu, oldKey, newKey)
	defer unlock()

	// 1. Check if target path has valid note
	// 1. 判断目标路径是否存在有效笔记
	existNote, _ := s.noteRepo.GetAllByPathHash(ctx, newPathHash, vaultID, uid)
	if existNote != nil && existNote.Action != domain.NoteActionDelete {
		return nil, nil, code.ErrorNoteExist
	}

	// 2. Get old note
	// 2. 获取旧笔记
	n, err := s.noteRepo.GetByPathHash(ctx, oldPathHash, vaultID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, code.ErrorNoteNotFound
		}
		return nil, nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// 3. Mark old note as deleted with rename flag
	// 3. 标记旧笔记删除并带上重命名标志
	n.Action = domain.NoteActionDelete
	n.Rename = 1
	n.ClientName = s.clientName
	n.ClientType = s.clientType
	n.ClientVersion = s.clientVer
	n.UpdatedTimestamp = timex.Now().UnixMilli()
	oldNote, err := s.noteRepo.Update(ctx, n, uid)
	if err != nil {
		return nil, nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// 4. New or reuse note record (explicitly set Size and Ctime in both branches, PR #511)
	// 4. 新建或复用笔记记录（新建与复用分支均显式赋值 Size 和 Ctime，PR #511）
	newPathDir := ""
	if idx := strings.LastIndex(newPath, "/"); idx >= 0 {
		newPathDir = newPath[:idx]
	}
	var targetFID int64
	if s.folderService != nil {
		targetFID, _ = s.folderService.EnsurePathFID(ctx, uid, vaultID, newPathDir)
	}
	noteSize := int64(len(n.Content))

	var newNoteCreated *domain.Note
	if existNote != nil {
		// Reuse deleted record // 复用已删除的记录
		existNote.Action = domain.NoteActionCreate
		existNote.Rename = 0 // Reset rename flag to ensure correct note count statistics
		existNote.Path = newPath
		existNote.PathHash = newPathHash
		existNote.FID = targetFID
		existNote.Content = n.Content
		existNote.ContentHash = n.ContentHash
		existNote.Size = noteSize
		existNote.Version = n.Version
		existNote.Ctime = n.Ctime // Preserve original ctime // 保留原始创建时间
		existNote.Mtime = n.Mtime // Preserve original mtime // 保留原始修改时间
		existNote.ClientName = s.clientName
		existNote.ClientType = s.clientType
		existNote.ClientVersion = s.clientVer
		existNote.UpdatedTimestamp = timex.Now().UnixMilli()
		newNoteCreated, err = s.noteRepo.Update(ctx, existNote, uid)
	} else {
		// Create new record // 创建新记录
		newNote := &domain.Note{
			VaultID:          vaultID,
			Action:           domain.NoteActionCreate,
			Path:             newPath,
			PathHash:         newPathHash,
			FID:              targetFID,
			Size:             noteSize,
			Ctime:            n.Ctime,
			Mtime:            n.Mtime, // Preserve original mtime // 保留原始修改时间
			ClientName:       s.clientName,
			ClientType:       s.clientType,
			ClientVersion:    s.clientVer,
			UpdatedTimestamp: timex.Now().UnixMilli(),
			Content:          n.Content,
			ContentHash:      n.ContentHash,
			Version:          n.Version,
		}
		newNoteCreated, err = s.noteRepo.Create(ctx, newNote, uid)
	}

	if err != nil {
		return nil, nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Log rename // 记录重命名日志
	if s.syncLogService != nil {
		s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionRename, "path", newNoteCreated.Path, newNoteCreated.PathHash, s.clientType, s.clientName, s.clientVer, newNoteCreated.Size)
	}

	// Migrate ownership before releasing either path. A recreate can reuse the old row ID.
	// 旧路径重建会复用旧 ID。释放两把路径锁前先完成出链清理和记录归属迁移。
	migrateCtx := context.WithoutCancel(ctx)
	if s.noteLinkRepo != nil {
		if err := s.noteLinkRepo.DeleteBySourceNoteID(migrateCtx, n.ID, uid); err != nil {
			zap.L().Warn("Rename: failed to clear old note links", zap.Int64("noteID", n.ID), zap.Error(err))
		}
	}
	if err := s.migrateRenamedNote(migrateCtx, n, newNoteCreated, uid); err != nil {
		zap.L().Warn("Rename: failed to migrate note records", zap.Int64("noteID", n.ID), zap.Error(err))
	}

	oldDTO := s.domainToDTO(oldNote)
	newDTO := s.domainToDTO(newNoteCreated)

	if s.folderService != nil {
		go s.folderService.SyncResourceFID(context.Background(), uid, vaultID, []int64{newNoteCreated.ID}, nil)
		if err := s.folderService.CleanupEmptyAncestors(ctx, uid, vaultID, oldPath); err != nil {
			zap.L().Warn("noteService.Rename: cleanup empty ancestor folders failed",
				zap.Int64("uid", uid),
				zap.Int64("vaultID", vaultID),
				zap.String("oldPath", oldPath),
				zap.Error(err),
			)
		}
	}
	if s.backupService != nil {
		go s.backupService.NotifyUpdated(uid)
	}
	if s.gitSyncService != nil {
		go s.gitSyncService.NotifyUpdated(uid, vaultID)
	}

	return oldDTO, newDTO, nil
}

// List retrieves note list
// List 获取笔记列表
func (s *noteService) List(ctx context.Context, uid int64, params *dto.NoteListRequest, pager *app.Pager) ([]*dto.NoteNoContentDTO, int, error) {
	// Use VaultService.MustGetID to retrieve VaultID
	// 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, 0, err
	}

	// Parse paths parameter (comma-separated -> []string)
	// 解析 paths 参数（逗号分隔 → []string）
	var paths []string
	if params.Paths != "" {
		for _, p := range strings.Split(params.Paths, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				paths = append(paths, trimmed)
			}
		}
	}

	var notes []*domain.Note
	if len(paths) > 0 {
		notes, err = s.noteRepo.List(ctx, vaultID, pager.Page, pager.PageSize, uid, params.Keyword, params.IsRecycle, params.SearchMode, params.SearchContent, params.SortBy, params.SortOrder, paths)
	} else {
		notes, err = s.noteRepo.ListMeta(ctx, vaultID, pager.Page, pager.PageSize, uid, params.Keyword, params.IsRecycle, params.SearchMode, params.SearchContent, params.SortBy, params.SortOrder)
	}
	if err != nil {
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}

	count, err := s.noteRepo.ListCount(ctx, vaultID, uid, params.Keyword, params.IsRecycle, params.SearchMode, params.SearchContent, paths)
	if err != nil {
		return nil, 0, code.ErrorDBQuery.WithDetails(err.Error())
	}

	var result []*dto.NoteNoContentDTO
	for _, n := range notes {
		result = append(result, s.domainToNoContentDTO(n))
	}

	return result, int(count), nil
}

// ListByLastTime retrieves notes updated after lastTime
// ListByLastTime 获取在 lastTime 之后更新的笔记
func (s *noteService) ListByLastTime(ctx context.Context, uid int64, params *dto.NoteSyncRequest) ([]*dto.NoteDTO, error) {
	// Use VaultService.MustGetID to retrieve VaultID
	// 使用 VaultService.MustGetID 获取 VaultID
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err // VaultService 已返回 code.Error
	}

	// 差量比对阶段只需要 ContentHash/Mtime 等元数据，正文按需在 GetByID 中单条读取，
	// 避免对未变更的笔记做无谓的 content.txt/snapshot.txt 磁盘 IO。
	notes, err := s.noteRepo.ListByUpdatedTimestampMeta(ctx, params.LastTime, vaultID, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	var results []*dto.NoteDTO
	cacheList := make(map[string]bool)
	for _, note := range notes {
		if cacheList[note.PathHash] {
			continue
		}
		results = append(results, s.domainToDTO(note))
		cacheList[note.PathHash] = true
	}

	return results, nil
}

// GetByID retrieves a single note by ID, including full content (single-row read).
// Used to lazily resolve a note's content on demand — e.g. by the sync-download page
// sender, which only fetches content for the notes it is about to send.
// GetByID 根据 ID 获取单条笔记（含正文，单行读取）。
// 用于按需回填单条笔记正文的场景——例如同步分页下发时，仅为即将发送的笔记读取正文。
func (s *noteService) GetByID(ctx context.Context, uid, id int64) (*dto.NoteDTO, error) {
	note, err := s.noteRepo.GetByID(ctx, id, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}
	return s.domainToDTO(note), nil
}

// ExistsBatch checks existence (and non-deleted status) for a batch of pathHashes in one query.
// ExistsBatch 单次批量查询一组 pathHash 是否存在且未被软删除。
func (s *noteService) ExistsBatch(ctx context.Context, uid int64, vault string, pathHashes []string) (map[string]bool, error) {
	result := make(map[string]bool, len(pathHashes))
	if len(pathHashes) == 0 {
		return result, nil
	}

	vaultID, err := s.vaultService.MustGetID(ctx, uid, vault)
	if err != nil {
		return nil, err
	}

	metaMap, err := s.noteRepo.ListByPathHashesMeta(ctx, pathHashes, vaultID, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	for _, ph := range pathHashes {
		n, ok := metaMap[ph]
		result[ph] = ok && n.Action != domain.NoteActionDelete
	}
	return result, nil
}

// CountSizeSum counts total number and total size of notes in a vault
// CountSizeSum 统计 vault 中笔记总数与总大小
func (s *noteService) CountSizeSum(ctx context.Context, vaultID int64, uid int64) error {
	key := fmt.Sprintf("%d_%d", uid, vaultID)

	// Debounce: 10 seconds delay. If a new request comes within 10s, reset the timer.
	// 防抖：10秒延迟。如果10秒内 house 有新请求，重置计时器。
	if timerOld, ok := s.countTimers.Load(key); ok {
		if t, ok := timerOld.(*time.Timer); ok {
			t.Stop()
		}
	}

	timer := time.AfterFunc(10*time.Second, func() {
		defer s.countTimers.Delete(key)

		// Use singleflight to ensure only one actual DB query runs for same key even if debounce period ends simultaneously
		// 使用 singleflight 确保即使防抖期同时结束，同一 key 也只有一个真实的 DB 查询
		s.sf.Do(key, func() (any, error) {
			result, err := s.noteRepo.CountSizeSum(context.Background(), vaultID, uid)
			if err != nil {
				return nil, code.ErrorDBQuery.WithDetails(err.Error())
			}
			return nil, s.vaultService.UpdateNoteStats(context.Background(), result.Size, result.Count, vaultID, uid)
		})
	})

	s.countTimers.Store(key, timer)
	return nil
}

// Cleanup cleans up expired soft-deleted notes
// Cleanup 清理过期的软删除笔记
func (s *noteService) Cleanup(ctx context.Context, uid int64) error {
	if s.config == nil {
		return nil
	}
	retentionTimeStr := s.config.App.SoftDeleteRetentionTime
	if retentionTimeStr == "" || retentionTimeStr == "0" {
		return nil
	}

	retentionDuration, err := util.ParseDuration(retentionTimeStr)
	if err != nil {
		return code.ErrorInvalidParams.WithDetails("invalid SoftDeleteRetentionTime")
	}

	if retentionDuration <= 0 {
		return nil
	}

	cutoffTime := time.Now().Add(-retentionDuration).UnixMilli()
	err = s.noteRepo.DeletePhysicalByTime(ctx, cutoffTime, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	return nil
}

// CleanupByTime cleans up expired soft-deleted notes for all users by cutoff time
// CleanupByTime 按截止时间清理所有用户的过期软删除笔记
func (s *noteService) CleanupByTime(ctx context.Context, cutoffTime int64) error {
	return s.noteRepo.DeletePhysicalByTimeAll(ctx, cutoffTime)
}

// ListNeedSnapshot retrieves notes that need snapshot (metadata-only to avoid ghost note failures)
// ListNeedSnapshot 获取需要快照的笔记（仅读取元数据，避免单条幽灵笔记阻断整库快照扫描）
func (s *noteService) ListNeedSnapshot(ctx context.Context, uid int64) ([]*dto.NoteDTO, error) {
	list, err := s.noteRepo.ListContentUnchangedMeta(ctx, uid)
	if err != nil {
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	var result []*dto.NoteDTO
	for _, n := range list {
		result = append(result, s.domainToDTO(n))
	}
	return result, nil
}

// Migrate migrates note history, share, and link records from oldNoteID to newNoteID
// Migrate 迁移笔记历史、分享与出链记录
func (s *noteService) Migrate(ctx context.Context, oldNoteID, newNoteID int64, uid int64) error {
	// A queued migration may arrive after one of the path IDs has been reused.
	// 延迟任务可能在旧路径已经重建后才到达。先取路径锁，再复查源记录。
	source, err := s.noteRepo.GetMetaByID(ctx, oldNoteID, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if source.Action != domain.NoteActionDelete || source.Rename != 1 {
		return nil
	}
	target, err := s.noteRepo.GetMetaByID(ctx, newNoteID, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	unlock := lockTwoKeys(s.kmu,
		fmt.Sprintf("modify_or_create_%d_%d_%s", uid, source.VaultID, source.PathHash),
		fmt.Sprintf("modify_or_create_%d_%d_%s", uid, target.VaultID, target.PathHash))
	defer unlock()
	oldNote, err := s.noteRepo.GetByID(ctx, oldNoteID, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if oldNote.Action != domain.NoteActionDelete || oldNote.Rename != 1 || oldNote.UpdatedTimestamp != source.UpdatedTimestamp {
		return nil
	}
	newNote, err := s.noteRepo.GetMetaByID(ctx, newNoteID, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}
	if newNote.Action == domain.NoteActionDelete {
		return nil
	}
	return s.migrateRenamedNote(ctx, oldNote, newNote, uid)
}

func (s *noteService) migrateRenamedNote(ctx context.Context, oldNote, newNote *domain.Note, uid int64) error {
	oldNoteID, newNoteID := oldNote.ID, newNote.ID
	// Preserve new note's incremented Version if it was already updated concurrently (#360)
	// 若新笔记已被并发递增 Version，保留较大版本号，绝不用旧 Version 回退覆盖（#360）
	targetVersion := max(oldNote.Version, newNote.Version)

	// Migrate ContentLastSnapshot and Version from old note to new note
	// 将旧笔记的 ContentLastSnapshot 和合理 Version 迁移到新笔记
	err := s.noteRepo.UpdateSnapshot(ctx, oldNote.ContentLastSnapshot, oldNote.ContentLastSnapshotHash, targetVersion, newNoteID, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Migrate share records: update res_id and resources from old note ID to new note ID
	// 迁移分享记录：将旧笔记 ID 的分享指向新笔记 ID
	if s.shareRepo != nil {
		if shareErr := s.shareRepo.MigrateResID(ctx, uid, oldNoteID, newNoteID); shareErr != nil {
			// Log but don't fail the rename operation
			zap.L().Warn("Migrate: failed to migrate share records",
				zap.Int64(logger.FieldUID, uid),
				zap.Int64("oldNoteID", oldNoteID),
				zap.Int64("newNoteID", newNoteID),
				zap.Error(shareErr))
		}
	}

	// Migrate note history records: point all history versions of the old note ID to the new note ID
	// 迁移笔记历史记录：将旧笔记 ID 下的所有历史版本指向新笔记 ID
	if s.historyRepo != nil {
		if err := s.historyRepo.Migrate(ctx, oldNoteID, newNoteID, uid); err != nil {
			zap.L().Warn("Migrate: failed to migrate note history records",
				zap.Int64(logger.FieldUID, uid),
				zap.Int64("oldNoteID", oldNoteID),
				zap.Int64("newNoteID", newNoteID),
				zap.Error(err))
		}
	}

	// Only rebuild target links when its content still matches the renamed note.
	// 仅在目标正文未变更时重建其出链，禁止再次清理源记录。
	if newNote.ContentHash == "" || newNote.ContentHash == oldNote.ContentHash {
		s.UpdateNoteLinks(ctx, newNoteID, oldNote.Content, oldNote.VaultID, uid)
	}

	go s.CountSizeSum(context.Background(), oldNote.VaultID, uid)
	return nil
}

// MigratePush submits note migration task
// MigratePush 提交笔记迁移任务
func (s *noteService) MigratePush(oldNoteID, newNoteID int64, uid int64) {
	NoteMigrateChannel <- NoteMigrateMsg{
		OldNoteID: oldNoteID,
		NewNoteID: newNoteID,
		UID:       uid,
	}
}

// Sync syncs notes (alias for ListByLastTime, used for WebSocket sync)
func (s *noteService) Sync(ctx context.Context, uid int64, params *dto.NoteSyncRequest) ([]*dto.NoteDTO, error) {
	return s.ListByLastTime(ctx, uid, params)
}

// PatchFrontmatter patches note frontmatter with updates and removes specified keys while preserving order, comments, and line endings (#518)
// PatchFrontmatter 保序、保注释、保换行符更新/删除笔记 Frontmatter；无实质变更时短路返回不写盘（#518）
func (s *noteService) PatchFrontmatter(ctx context.Context, uid int64, params *dto.NotePatchFrontmatterRequest) (*dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err
	}

	key := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, params.PathHash)
	unlock := s.kmu.Lock(key)
	defer unlock()

	note, err := s.noteRepo.GetByPathHash(ctx, params.PathHash, vaultID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorNoteNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	newContent, changed, err := util.PatchFrontmatterPreserving(note.Content, params.Updates, params.Remove)
	if err != nil {
		return nil, code.ErrorInvalidParams.WithDetails(err.Error())
	}
	if !changed {
		return s.domainToDTO(note), nil
	}

	modifyParams := &dto.NoteModifyOrCreateRequest{
		Vault:       params.Vault,
		Path:        params.Path,
		PathHash:    params.PathHash,
		Content:     newContent,
		ContentHash: util.EncodeHash32(newContent),
		Mtime:       time.Now().UnixMilli(),
		Ctime:       note.Ctime,
	}

	_, result, err := s.modifyOrCreateLocked(ctx, uid, vaultID, modifyParams, false, note)
	return result, err
}

// AppendContent appends content to the end of a note atomically under per-note mutex
// AppendContent 在单笔记互斥锁保护下向末尾追加内容
func (s *noteService) AppendContent(ctx context.Context, uid int64, params *dto.NoteAppendRequest) (*dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err
	}

	key := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, params.PathHash)
	unlock := s.kmu.Lock(key)
	defer unlock()

	note, err := s.noteRepo.GetByPathHash(ctx, params.PathHash, vaultID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorNoteNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	newContent := note.Content + params.Content

	modifyParams := &dto.NoteModifyOrCreateRequest{
		Vault:       params.Vault,
		Path:        params.Path,
		PathHash:    params.PathHash,
		Content:     newContent,
		ContentHash: util.EncodeHash32(newContent),
		Mtime:       time.Now().UnixMilli(),
		Ctime:       note.Ctime,
	}

	_, result, err := s.modifyOrCreateLocked(ctx, uid, vaultID, modifyParams, false, note)
	return result, err
}

// PrependContent prepends content to a note after raw frontmatter without rewriting YAML (#518)
// PrependContent 在笔记正文开头插入内容，使用 SplitFrontmatterRaw 原样保留 frontmatter 字节（#518）
func (s *noteService) PrependContent(ctx context.Context, uid int64, params *dto.NotePrependRequest) (*dto.NoteDTO, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err
	}

	key := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, params.PathHash)
	unlock := s.kmu.Lock(key)
	defer unlock()

	note, err := s.noteRepo.GetByPathHash(ctx, params.PathHash, vaultID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorNoteNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Preserve raw frontmatter bytes verbatim (comments, order, line endings, quotes)
	// 原样保留 frontmatter 字节，绝不反序列化/重写 YAML
	fmBlock, body, hasFrontmatter := util.SplitFrontmatterRaw(note.Content)
	var newContent string
	if hasFrontmatter {
		newContent = fmBlock + params.Content + body
	} else {
		newContent = params.Content + note.Content
	}

	modifyParams := &dto.NoteModifyOrCreateRequest{
		Vault:       params.Vault,
		Path:        params.Path,
		PathHash:    params.PathHash,
		Content:     newContent,
		ContentHash: util.EncodeHash32(newContent),
		Mtime:       time.Now().UnixMilli(),
		Ctime:       note.Ctime,
	}

	_, result, err := s.modifyOrCreateLocked(ctx, uid, vaultID, modifyParams, false, note)
	return result, err
}

// ReplaceContent performs find/replace in a note atomically under per-note mutex
// ReplaceContent 在单笔记互斥锁保护下执行查找/替换
func (s *noteService) ReplaceContent(ctx context.Context, uid int64, params *dto.NoteReplaceRequest) (*dto.NoteReplaceResponse, error) {
	params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)

	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return nil, err
	}

	var compiledRe *regexp.Regexp
	if params.Regex {
		compiledRe, err = regexp.Compile(params.Find)
		if err != nil {
			return nil, code.ErrorInvalidRegex.WithDetails(err.Error())
		}
	}

	key := fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, params.PathHash)
	unlock := s.kmu.Lock(key)
	defer unlock()

	note, err := s.noteRepo.GetByPathHash(ctx, params.PathHash, vaultID, uid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, code.ErrorNoteNotFound
		}
		return nil, code.ErrorDBQuery.WithDetails(err.Error())
	}

	var matchCount int
	var newContent string

	if params.Regex {
		matches := compiledRe.FindAllStringIndex(note.Content, -1)
		matchCount = len(matches)

		if params.All {
			newContent = compiledRe.ReplaceAllString(note.Content, params.Replace)
		} else if matchCount > 0 {
			loc := compiledRe.FindStringIndex(note.Content)
			if loc != nil {
				newContent = note.Content[:loc[0]] + params.Replace + note.Content[loc[1]:]
			}
		} else {
			newContent = note.Content
		}
	} else {
		matchCount = strings.Count(note.Content, params.Find)

		if params.All {
			newContent = strings.ReplaceAll(note.Content, params.Find, params.Replace)
		} else if matchCount > 0 {
			newContent = strings.Replace(note.Content, params.Find, params.Replace, 1)
		} else {
			newContent = note.Content
		}
	}

	if matchCount == 0 && params.FailIfNoMatch {
		return nil, code.ErrorNoMatchFound
	}

	if newContent == note.Content {
		return &dto.NoteReplaceResponse{
			MatchCount: matchCount,
			Note:       s.domainToDTO(note),
		}, nil
	}

	modifyParams := &dto.NoteModifyOrCreateRequest{
		Vault:       params.Vault,
		Path:        params.Path,
		PathHash:    params.PathHash,
		Content:     newContent,
		ContentHash: util.EncodeHash32(newContent),
		Mtime:       time.Now().UnixMilli(),
		Ctime:       note.Ctime,
	}

	_, result, err := s.modifyOrCreateLocked(ctx, uid, vaultID, modifyParams, false, note)
	if err != nil {
		return nil, err
	}

	return &dto.NoteReplaceResponse{
		MatchCount: matchCount,
		Note:       result,
	}, nil
}

// UpdateNoteLinks extracts wiki links from content and updates the link index
// UpdateNoteLinks 从内容中提取 Wiki 链接并更新链接索引
func (s *noteService) UpdateNoteLinks(ctx context.Context, noteID int64, content string, vaultID, uid int64) {
	if s.noteLinkRepo == nil {
		return
	}

	// Delete existing links for this note
	// Delete existing links for this note
	// 删除该笔记现有的链接
	_ = s.noteLinkRepo.DeleteBySourceNoteID(ctx, noteID, uid)

	// Parse wiki links from content
	// Parse wiki links from content
	// 从内容中解析 Wiki 链接
	links := util.ParseWikiLinks(content)
	if len(links) == 0 {
		return
	}

	// Create new link records
	// Create new link records
	// 创建新链接记录
	var noteLinks []*domain.NoteLink
	for _, link := range links {
		noteLinks = append(noteLinks, &domain.NoteLink{
			SourceNoteID:   noteID,
			TargetPath:     link.Path,
			TargetPathHash: util.EncodeHash32(link.Path),
			LinkText:       link.Alias,
			IsEmbed:        link.IsEmbed,
			VaultID:        vaultID,
		})
	}

	_ = s.noteLinkRepo.CreateBatch(ctx, noteLinks, uid)
}

// RecycleClear 清理回收站
func (s *noteService) RecycleClear(ctx context.Context, uid int64, params *dto.NoteRecycleClearRequest) error {
	vaultID, err := s.vaultService.MustGetID(ctx, uid, params.Vault)
	if err != nil {
		return err
	}

	if params.Path != "" {
		params.Path, params.PathHash = normalizePathAndHash(params.Path, params.PathHash)
	}

	// Capture items to be deleted for detailed logging (metadata-only so ghost notes do not fail)
	// 捕获待删除的项目以便进行详细日志记录（仅查元数据避免幽灵笔记读盘报错）
	var notesToDelete []*domain.Note
	if params.PathHash != "" {
		note, _ := s.noteRepo.GetMetaByPathHash(ctx, params.PathHash, vaultID, uid, true)
		if note != nil {
			notesToDelete = append(notesToDelete, note)
			if params.Path == "" {
				params.Path = note.Path
			}
		}
	} else {
		// Clear all: retrieve all notes in recycle bin (using a large page size)
		// 清理全部：获取回收站中的所有笔记（使用较大的分页限制）
		notesToDelete, _ = s.noteRepo.ListMeta(ctx, vaultID, 1, 10000, uid, "", true, "", false, "", "")
	}

	err = s.noteRepo.RecycleClear(ctx, params.Path, params.PathHash, vaultID, uid)
	if err != nil {
		return code.ErrorDBQuery.WithDetails(err.Error())
	}

	// Log permanent delete for each item // 为每一项记录彻底删除日志
	if s.syncLogService != nil {
		for _, n := range notesToDelete {
			s.syncLogService.Log(uid, vaultID, domain.SyncLogTypeNote, domain.SyncLogActionDelete, "", n.Path, n.PathHash, s.clientType, s.clientName, s.clientVer, n.Size)
		}
	}

	go s.CountSizeSum(context.Background(), vaultID, uid)
	return nil
}

// CleanDuplicateNotes 清理重复的笔记记录（使用 Meta 查询避免单条幽灵笔记阻断整库去重，#486）
func (s *noteService) CleanDuplicateNotes(ctx context.Context, uid int64, vaultID int64) error {
	// 获取所有笔记元数据（包含已删除，以便全局去重，不读磁盘正文）
	notes, err := s.noteRepo.ListByUpdatedTimestampMeta(ctx, 0, vaultID, uid)
	if err != nil {
		return err
	}

	// Group by Path
	// 按 Path 分组
	grouped := make(map[string][]*domain.Note)
	for _, n := range notes {
		grouped[n.Path] = append(grouped[n.Path], n)
	}

	for _, list := range grouped {
		if len(list) <= 1 {
			continue
		}

		// Retention rules:
		// 保留规则：
		// 1. Prioritize records with Action != delete (create and modify are both active)
		// 1. 优先保留 Action != delete 的记录（create 与 modify 同为活跃态）
		// 2. If multiple active (or deleted) records exist, keep the one with the largest UpdatedTimestamp (latest)
		// 2. 如果有多个同态记录，保留 UpdatedTimestamp 最大（最新）的一条
		// 3. If timestamps are identical, keep the record with the largest ID
		// 3. 如果时间戳一致，保留 ID 最大的记录

		var bestNote *domain.Note
		for _, n := range list {
			if bestNote == nil {
				bestNote = n
				continue
			}

			// Comparison logic: create and modify are both active states
			// 比较逻辑：create 与 modify 同为活跃态，按 UpdatedTimestamp DESC, ID DESC 决胜
			isBetter := false
			nActive := n.Action != domain.NoteActionDelete
			bestActive := bestNote.Action != domain.NoteActionDelete
			if nActive && !bestActive {
				isBetter = true
			} else if nActive == bestActive {
				if n.UpdatedTimestamp > bestNote.UpdatedTimestamp {
					isBetter = true
				} else if n.UpdatedTimestamp == bestNote.UpdatedTimestamp && n.ID > bestNote.ID {
					isBetter = true
				}
			}

			if isBetter {
				bestNote = n
			}
		}

		// Delete all records except the bestNote
		// 删除非 bestNote 的所有记录
		for _, n := range list {
			if n.ID != bestNote.ID {
				// Clear singleflight cache to prevent residual data
				// 清除 singleflight 缓存，防止残留
				s.sf.Forget(fmt.Sprintf("modify_or_create_%d_%d_%s", uid, vaultID, n.PathHash))
				s.sf.Forget(fmt.Sprintf("rename_%d_%d_%s", uid, vaultID, n.PathHash))

				_ = s.noteRepo.Delete(ctx, n.ID, vaultID, uid)
			}
		}
	}

	return nil
}

// CleanDuplicateNotesAll 清理所有用户的重复笔记记录
func (s *noteService) CleanDuplicateNotesAll(ctx context.Context) error {
	uids, err := s.userRepo.GetAllUIDs(ctx)
	if err != nil {
		return err
	}

	for _, uid := range uids {
		vaults, err := s.vaultService.List(ctx, uid)
		if err != nil {
			continue
		}
		for _, vault := range vaults {
			_ = s.CleanDuplicateNotes(ctx, uid, vault.ID)
		}
	}
	return nil
}

// Ensure noteService implements NoteService interface
// 确保 noteService 实现了 NoteService interface
var _ NoteService = (*noteService)(nil)
