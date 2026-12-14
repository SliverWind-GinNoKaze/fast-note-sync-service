package writequeue

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManager_ExecuteSequential(t *testing.T) {
	manager := New(&Config{QueueCapacity: 10, WriteTimeout: time.Second}, nil)
	defer manager.Shutdown(context.Background())

	var counter atomic.Int32
	var sequentialCheck []int32

	// We submit 3 write jobs for the SAME identifier
	// Since write queue is per-user, they MUST execute one after another in FIFO
	err1 := manager.Execute(context.Background(), "user-1", func() error {
		sequentialCheck = append(sequentialCheck, counter.Add(1))
		return nil
	})
	assert.NoError(t, err1)

	err2 := manager.Execute(context.Background(), "user-1", func() error {
		sequentialCheck = append(sequentialCheck, counter.Add(1))
		return nil
	})
	assert.NoError(t, err2)

	assert.Equal(t, []int32{1, 2}, sequentialCheck)
}

func TestManager_MultipleUsers(t *testing.T) {
	manager := New(&Config{QueueCapacity: 10, WriteTimeout: time.Second}, nil)
	defer manager.Shutdown(context.Background())

	ch := make(chan bool, 2)

	// They don't block each other
	go func() {
		manager.Execute(context.Background(), "user-1", func() error {
			time.Sleep(50 * time.Millisecond)
			return nil
		})
		ch <- true
	}()

	go func() {
		manager.Execute(context.Background(), "user-2", func() error {
			time.Sleep(10 * time.Millisecond)
			return nil
		})
		ch <- true
	}()

	<-ch
	<-ch
	// It should reach here cleanly
}

func TestManager_Shutdown(t *testing.T) {
	manager := New(&Config{QueueCapacity: 10, WriteTimeout: time.Second}, nil)

	manager.Shutdown(context.Background())
	assert.True(t, manager.IsClosed())

	err := manager.Execute(context.Background(), "user-1", func() error { return nil })
	assert.Equal(t, ErrWriteQueueClosed, err)
}

func TestManager_StressConcurrentExecuteCleanupAndSerialInvariant(t *testing.T) {
	manager := New(&Config{
		QueueCapacity: 256,
		WriteTimeout:  5 * time.Second,
		IdleTimeout:   2 * time.Millisecond,
	}, nil)
	defer func() {
		require.NoError(t, manager.Shutdown(context.Background()))
	}()

	const numKeys = 4
	const workersPerKey = 12
	const opsPerWorker = 40

	var activePerKey [numKeys]atomic.Int32
	var overlapDetected atomic.Bool
	var completedOps atomic.Int64
	var timeoutOps atomic.Int64

	stopCleanup := make(chan struct{})
	var cleanupWg sync.WaitGroup
	cleanupWg.Add(1)
	go func() {
		defer cleanupWg.Done()
		for {
			select {
			case <-stopCleanup:
				return
			default:
				manager.doCleanup()
				time.Sleep(200 * time.Microsecond)
			}
		}
	}()

	var wg sync.WaitGroup
	for k := 0; k < numKeys; k++ {
		keyIdx := k
		keyName := fmt.Sprintf("user-%d", keyIdx)
		for w := 0; w < workersPerKey; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < opsPerWorker; i++ {
					err := manager.Execute(context.Background(), keyName, func() error {
						if activePerKey[keyIdx].Add(1) > 1 {
							overlapDetected.Store(true)
						}
						time.Sleep(50 * time.Microsecond)
						activePerKey[keyIdx].Add(-1)
						completedOps.Add(1)
						return nil
					})
					if err == ErrWriteTimeout {
						timeoutOps.Add(1)
					} else {
						assert.NoError(t, err)
					}
					if i%7 == 0 {
						// Give idle cleanup a chance to recycle the queue between bursts
						time.Sleep(3 * time.Millisecond)
					}
				}
			}()
		}
	}

	wg.Wait()
	close(stopCleanup)
	cleanupWg.Wait()

	assert.False(t, overlapDetected.Load(), "same-key operations ran concurrently, violating SQLite serial invariant")
	assert.Zero(t, timeoutOps.Load(), "writes must never time out due to TOCTOU with doCleanup")
	assert.Equal(t, int64(numKeys*workersPerKey*opsPerWorker), completedOps.Load())
}

func TestManager_StressConcurrentCleanupAndShutdown(t *testing.T) {
	for round := 0; round < 10; round++ {
		manager := New(&Config{
			QueueCapacity: 64,
			WriteTimeout:  2 * time.Second,
			IdleTimeout:   1 * time.Millisecond,
		}, nil)

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			key := fmt.Sprintf("key-%d", i%4)
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					err := manager.Execute(context.Background(), key, func() error {
						time.Sleep(100 * time.Microsecond)
						return nil
					})
					if err != nil && err != ErrWriteQueueClosed && err != ErrWriteQueueFull {
						t.Errorf("unexpected error: %v", err)
					}
				}
			}()
		}

		// Hammer doCleanup concurrently with Shutdown
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					manager.doCleanup()
					time.Sleep(100 * time.Microsecond)
				}
			}()
		}

		time.Sleep(3 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		require.NoError(t, manager.Shutdown(ctx))
		cancel()

		wg.Wait()
		assert.True(t, manager.IsClosed())
		assert.Equal(t, 0, manager.QueueCount())
	}
}
