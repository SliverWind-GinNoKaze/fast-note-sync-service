package cmd

import (
	"context"
	"crypto/sha256"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	internalApp "github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/fileurl"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"

	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

type configFileSnapshot struct {
	modTimeUnixNano int64
	size            int64
	hasHash         bool
	hash            [32]byte
}

func snapshotConfigFile(path string) (configFileSnapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return configFileSnapshot{}, err
	}
	snap := configFileSnapshot{
		modTimeUnixNano: info.ModTime().UnixNano(),
		size:            info.Size(),
	}
	if info.Mode().IsRegular() && info.Size() <= 1<<20 {
		if data, readErr := os.ReadFile(path); readErr == nil {
			snap.hasHash = true
			snap.hash = sha256.Sum256(data)
		}
	}
	return snap, nil
}

func configSnapshotChanged(prev, cur configFileSnapshot) bool {
	if prev.hasHash && cur.hasHash {
		return prev.hash != cur.hash
	}
	return prev.modTimeUnixNano != cur.modTimeUnixNano || prev.size != cur.size
}

// configFileWatcher polls a single config file using a context-cancelable ticker so
// graceful shutdown (SIGTERM / smooth restart) stops immediately instead of blocking
// for the full poll interval.
type configFileWatcher struct {
	cancel   context.CancelFunc
	done     chan struct{}
	stopOnce sync.Once
}

func startConfigFileWatcher(path string, interval time.Duration, onChange func(), getLogger func() *zap.Logger) *configFileWatcher {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	logFn := func() *zap.Logger {
		if getLogger != nil {
			if lg := getLogger(); lg != nil {
				return lg
			}
		}
		if bootstrapLogger != nil {
			return bootstrapLogger
		}
		return zap.NewNop()
	}

	ctx, cancel := context.WithCancel(context.Background())
	w := &configFileWatcher{
		cancel: cancel,
		done:   make(chan struct{}),
	}

	baseline, err := snapshotConfigFile(path)
	hasBaseline := err == nil
	if err != nil && !os.IsNotExist(err) {
		logFn().Error("config watcher file error", zap.Error(err))
	}

	go func() {
		defer close(w.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				if bootstrapLogger != nil {
					bootstrapLogger.Info("config watcher closed")
				}
				return
			case <-ticker.C:
				cur, err := snapshotConfigFile(path)
				if err != nil {
					if !os.IsNotExist(err) {
						logFn().Error("config watcher error", zap.Error(err))
					}
					continue
				}
				if !hasBaseline {
					baseline = cur
					hasBaseline = true
					continue
				}
				if configSnapshotChanged(baseline, cur) {
					baseline = cur
					logFn().Info("config watcher change detected", zap.String("event", "WRITE"), zap.String("file", path))
					if onChange != nil {
						onChange()
					}
				}
			}
		}
	}()

	return w
}

// Close cancels the watcher loop and waits for its goroutine to exit.
// It is idempotent and returns immediately without waiting for the poll interval.
func (w *configFileWatcher) Close() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		w.cancel()
	})
	<-w.done
}

type runFlags struct {
	dir     string // Project root directory // 项目根目录
	port    string // Startup port // 启动端口
	runMode string // Startup mode // 启动模式
	config  string // Specified configuration file path // 指定要使用的配置文件路径
}

