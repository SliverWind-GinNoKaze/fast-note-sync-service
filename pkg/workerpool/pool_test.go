package workerpool

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPool_Submit(t *testing.T) {
	pool := New(&Config{MaxWorkers: 2, QueueSize: 10}, nil)
	defer pool.Shutdown(context.Background())

	var counter atomic.Int32

	// Submit multiple tasks
	for i := 0; i < 5; i++ {
		err := pool.Submit(context.Background(), func(ctx context.Context) error {
			time.Sleep(10 * time.Millisecond) // Simulate work
			counter.Add(1)
			return nil
		})
		assert.NoError(t, err)
	}

	assert.Equal(t, int32(5), counter.Load())
}

func TestPool_SubmitAsync(t *testing.T) {
	pool := New(&Config{MaxWorkers: 2, QueueSize: 10}, nil)
	defer pool.Shutdown(context.Background())

	var counter atomic.Int32

	for i := 0; i < 5; i++ {
		err := pool.SubmitAsync(context.Background(), func(ctx context.Context) error {
			time.Sleep(10 * time.Millisecond) // Simulate work
			counter.Add(1)
			return nil
		})
		assert.NoError(t, err)
	}

	// Because it's async, we shouldn't measure instantly, so wait for all to finish
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, int32(5), counter.Load())
}

func TestPool_Shutdown(t *testing.T) {
	pool := New(&Config{MaxWorkers: 2, QueueSize: 10}, nil)

	err := pool.Shutdown(context.Background())
	assert.NoError(t, err)

	assert.True(t, pool.IsClosed())

	errSubmit := pool.Submit(context.Background(), func(ctx context.Context) error { return nil })
	assert.Equal(t, ErrWorkerPoolClosed, errSubmit)
}

func TestPool_ConcurrentSubmitAndShutdownNoPanic(t *testing.T) {
	for round := 0; round < 10; round++ {
		pool := New(&Config{MaxWorkers: 4, QueueSize: 32}, nil)

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					var err error
					if (id+j)%2 == 0 {
						err = pool.Submit(context.Background(), func(ctx context.Context) error {
							time.Sleep(100 * time.Microsecond)
							return nil
						})
					} else {
						err = pool.SubmitAsync(context.Background(), func(ctx context.Context) error {
							time.Sleep(100 * time.Microsecond)
							return nil
						})
					}
					if err != nil && err != ErrWorkerPoolClosed && err != ErrWorkerPoolFull {
						t.Errorf("unexpected error: %v", err)
					}
				}
			}(i)
		}

		time.Sleep(time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		require.NoError(t, pool.Shutdown(ctx))
		cancel()

		wg.Wait()
		assert.True(t, pool.IsClosed())
		// Verify context was cancelled on normal shutdown
		select {
		case <-pool.ctx.Done():
		default:
			t.Fatal("expected pool context to be cancelled on normal shutdown")
		}
	}
}

func TestPool_PanicRecovery(t *testing.T) {
	pool := New(&Config{MaxWorkers: 2, QueueSize: 10}, nil)
	defer func() {
		require.NoError(t, pool.Shutdown(context.Background()))
	}()

	// Sync Submit panicking task must return an error and NOT hang or crash the process
	err := pool.Submit(context.Background(), func(ctx context.Context) error {
		panic("boom sync")
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom sync")

	// Async SubmitAsync panicking task must NOT crash the worker
	err = pool.SubmitAsync(context.Background(), func(ctx context.Context) error {
		panic("boom async")
	})
	require.NoError(t, err)

	// Subsequent tasks must still run cleanly and activeCount must return to 0
	var ran atomic.Bool
	err = pool.Submit(context.Background(), func(ctx context.Context) error {
		ran.Store(true)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, ran.Load())
	assert.Eventually(t, func() bool {
		return pool.ActiveCount() == 0
	}, time.Second, 5*time.Millisecond)
}
