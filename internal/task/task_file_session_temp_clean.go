package task

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"go.uber.org/zap"
)

const defaultTempCleanMaxAge = 2 * time.Hour

// FileSessionTempCleanTask 临时文件清理任务
type FileSessionTempCleanTask struct {
	firstRun bool
	app      *app.App
	logger   *zap.Logger
	tempPath string
	maxAge   time.Duration
}

// Name 任务名称
func (t *FileSessionTempCleanTask) Name() string {
	return "FileSessionTempClean"
}

// LoopInterval 执行间隔 (0 表示不进行周期性执行)
func (t *FileSessionTempCleanTask) LoopInterval() time.Duration {
	return 0
}

// IsStartupRun 是否立即执行一次
func (t *FileSessionTempCleanTask) IsStartupRun() bool {
	return true
}

// Run 执行清理任务
func (t *FileSessionTempCleanTask) Run(ctx context.Context) error {
	t.firstRun = false

	tempDir := t.tempPath
	if tempDir == "" {
		tempDir = "storage/temp"
	}

	// 确保临时目录存在（统一使用 0755 权限）
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		t.logger.Error("task log",
			zap.String("task", t.Name()),
			zap.String("path", tempDir),
			zap.Error(err))
		return err
	}

	maxAge := t.maxAge
	if maxAge <= 0 {
		maxAge = defaultTempCleanMaxAge
	}
	cutoff := time.Now().Add(-maxAge)

	// 仅清理超过阈值的陈旧临时文件/子目录，避免误删刚启动的活跃上传会话
	removed, _, err := cleanStaleTempDir(ctx, tempDir, cutoff)
	if err != nil {
		t.logger.Error("task log",
			zap.String("task", t.Name()),
			zap.String("type", "startupRun"),
			zap.String("path", tempDir),
			zap.String("msg", "failed"),
			zap.Error(err))
		return err
	}

	t.logger.Info("task log",
		zap.String("task", t.Name()),
		zap.String("type", "startupRun"),
		zap.Int("removedCount", removed),
		zap.String("msg", "success"))

	return nil
}

// cleanStaleTempDir recursively deletes files older than cutoff under dir and removes
// subdirectories that become empty (and had no fresh files). Returns (removedCount, hasFresh, error).
func cleanStaleTempDir(ctx context.Context, dir string, cutoff time.Time) (int, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, err
	}

	removed := 0
	hasFresh := false

	for _, entry := range entries {
		if ctx.Err() != nil {
			return removed, hasFresh, ctx.Err()
		}

		fullPath := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return removed, hasFresh, err
		}

		if entry.IsDir() {
			origModTime := info.ModTime()
			subRemoved, subHasFresh, err := cleanStaleTempDir(ctx, fullPath, cutoff)
			removed += subRemoved
			if err != nil {
				return removed, hasFresh || subHasFresh, err
			}
			if subHasFresh {
				hasFresh = true
				continue
			}
			// Remove subdirectory only if it is now empty and either had stale entries cleaned
			// or was already empty and older than cutoff.
			remaining, readErr := os.ReadDir(fullPath)
			if readErr == nil && len(remaining) == 0 && (subRemoved > 0 || origModTime.Before(cutoff)) {
				if rmErr := os.Remove(fullPath); rmErr == nil {
					removed++
				}
			} else {
				hasFresh = true
			}
			continue
		}

		if info.ModTime().Before(cutoff) {
			if rmErr := os.Remove(fullPath); rmErr != nil && !os.IsNotExist(rmErr) {
				return removed, hasFresh, rmErr
			}
			removed++
		} else {
			hasFresh = true
		}
	}

	return removed, hasFresh, nil
}

// NewFileSessionTempCleanTask 创建临时文件清理任务
func NewFileSessionTempCleanTask(appContainer *app.App) (Task, error) {
	return &FileSessionTempCleanTask{
		firstRun: true,
		app:      appContainer,
		logger:   appContainer.Logger(),
		tempPath: appContainer.Config().App.TempPath,
		maxAge:   defaultTempCleanMaxAge,
	}, nil
}

func init() {
	RegisterWithApp(func(appContainer *app.App) (Task, error) {
		return NewFileSessionTempCleanTask(appContainer)
	})
}
