// Package writequeue provides Per-User Write Queue implementation
// Package writequeue 提供 Per-User Write Queue 实现
// Used to serialize SQLite write operations for the same identifier to solve "database is locked" issue
// 用于串行化同一标识的 SQLite 写操作，解决 "database is locked" 问题
package writequeue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
)

// Error definitions
// 错误定义
var (
	// ErrWriteQueueFull returned when write queue is full
	// ErrWriteQueueFull 当写队列已满时返回
	ErrWriteQueueFull = errors.New("write queue is full")
	// ErrWriteQueueClosed returned when write queue manager is closed
	// ErrWriteQueueClosed 当写队列管理器已关闭时返回
	ErrWriteQueueClosed = errors.New("write queue is closed")
	// ErrWriteTimeout returned when write operation timeout
	// ErrWriteTimeout 当写操作超时时返回
	ErrWriteTimeout = errors.New("write operation timeout")
)

// Config write queue configuration
// Config 写队列配置
type Config struct {
	// QueueCapacity per-queue capacity, default 100
	// QueueCapacity 每队列容量，默认 100
	QueueCapacity int
	// WriteTimeout write operation timeout, default 30 seconds
	// WriteTimeout 写操作超时时间，默认 30 秒
	WriteTimeout time.Duration
	// IdleTimeout idle cleanup timeout, default 10 minutes
	// IdleTimeout 空闲清理超时时间，默认 10 分钟
	IdleTimeout time.Duration
}

// DefaultConfig returns default configuration
// DefaultConfig 返回默认配置
func DefaultConfig() Config {
	return Config{
		QueueCapacity: 100,
		WriteTimeout:  30 * time.Second,
		IdleTimeout:   10 * time.Minute,
	}
}

// writeOp write operation
// writeOp 写操作
type writeOp struct {
	ctx    context.Context
	fn     func() error
	result chan error
}

// userWriteQueue single write queue
// userWriteQueue 单标识写队列
type userWriteQueue struct {
	key      string
	ch       chan writeOp
	lastUsed atomic.Int64
	inFlight atomic.Int32

	// closed is protected by Manager.mu.
	closed bool

	// stopOnce guarantees stopCh is closed at most once across doCleanup and Shutdown.
	stopOnce sync.Once
	stopCh   chan struct{}

	// doneCh is closed by the worker goroutine only after all queued ops are drained
	// and the queue entry has been removed from Manager.queues.
	doneCh chan struct{}
}

func (q *userWriteQueue) stop() {
	q.stopOnce.Do(func() {
		close(q.stopCh)
	})
}

// Manager manages write queues for all identifiers
// Manager 管理所有标识的写队列
type Manager struct {
	config Config
	logger *zap.Logger

	mu     sync.Mutex
	closed bool
	queues map[string]*userWriteQueue

	ctx    context.Context
	cancel context.CancelFunc

	workerWg sync.WaitGroup

	// Cleanup goroutine control
	// 清理 goroutine 控制
	cleanupWg   sync.WaitGroup
	cleanupDone chan struct{}
}

// New creates write queue manager
// New 创建写队列管理器
// cfg: configuration, if nil use default configuration
// cfg: 配置，如果为 nil 则使用默认配置
// logger: zap logger, if nil use nop logger
// logger: zap 日志器，如果为 nil 则使用 nop logger
func New(cfg *Config, logger *zap.Logger) *Manager {
	if cfg == nil {
		defaultCfg := DefaultConfig()
		cfg = &defaultCfg
	}

	// Apply default values
	// 应用默认值
	if cfg.QueueCapacity <= 0 {
		cfg.QueueCapacity = 100
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 30 * time.Second
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 10 * time.Minute
	}

	if logger == nil {
		logger = zap.NewNop()
	}

	ctx, cancel := context.WithCancel(context.Background())

	m := &Manager{
		config:      *cfg,
		logger:      logger,
		queues:      make(map[string]*userWriteQueue),
		ctx:         ctx,
		cancel:      cancel,
		closed:      false,
		cleanupDone: make(chan struct{}),
	}

	// Start idle queue cleanup goroutine
	// 启动空闲队列清理 goroutine
	m.cleanupWg.Add(1)
	go m.cleanupIdleQueues()

	m.logger.Info("write queue manager started",
		zap.Int("queueCapacity", cfg.QueueCapacity),
		zap.Duration("writeTimeout", cfg.WriteTimeout),
		zap.Duration("idleTimeout", cfg.IdleTimeout))

	return m
}

