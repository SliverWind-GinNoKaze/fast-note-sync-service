package task

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	svcmocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/safe_close"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type stubTask struct {
	name       string
	interval   time.Duration
	startupRun bool
	runFn      func(ctx context.Context) error
}

func (s *stubTask) Name() string                  { return s.name }
func (s *stubTask) LoopInterval() time.Duration   { return s.interval }
func (s *stubTask) IsStartupRun() bool            { return s.startupRun }
func (s *stubTask) Run(ctx context.Context) error { return s.runFn(ctx) }

type stubSyncLogService struct {
	service.SyncLogService
	cleanupCalls atomic.Int32
}

func (s *stubSyncLogService) CleanupByTime(_ context.Context, _ int64) error {
	s.cleanupCalls.Add(1)
	return nil
}

type stubTokenService struct {
	service.TokenService
	mu              sync.Mutex
	cleanedUIDs     []int64
	cleanedIssueTyp []int
}

func (s *stubTokenService) CleanExpired(_ context.Context, uid int64, issueType int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanedUIDs = append(s.cleanedUIDs, uid)
	s.cleanedIssueTyp = append(s.cleanedIssueTyp, issueType)
	return nil
}

func TestScheduler_WaitsForStartupAndCancelsLoopCtx(t *testing.T) {
	t.Run("startup-only long-running task stays alive until shutdown and completes before WaitClosed returns", func(t *testing.T) {
		sc := safe_close.NewSafeClose()
		sched := NewScheduler(zap.NewNop(), sc)

		started := make(chan struct{})
		var cleanedUp atomic.Bool

		sched.AddTask(&stubTask{
			name:       "long_startup",
			interval:   0,
			startupRun: true,
			runFn: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				time.Sleep(30 * time.Millisecond)
				cleanedUp.Store(true)
				return nil
			},
		})
		sched.Start()

		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("startup task did not start")
		}

		// Task must still be alive (not prematurely cancelled!)
		time.Sleep(30 * time.Millisecond)
		assert.False(t, cleanedUp.Load(), "startup-only task must stay alive until shutdown")

		sc.SendCloseSignal(nil)
		require.NoError(t, sc.WaitClosed())
		assert.True(t, cleanedUp.Load(), "SafeClose must wait for startup goroutine to finish cleanup")
	})

	t.Run("periodic loopRun receives cancellable loopCtx", func(t *testing.T) {
		sc := safe_close.NewSafeClose()
		sched := NewScheduler(zap.NewNop(), sc)

		inLoop := make(chan struct{}, 1)
		var ctxCancelled atomic.Bool

		sched.AddTask(&stubTask{
			name:       "periodic_cancellable",
			interval:   15 * time.Millisecond,
			startupRun: false,
			runFn: func(ctx context.Context) error {
				select {
				case inLoop <- struct{}{}:
				default:
				}
				<-ctx.Done()
				ctxCancelled.Store(true)
				return ctx.Err()
			},
		})
		sched.Start()

		select {
		case <-inLoop:
		case <-time.After(2 * time.Second):
			t.Fatal("periodic task did not tick")
		}

		sc.SendCloseSignal(nil)
		require.NoError(t, sc.WaitClosed())
		assert.True(t, ctxCancelled.Load(), "periodic task Run must receive cancellable loopCtx")
	})
}