func init() {
	runEnv := new(runFlags)

	var runCommand = &cobra.Command{
		Use:   "run [-c config_file] [-d working_dir] [-p port]",
		Short: "Run service",
		Run: func(cmd *cobra.Command, args []string) {
			if len(runEnv.dir) > 0 {
				err := os.Chdir(runEnv.dir)
				if err != nil {
					bootstrapLogger.Error("failed to change the current working directory", zap.Error(err))
				}
				bootstrapLogger.Info("working directory changed", zap.String("dir", runEnv.dir))
			}

			if len(runEnv.config) <= 0 {
				if fileurl.IsExist("config/config-dev.yaml") {
					runEnv.config = "config/config-dev.yaml"
				} else if fileurl.IsExist("config.yaml") {
					runEnv.config = "config.yaml"
				} else if fileurl.IsExist("config/config.yaml") {
					runEnv.config = "config/config.yaml"
				} else {

					bootstrapLogger.Warn("config file not found, creating default config")
					runEnv.config = "config/config.yaml"

					configDefault = strings.Replace(configDefault, "fast-note-sync-Auth-Token", util.GetRandomString(32), 1)

					if err := fileurl.CreatePath(runEnv.config, os.ModePerm); err != nil {
						bootstrapLogger.Error("config file auto create error", zap.Error(err))
						return
					}

					file, err := os.OpenFile(runEnv.config, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0666)
					if err != nil {
						bootstrapLogger.Error("config file auto create error", zap.Error(err))
						return
					}
					defer file.Close()
					_, err = file.WriteString(configDefault)
					if err != nil {
						bootstrapLogger.Error("config file auto create writing error", zap.Error(err))
						return
					}
					bootstrapLogger.Info("config file auto create successfully", zap.String("path", runEnv.config))

				}
			}

			s, err := NewServer(runEnv)
			if err != nil {
				bootstrapLogger.Error("api service start err", zap.Error(err))
				return
			}

			var activeLogger atomic.Pointer[zap.Logger]
			activeLogger.Store(s.logger)
			getLogger := func() *zap.Logger {
				if lg := activeLogger.Load(); lg != nil {
					return lg
				}
				return bootstrapLogger
			}

			configChanged := make(chan struct{}, 1)
			w := startConfigFileWatcher(runEnv.config, 5*time.Second, func() {
				select {
				case configChanged <- struct{}{}:
				default:
				}
			}, getLogger)
			defer w.Close()

			quit1 := make(chan os.Signal, 1)
			signal.Notify(quit1, syscall.SIGINT, syscall.SIGTERM)
			defer signal.Stop(quit1)

			serverRunning := true

			for {
				var upgradeCh <-chan string
				if serverRunning && s != nil && s.GetApp() != nil {
					upgradeCh = s.GetApp().UpgradeSignal
				}

				select {
				case <-quit1:
					if serverRunning && s != nil {
						s.logger.Info("Received shutdown signal, initiating graceful shutdown...")
						s.sc.SendCloseSignal(nil)
					} else {
						bootstrapLogger.Info("Received shutdown signal, exiting...")
					}
					// 等待并在处理后退出循环
					goto wait_and_exit
				case <-configChanged:
					getLogger().Info("Validating new config before reload...", zap.String("file", runEnv.config))
					if _, _, err := internalApp.LoadConfig(runEnv.config); err != nil {
						getLogger().Error("Config validation failed, keeping current service running", zap.Error(err))
						continue
					}

					if serverRunning && s != nil {
						s.logger.Info("Reloading server due to config change...")
						s.sc.SendCloseSignal(nil)
						if err := s.sc.WaitClosed(); err != nil {
							s.logger.Error("Failed to close old server during reload", zap.Error(err))
						}
						activeLogger.Store(bootstrapLogger)
						s.CloseLogger()
						serverRunning = false
					}

					// 重新初始化 server
					newS, err := NewServer(runEnv)
					if err != nil {
						bootstrapLogger.Error("failed to re-initialize service after config change", zap.Error(err))
						continue // 等待配置修复后的下一次触发
					}
					s = newS
					serverRunning = true
					activeLogger.Store(s.logger)
					s.logger.Info("Server re-initialized successfully")
					continue // 重新进入 select 监听新 s 的 UpgradeSignal
				case newBinaryPath := <-upgradeCh:
					s.logger.Info("Received upgrade/restart signal, starting smooth restart...", zap.String("newBinary", newBinaryPath))

					currentBinary, err := os.Executable()
					if err != nil {
						s.logger.Error("Failed to resolve current executable path, aborting upgrade", zap.Error(err))
						s.GetApp().Upgrades.ReplacementFailed(newBinaryPath)
						continue
					}
					isRestartOnly := newBinaryPath == currentBinary

					if !isRestartOnly {
						// 1. Perform file replacement (for upgrade)
						oldBinary := currentBinary + ".old"
						_ = os.Remove(oldBinary)
						if err := util.MoveFile(currentBinary, oldBinary); err != nil {
							s.logger.Error("Failed to backup current binary, keeping current service online", zap.Error(err))
							s.GetApp().Upgrades.ReplacementFailed(newBinaryPath)
							continue
						}
						if err := util.MoveFile(newBinaryPath, currentBinary); err != nil {
							s.logger.Error("Failed to replace binary, restoring backup and keeping current service online", zap.Error(err))
							if restoreErr := util.MoveFile(oldBinary, currentBinary); restoreErr != nil {
								s.logger.Error("Failed to restore original binary backup", zap.Error(restoreErr))
							}
							s.GetApp().Upgrades.ReplacementFailed(newBinaryPath)
							continue
						}
						if err := os.Chmod(currentBinary, 0755); err != nil {
							s.logger.Error("Failed to set executable permission", zap.Error(err))
						}

						// 1.1 Cleanup temp directory (where the tar.gz and temporary binary were)
						tempDir := filepath.Dir(newBinaryPath)
						if err := os.RemoveAll(tempDir); err != nil {
							s.logger.Warn("Failed to cleanup upgrade temp directory", zap.String("path", tempDir), zap.Error(err))
						}
					}

					// 2. Graceful shutdown (close servers, release ports)
					w.Close()
					s.sc.SendCloseSignal(nil)
					if err := s.sc.WaitClosed(); err != nil {
						s.logger.Error("Shutdown failed before restart", zap.Error(err))
					}
					activeLogger.Store(bootstrapLogger)
					s.CloseLogger()

					// 3. Restart
					env := os.Environ()
					args := os.Args
					if err := internalApp.RestartProcess(currentBinary, args, env); err != nil {
						bootstrapLogger.Error("Failed to restart process", zap.Error(err))
					}
					return // 退出主循环
				}
			}

		wait_and_exit:
			w.Close()
			// Wait for all shutdown handlers to complete (including App Container graceful shutdown)
			// 等待所有关闭处理器完成（包括 App Container 的优雅关闭）
			if serverRunning && s != nil {
				if err := s.sc.WaitClosed(); err != nil {
					s.logger.Error("Shutdown completed with error", zap.Error(err))
				} else {
					s.logger.Info("Service has been shut down gracefully.")
				}
				activeLogger.Store(bootstrapLogger)
				s.CloseLogger()
			}

		},
	}

	rootCmd.AddCommand(runCommand)
	fs := runCommand.Flags()
	fs.StringVarP(&runEnv.dir, "dir", "d", "", "run dir")
	fs.StringVarP(&runEnv.port, "port", "p", "", "run port")
	fs.StringVarP(&runEnv.runMode, "mode", "m", "", "run mode")
	fs.StringVarP(&runEnv.config, "config", "c", "", "config file")

}