// Execute executes write operation
// Write operations will be executed serially, same identifier's write operations are processed in FIFO order
// Execute 执行写操作
// 写操作会被串行化执行，同一标识的写操作按 FIFO 顺序处理
func (m *Manager) Execute(ctx context.Context, key string, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Create write operation
	// 创建写操作
	result := make(chan error, 1)
	op := writeOp{
		ctx:    ctx,
		fn:     fn,
		result: result,
	}

	// Atomically lookup/create queue and enqueue while holding m.mu.
	// If an existing queue for this key is currently shutting down, wait for its
	// worker to exit completely before creating a replacement worker so that the
	// per-key serial execution invariant is strictly preserved.
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return ErrWriteQueueClosed
		}

		queue := m.queues[key]
		if queue != nil && queue.closed {
			doneCh := queue.doneCh
			m.mu.Unlock()

			select {
			case <-doneCh:
				continue
			case <-ctx.Done():
				return ctx.Err()
			case <-m.ctx.Done():
				return ErrWriteQueueClosed
			}
		}

		if queue == nil {
			queue = &userWriteQueue{
				key:    key,
				ch:     make(chan writeOp, m.config.QueueCapacity),
				stopCh: make(chan struct{}),
				doneCh: make(chan struct{}),
			}
			queue.lastUsed.Store(time.Now().UnixNano())
			m.queues[key] = queue
			m.workerWg.Add(1)
			go m.worker(queue)

			m.logger.Debug("created write queue for identifier",
				zap.String("key", key),
				zap.Int("capacity", m.config.QueueCapacity))
		}

		queue.lastUsed.Store(time.Now().UnixNano())

		select {
		case queue.ch <- op:
			m.mu.Unlock()
		default:
			m.mu.Unlock()
			return ErrWriteQueueFull
		}
		break
	}

	// Wait for result or timeout
	// 等待结果或超时
	timeout := m.config.WriteTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < timeout {
			timeout = remaining
		}
	}
	if timeout < 0 {
		timeout = 0
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ErrWriteTimeout
	case <-m.ctx.Done():
		return ErrWriteQueueClosed
	}
}

// maxBatchDrain caps how many additional already-queued ops a worker will pull and
// execute back-to-back after handling the op that woke it up, before returning to
// select. This only saves the per-op channel-wakeup/scheduling overhead when a queue
// has a backlog; it does not merge ops into a single DB transaction. Ops still execute
// one at a time, in FIFO order, each with its own independent error/result.
// maxBatchDrain 限制 worker 在处理完唤醒它的那个 op 后，一次性连续拉取并执行的
// 已排队 op 上限，避免重新进入 select 的唤醒/调度开销（仅在队列有积压时生效）。
// 不会把多个 op 合并进同一个数据库事务；每个 op 仍然按 FIFO 顺序逐个独立执行，
// 各自拥有独立的 error/result。
const maxBatchDrain = 50

// worker worker goroutine handling single write queue
// worker 处理单队列的 worker goroutine
func (m *Manager) worker(queue *userWriteQueue) {
	defer func() {
		m.mu.Lock()
		queue.closed = true
		if m.queues[queue.key] == queue {
			delete(m.queues, queue.key)
		}
		m.mu.Unlock()

		close(queue.doneCh)
		m.workerWg.Done()

		m.logger.Debug("write queue worker stopped",
			zap.String("key", queue.key))
	}()

	for {
		select {
		case <-m.ctx.Done():
			// Manager closed, handle remaining operations
			// 管理器关闭，处理剩余操作
			m.drainQueue(queue)
			return
		case <-queue.stopCh:
			// Queue stopped
			// 队列被停止
			m.drainQueue(queue)
			return
		case op, ok := <-queue.ch:
			if !ok {
				return
			}
			m.executeOp(queue, op)
			// 非阻塞地把同一队列中已经排队等待的后续 op 一并执行掉（上限 maxBatchDrain-1），
			// 减少每个 op 都要重新进入 select 的调度开销；FIFO 顺序与逐 op 独立 error 隔离不变
			m.drainBatch(queue, maxBatchDrain-1)
		}
	}
}

// drainBatch non-blockingly pulls up to n already-queued ops and executes them one by
// one, in FIFO order. Stops early once the channel has no more ready ops.
// drainBatch 非阻塞地从队列中取出最多 n 个已排队的 op 并按 FIFO 顺序逐个执行。
// 一旦 channel 中暂无就绪 op 立即停止。
func (m *Manager) drainBatch(queue *userWriteQueue, n int) {
	for i := 0; i < n; i++ {
		select {
		case op, ok := <-queue.ch:
			if !ok {
				return
			}
			m.executeOp(queue, op)
		default:
			return
		}
	}
}