func TestDbCleanTask_RunsWithoutSoftDeleteRetentionAndCleansExpiredTokens(t *testing.T) {
	for _, retentionVal := range []string{"", "0"} {
		t.Run("SoftDeleteRetentionTime="+retentionVal, func(t *testing.T) {
			noteSvc := new(svcmocks.MockNoteService)
			fileSvc := new(svcmocks.MockFileService)
			settingSvc := new(svcmocks.MockSettingService)
			historySvc := new(svcmocks.MockNoteHistoryService)
			syncLogSvc := &stubSyncLogService{}
			userSvc := new(svcmocks.MockUserService)
			tokenSvc := &stubTokenService{}

			// SyncLog, duplicates, and expired tokens MUST still run
			noteSvc.On("CleanDuplicateNotesAll", mock.Anything).Return(nil).Once()
			fileSvc.On("CleanDuplicateFilesAll", mock.Anything).Return(nil).Once()
			userSvc.On("GetAllUIDs", mock.Anything).Return([]int64{1, 2}, nil).Once()

			testApp := app.NewTestApp(&app.Services{
				NoteService:        noteSvc,
				FileService:        fileSvc,
				SettingService:     settingSvc,
				NoteHistoryService: historySvc,
				SyncLogService:     syncLogSvc,
				UserService:        userSvc,
				TokenService:       tokenSvc,
			})
			testApp.Config().App.SoftDeleteRetentionTime = retentionVal
			testApp.Config().App.SyncLogRetentionTime = "30d"

			taskInst, err := NewDbCleanTask(testApp)
			require.NoError(t, err)
			require.NotNil(t, taskInst, "DbCleanTask must always be registered even when SoftDeleteRetentionTime is empty or 0")

			require.NoError(t, taskInst.Run(context.Background()))

			// Soft-delete physical purge must NOT be invoked when retentionDuration == 0
			noteSvc.AssertNotCalled(t, "CleanupByTime", mock.Anything, mock.Anything)
			fileSvc.AssertNotCalled(t, "CleanupByTime", mock.Anything, mock.Anything)
			settingSvc.AssertNotCalled(t, "CleanupByTime", mock.Anything, mock.Anything)
			historySvc.AssertNotCalled(t, "CleanupByTime", mock.Anything, mock.Anything, mock.Anything)

			assert.Equal(t, int32(1), syncLogSvc.cleanupCalls.Load())
			assert.Equal(t, []int64{1, 2}, tokenSvc.cleanedUIDs)
			assert.Equal(t, []int{0, 0}, tokenSvc.cleanedIssueTyp)

			noteSvc.AssertExpectations(t)
			fileSvc.AssertExpectations(t)
			userSvc.AssertExpectations(t)
		})
	}
}

func TestDbCleanTask_HistoryRetention(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured *int
		keep       int
	}{
		{"unlimited", new(int), 0},
		{"default", nil, 100},
		{"limited", new(5), 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := new(svcmocks.MockNoteHistoryService)
			if tc.keep > 0 {
				history.On("CleanupByTime", mock.Anything, mock.Anything, tc.keep).Return(nil).Once()
			}
			testApp := app.NewTestApp(&app.Services{NoteHistoryService: history})
			testApp.Config().App.SoftDeleteRetentionTime = "30d"
			testApp.Config().App.HistoryKeepVersions = tc.configured
			clean, err := NewDbCleanTask(testApp)
			require.NoError(t, err)
			require.Positive(t, clean.(*DbCleanTask).retentionDuration)
			require.NoError(t, clean.Run(context.Background()))
			if tc.keep == 0 {
				history.AssertNumberOfCalls(t, "CleanupByTime", 0)
			}
			history.AssertExpectations(t)
		})
	}
}

