package task

import (
	"context"
	"sync"
	"time"

	"github.com/haierkeys/fast-note-sync-service/pkg/safe_close"
	"go.uber.org/zap"
)

// Task 定义任务接口
type Task interface {
	Name() string                  // 任务名称
	Run(ctx context.Context) error // 执行任务
	LoopInterval() time.Duration   // 执行间隔
	IsStartupRun() bool            // 是否立即执行一次
}

// Scheduler 任务调度器
type Scheduler struct {
	logger *zap.Logger
	tasks  []Task
	sc     *safe_close.SafeClose
}

// NewScheduler 创建任务调度器
func NewScheduler(logger *zap.Logger, sc *safe_close.SafeClose) *Scheduler {
	return &Scheduler{
		logger: logger,
		tasks:  make([]Task, 0),
		sc:     sc,
	}
}

// AddTask 添加任务
func (s *Scheduler) AddTask(task Task) {
	s.tasks = append(s.tasks, task)
}

// Start 启动所有任务
func (s *Scheduler) Start() {
	if len(s.tasks) == 0 {
		s.logger.Info("no tasks to schedule")
		return
	}

	s.logger.Info("tasks starting ", zap.Int("count", len(s.tasks)))

	for _, task := range s.tasks {
		s.startTask(task)
	}
}

// startTask 启动单个任务
func (s *Scheduler) startTask(task Task) {
	logger := s.logger
	if logger == nil {
		logger = zap.NewNop()
	}

	s.sc.Attach(func(done func(), closeSignal <-chan struct{}) {
		// Derive a cancellable loopCtx from closeSignal so both startup and periodic runs
		// can respond promptly to shutdown signals.
		// 将 closeSignal 转换为可取消的 loopCtx，传入启动与周期执行，支持优雅关闭。
		loopCtx, loopCancel := context.WithCancel(context.Background())

		var startupWg sync.WaitGroup

		// LIFO defer order:
		// 1. startupWg.Wait() runs first (so startup-only long-running tasks like NoteHistoryTask
		//    stay alive until closeSignal cancels loopCtx and they exit cleanly)
		// 2. loopCancel() runs second (cleans up the closeSignal bridge goroutine)
		// 3. done() runs last (signals SafeClose only after all goroutines for this task have exited)
		defer done()
		defer loopCancel()
		defer startupWg.Wait()

		go func() {
			select {
			case <-closeSignal:
				loopCancel()
			case <-loopCtx.Done():
			}
		}()

		// 如果任务需要立即执行
		if task.IsStartupRun() {
			logger.Info("task running", zap.String("name", task.Name()), zap.Bool("startupRun", true))
			startupWg.Add(1)
			go func() {
				defer startupWg.Done()
				defer func() {
					if r := recover(); r != nil {
						logger.Error("task startupRun panic",
							zap.String("name", task.Name()),
							zap.Any("panic", r),
							zap.Stack("stack"))
					}
				}()
				if err := task.Run(loopCtx); err != nil {
					logger.Error("task running error",
						zap.String("name", task.Name()),
						zap.Bool("startupRun", true),
						zap.Error(err))
				}
			}()
		}

		if task.LoopInterval() <= 0 {
			return
		}

		ticker := time.NewTicker(task.LoopInterval())
		defer ticker.Stop()

		// 定时执行
		for {
			select {
			case <-ticker.C:
				func() {
					defer func() {
						if r := recover(); r != nil {
							logger.Error("task loopRun panic",
								zap.String("name", task.Name()),
								zap.Any("panic", r),
								zap.Stack("stack"))
						}
					}()
					logger.Info("task running", zap.String("name", task.Name()), zap.Bool("loopRun", true))
					if err := task.Run(loopCtx); err != nil {
						logger.Error("task running error",
							zap.String("name", task.Name()),
							zap.Bool("loopRun", true),
							zap.Error(err))
					}
				}()
			case <-closeSignal:
				logger.Info("task stopped", zap.String("name", task.Name()), zap.Bool("loopRun", true))
				return
			}
		}
	})
}