// executeOp executes single write operation
// executeOp 执行单个写操作
func (m *Manager) executeOp(queue *userWriteQueue, op writeOp) {
	queue.inFlight.Add(1)
	defer func() {
		queue.lastUsed.Store(time.Now().UnixNano())
		queue.inFlight.Add(-1)
	}()

	queue.lastUsed.Store(time.Now().UnixNano())

	// Check if context is cancelled
	// 检查 context 是否已取消
	select {
	case <-op.ctx.Done():
		op.result <- op.ctx.Err()
		return
	default:
	}

	// Execute write operation
	// 执行写操作
	err := op.fn()

	// Send result
	// 发送结果
	select {
	case op.result <- err:
	default:
		// result channel is closed or full
		// result channel 已关闭或已满
	}
}

// drainQueue drains remaining operations in queue
// drainQueue 排空队列中的剩余操作
func (m *Manager) drainQueue(queue *userWriteQueue) {
	for {
		select {
		case op, ok := <-queue.ch:
			if !ok {
				return
			}
			m.executeOp(queue, op)
		default:
			return
		}
	}
}

// cleanupIdleQueues regularly cleans up idle queues
// cleanupIdleQueues 定期清理空闲队列
func (m *Manager) cleanupIdleQueues() {
	defer m.cleanupWg.Done()

	interval := m.config.IdleTimeout / 2
	if interval <= 0 {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.cleanupDone:
			return
		case <-ticker.C:
			m.doCleanup()
		}
	}
}

// doCleanup performs one cleanup
// doCleanup 执行一次清理
func (m *Manager) doCleanup() {
	now := time.Now().UnixNano()
	idleThreshold := m.config.IdleTimeout.Nanoseconds()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return
	}

	for key, queue := range m.queues {
		if queue.closed {
			continue
		}

		// Check if idle timeout and no pending or in-flight operations
		// 检查是否空闲超时且无排队或正在执行的操作
		lastUsed := queue.lastUsed.Load()
		if now-lastUsed > idleThreshold && len(queue.ch) == 0 && queue.inFlight.Load() == 0 {
			m.logger.Debug("cleaning up idle write queue",
				zap.String("key", key),
				zap.Duration("idleTime", time.Duration(now-lastUsed)))

			// Mark closed and notify worker to stop.
			// Keep the entry in m.queues until the worker exits so concurrent Execute
			// calls wait on queue.doneCh before spawning a replacement worker.
			queue.closed = true
			queue.stop()
		}
	}
}

// Shutdown closes write queue manager, waits for all operations to complete
// ctx is used to control shutdown timeout
// Shutdown 关闭写队列管理器，等待所有操作完成
// ctx 用于控制关闭超时
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	for _, queue := range m.queues {
		queue.closed = true
		queue.stop()
	}
	m.mu.Unlock()

	m.logger.Info("write queue manager shutting down")

	// Stop cleanup goroutine
	// 停止清理 goroutine
	close(m.cleanupDone)

	// Wait for all workers and cleanup goroutine to complete
	// 等待所有队列的 worker 和清理 goroutine 完成
	done := make(chan struct{})
	go func() {
		m.workerWg.Wait()
		m.cleanupWg.Wait()
		close(done)
	}()

	select {
	case <-done:
		m.logger.Info("write queue manager shutdown completed")
		m.cancel()
		return nil
	case <-ctx.Done():
		m.logger.Warn("write queue manager shutdown timeout, forcing cancellation")
		m.cancel()
		return ctx.Err()
	}
}

// QueueCount returns current active queue count
// QueueCount 返回当前活跃队列数量
func (m *Manager) QueueCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	count := 0
	for _, queue := range m.queues {
		if !queue.closed {
			count++
		}
	}
	return count
}

// QueuedCount returns number of operations waiting in specific queue
// QueuedCount 返回指定队列中等待的操作数
func (m *Manager) QueuedCount(key string) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	if queue, ok := m.queues[key]; ok && !queue.closed {
		return len(queue.ch)
	}
	return 0
}

// IsClosed returns if manager is closed
// IsClosed 返回管理器是否已关闭
func (m *Manager) IsClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// Metrics write queue manager metrics
// Metrics 写队列管理器指标
type Metrics struct {
	QueueCapacity int
	ActiveQueues  int
	IsClosed      bool
}

// GetMetrics gets current metrics
// GetMetrics 获取当前指标
func (m *Manager) GetMetrics() Metrics {
	m.mu.Lock()
	defer m.mu.Unlock()

	active := 0
	for _, queue := range m.queues {
		if !queue.closed {
			active++
		}
	}
	return Metrics{
		QueueCapacity: m.config.QueueCapacity,
		ActiveQueues:  active,
		IsClosed:      m.closed,
	}
}