func TestFileSessionTempCleanTask_PreservesActiveAndCleansStale(t *testing.T) {
	tempDir := t.TempDir()
	now := time.Now()
	staleTime := now.Add(-3 * time.Hour)
	freshTime := now.Add(-5 * time.Minute)

	// 1. Fresh file at root -> keep
	freshFile := filepath.Join(tempDir, "fresh.tmp")
	require.NoError(t, os.WriteFile(freshFile, []byte("new"), 0o644))
	require.NoError(t, os.Chtimes(freshFile, freshTime, freshTime))

	// 2. Stale file at root -> remove
	staleFile := filepath.Join(tempDir, "stale.tmp")
	require.NoError(t, os.WriteFile(staleFile, []byte("old"), 0o644))
	require.NoError(t, os.Chtimes(staleFile, staleTime, staleTime))

	// 3. Active session subdir with fresh chunk -> keep both
	activeDir := filepath.Join(tempDir, "active_sess")
	require.NoError(t, os.MkdirAll(activeDir, 0o755))
	activeChunk := filepath.Join(activeDir, "chunk_0")
	require.NoError(t, os.WriteFile(activeChunk, []byte("uploading"), 0o644))
	require.NoError(t, os.Chtimes(activeChunk, freshTime, freshTime))

	// 4. Stale session subdir with only stale chunk -> remove both
	staleDir := filepath.Join(tempDir, "stale_sess")
	require.NoError(t, os.MkdirAll(staleDir, 0o755))
	staleChunk := filepath.Join(staleDir, "chunk_0")
	require.NoError(t, os.WriteFile(staleChunk, []byte("abandoned"), 0o644))
	require.NoError(t, os.Chtimes(staleChunk, staleTime, staleTime))
	require.NoError(t, os.Chtimes(staleDir, staleTime, staleTime))

	// 5. Mixed session subdir (1 stale + 1 fresh) -> remove stale chunk, keep fresh chunk & subdir
	mixedDir := filepath.Join(tempDir, "mixed_sess")
	require.NoError(t, os.MkdirAll(mixedDir, 0o755))
	mixedOld := filepath.Join(mixedDir, "old_chunk")
	mixedNew := filepath.Join(mixedDir, "new_chunk")
	require.NoError(t, os.WriteFile(mixedOld, []byte("old"), 0o644))
	require.NoError(t, os.WriteFile(mixedNew, []byte("new"), 0o644))
	require.NoError(t, os.Chtimes(mixedOld, staleTime, staleTime))
	require.NoError(t, os.Chtimes(mixedNew, freshTime, freshTime))

	// 6. Empty stale subdir -> remove
	emptyStaleDir := filepath.Join(tempDir, "empty_stale")
	require.NoError(t, os.MkdirAll(emptyStaleDir, 0o755))
	require.NoError(t, os.Chtimes(emptyStaleDir, staleTime, staleTime))

	// 7. Empty fresh subdir -> keep
	emptyFreshDir := filepath.Join(tempDir, "empty_fresh")
	require.NoError(t, os.MkdirAll(emptyFreshDir, 0o755))

	taskInst := &FileSessionTempCleanTask{
		firstRun: true,
		logger:   zap.NewNop(),
		tempPath: tempDir,
		maxAge:   defaultTempCleanMaxAge,
	}
	require.NoError(t, taskInst.Run(context.Background()))

	assert.FileExists(t, freshFile)
	assert.NoFileExists(t, staleFile)
	assert.FileExists(t, activeChunk)
	assert.NoDirExists(t, staleDir)
	assert.NoFileExists(t, mixedOld)
	assert.FileExists(t, mixedNew)
	assert.NoDirExists(t, emptyStaleDir)
	assert.DirExists(t, emptyFreshDir)

	// Verify fresh directory creation uses 0755 permissions
	if runtime.GOOS != "windows" {
		newDir := filepath.Join(t.TempDir(), "fresh_temp_root")
		taskNew := &FileSessionTempCleanTask{logger: zap.NewNop(), tempPath: newDir}
		require.NoError(t, taskNew.Run(context.Background()))
		info, err := os.Stat(newDir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
	}
}

func TestNoteHistoryTask_TimerPointerGuardAndResumeUsesMeta(t *testing.T) {
	t.Run("stale timer callback does not delete newer timer entry", func(t *testing.T) {
		historySvc := new(svcmocks.MockNoteHistoryService)
		historySvc.On("ProcessDelay", mock.Anything, int64(10), int64(1)).Return(nil).Once()

		testApp := app.NewTestApp(&app.Services{NoteHistoryService: historySvc})
		taskInst := &NoteHistoryTask{
			timers: make(map[string]*time.Timer),
			app:    testApp,
			logger: zap.NewNop(),
		}

		oldTimer := time.NewTimer(time.Hour)
		newTimer := time.NewTimer(time.Hour)
		defer oldTimer.Stop()
		defer newTimer.Stop()

		key := "1_10"
		taskInst.timers[key] = newTimer

		// Simulate oldTimer's callback firing AFTER newTimer replaced it in the map
		taskInst.handleNoteHistoryProcess(10, 1, key, oldTimer)

		taskInst.mu.Lock()
		assert.Same(t, newTimer, taskInst.timers[key], "stale callback must not remove newer timer")
		taskInst.mu.Unlock()
		historySvc.AssertExpectations(t)
	})

	t.Run("resumeTasks uses NoteRepo.ListContentUnchangedMeta when available", func(t *testing.T) {
		userSvc := new(svcmocks.MockUserService)
		noteSvc := new(svcmocks.MockNoteService)
		noteRepo := new(domainmocks.MockNoteRepository)

		userSvc.On("GetAllUIDs", mock.Anything).Return([]int64{7}, nil).Once()
		noteRepo.On("ListContentUnchangedMeta", mock.Anything, int64(7)).Return([]*domain.Note{
			{ID: 101},
			{ID: 102},
		}, nil).Once()

		testApp := app.NewTestApp(&app.Services{
			UserService: userSvc,
			NoteService: noteSvc,
		})
		testApp.Repositories = &app.Repositories{
			NoteRepo: noteRepo,
		}

		taskInst := &NoteHistoryTask{
			timers: make(map[string]*time.Timer),
			app:    testApp,
			logger: zap.NewNop(),
		}
		defer taskInst.cleanup()

		taskInst.resumeTasks(context.Background())

		noteRepo.AssertExpectations(t)
		noteSvc.AssertNotCalled(t, "ListNeedSnapshot", mock.Anything, mock.Anything)

		taskInst.mu.Lock()
		assert.Contains(t, taskInst.timers, "7_101")
		assert.Contains(t, taskInst.timers, "7_102")
		taskInst.mu.Unlock()
	})
}

func TestCheckVersionTask_FetchCNBVersionCtx_ChecksHTTPStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/error":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
		case "/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"tag_name":"v1.2.3","prerelease":false,"body":"notes","assets":[{"name":"app.zip","state":"uploaded"}]}]`))
		}
	}))
	defer srv.Close()

	testApp := app.NewTestApp(&app.Services{})
	testApp.Config().App.PullReleaseChannel = "stable"
	taskInst := &CheckVersionTask{app: testApp}

	_, err := taskInst.fetchCNBVersionCtx(context.Background(), srv.URL+"/error", "tok")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "429")

	releases, err := taskInst.fetchCNBVersionCtx(context.Background(), srv.URL+"/ok", "tok")
	require.NoError(t, err)
	require.Len(t, releases, 1)
	assert.Equal(t, "v1.2.3", releases[0].Version)
}

func TestBuildLinks_AlteredVsUpstream(t *testing.T) {
	releases := []pkgapp.HistoricalVersion{{Version: "v3.10.0", ChangelogContent: "notes"}}

	svcLink, svcCL, body := buildLinks(releases, true, true, true)
	assert.Equal(t, AlteredServiceRepoURL+"/releases/tag/3.10.0", svcLink)
	assert.Equal(t, AlteredServiceRepoURL+"/releases/download/3.10.0/changelog.txt", svcCL)
	assert.Equal(t, "notes", body)

	plugLink, plugCL, _ := buildLinks(releases, false, true, true)
	assert.Equal(t, AlteredPluginRepoURL+"/releases/tag/3.10.0", plugLink)
	assert.Equal(t, AlteredPluginRepoURL+"/releases/download/3.10.0/changelog.txt", plugCL)

	upLink, _, _ := buildLinks(releases, true, true, false)
	assert.Equal(t, ServiceRepoURL+"/releases/tag/3.10.0", upLink)

	cnbLink, _, _ := buildLinks(releases, true, false, false)
	assert.Equal(t, CNBServiceURL+"/-/releases/tag/3.10.0", cnbLink)
}

func TestUpdateSupportTask_FetchSupportRecords_RespectsContext(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(unblock)
		srv.Close()
	}()

	taskInst := &UpdateSupportTask{app: app.NewTestApp(&app.Services{})}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := taskInst.fetchSupportRecords(ctx, srv.URL)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 2*time.Second, "must cancel promptly via ctx instead of waiting 10s client timeout")
}
