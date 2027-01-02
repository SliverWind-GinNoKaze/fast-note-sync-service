package websocket_router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	v1 "github.com/haierkeys/fast-note-sync-service/internal/proto/v1"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/haierkeys/fast-note-sync-service/pkg/workerpool"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// TestDownloadSync_FirstPullRetransmit_NoDeadlock verifies #498:
// When page 0 is sent on initial pageIndex=-1 and lost, a retransmitted pageIndex=-1 MUST reset
// BOTH AckedPage=0 and SentPage=0 and re-send page 0 (both Window=0 and Window=4).
func TestDownloadSync_FirstPullRetransmit_NoDeadlock(t *testing.T) {
	for _, window := range []int{0, 4} {
		t.Run(fmt.Sprintf("window=%d", window), func(t *testing.T) {
			var sentLog []int
			withFakeSendSyncPage(t, &sentLog)

			ctx := fmt.Sprintf("ctx-retransmit-w%d", window)
			entry := newTestDownloadEntry(ctx, 5, window)
			syncDownloadStore(77, ctx, "note", entry)
			t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{77, ctx, "note", nil}) })

			// First pull (-1)
			handlePageAck(nil, entry, -1, "note", zap.NewNop(), "trace-1")
			firstCount := len(sentLog)
			require.Greater(t, firstCount, 0)
			require.Equal(t, 0, sentLog[0])

			// Simulate page 0 lost -> client retransmits pageIndex = -1 after 15s
			handlePageAck(nil, entry, -1, "note", zap.NewNop(), "trace-1")
			require.Equal(t, firstCount*2, len(sentLog), "retransmitted pageIndex=-1 MUST re-send initial window instead of deadlocking")
			require.Equal(t, 0, sentLog[firstCount], "retransmitted window MUST restart from page 0")
		})
	}
}

// TestDownloadSync_StoreBeforeEnd_And_MissingEntrySyncEnd verifies #498 + PR #492:
//  1. doNoteSync stores the download cache entry BEFORE sending NoteSyncEnd (zero TOCTOU window).
//  2. When a late duplicate ACK arrives on a completed tombstone entry, the server replies idempotently
//     with IsLast: true, TotalCount: 0 (sendTerminalSyncPage).
//  3. When a *SyncPageAck arrives for a truly missing entry (!ok — e.g. server restart or 24h eviction),
//     the server replies with an all-zero *SyncEnd{LastTime: 0} carrying vault & context (both JSON and
//     Protobuf) so clients reset pagination without falsely advancing lastSyncTime or skipping pages.
func TestDownloadSync_StoreBeforeEnd_And_MissingEntryTerminalPage(t *testing.T) {
	mockNoteSvc := new(mocks.MockNoteService)
	mockVaultSvc := new(mocks.MockVaultService)
	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockVaultSvc.On("GetByName", mock.Anything, int64(201), "v1").Return(&domain.Vault{ID: 1}, nil)

	mockNoteSvc.On("ListByLastTime", mock.Anything, int64(201), mock.Anything).Return([]*dto.NoteDTO{
		{
			ID:               10,
			Path:             "a.md",
			PathHash:         util.EncodeHash32("a.md"),
			ContentHash:      util.EncodeHash32("hello"),
			Mtime:            1000,
			Ctime:            1000,
			UpdatedTimestamp: 1000,
		},
	}, nil)
	mockNoteSvc.On("GetByID", mock.Anything, int64(201), int64(10)).Return(&dto.NoteDTO{
		ID:      10,
		Content: "hello",
	}, nil)

	testApp := newTestAppWithServices(&app.Services{
		NoteService:  mockNoteSvc,
		VaultService: mockVaultSvc,
	})
	noteHandler := NewNoteWSHandler(testApp)
	fileHandler := NewFileWSHandler(testApp)
	folderHandler := NewFolderWSHandler(testApp)
	settingHandler := NewSettingWSHandler(testApp)

	h := newTestWSHarness(t, 201, "p:ws c:* f:*", "", false, 2)
	c := h.ServerConn

	syncCtx := "ctx-store-before-end"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{201, syncCtx, "note", connDoneChan(c)}) })

	// Run doNoteSync; the very instant NoteSyncEnd arrives on the client socket, the cache entry MUST already exist!
	noteHandler.doNoteSync(c, &dto.NoteSyncRequest{
		Context:   syncCtx,
		Vault:     "v1",
		Direction: syncPull,
	})

	endFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncEnd), endFrame.Action)

	entry, ok := syncDownloadGet(syncCacheKey{201, syncCtx, "note", connDoneChan(c)})
	require.True(t, ok, "download cache entry MUST be stored before NoteSyncEnd is sent")
	require.NotNil(t, entry.ConnDone, "entry MUST bind connection ConnDone channel")

	// The same user and context can never consume a different vault's page.
	other, err := json.Marshal(dto.SyncPageAckRequest{Context: syncCtx, Vault: "v2", PageIndex: -1})
	require.NoError(t, err)
	noteHandler.NoteSyncPageAck(c, &pkgapp.WebSocketMessage{Type: NoteSyncPageAck, Data: other})
	reset := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, NoteSyncEnd, reset.Action)
	require.Equal(t, "v2", reset.Res.Vault)
	require.Equal(t, float64(0), reset.Res.Data.(map[string]any)["lastTime"])
	require.False(t, entry.isCompleted())

	// Pull page 0 (which is also isLast)
	ackPayload, _ := json.Marshal(dto.SyncPageAckRequest{Context: syncCtx, Vault: "v1", PageIndex: -1})
	noteHandler.NoteSyncPageAck(c, &pkgapp.WebSocketMessage{Type: NoteSyncPageAck, Data: ackPayload})

	pageFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncPage), pageFrame.Action)
	detailFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncModify), detailFrame.Action)

	// Entry should now be in completed tombstone state; late duplicate ACK gets idempotent terminal IsLast:true page
	require.True(t, entry.isCompleted())
	noteHandler.NoteSyncPageAck(c, &pkgapp.WebSocketMessage{Type: NoteSyncPageAck, Data: ackPayload})
	lateFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncPage), lateFrame.Action)
	require.Equal(t, "v1", lateFrame.Res.Vault)
	require.Equal(t, syncCtx, lateFrame.Res.Context)
	dataMap, ok := lateFrame.Res.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, dataMap["isLast"])
	require.Equal(t, float64(0), dataMap["totalCount"])

	// Truly missing entry (!ok) across all 4 domains (JSON and Protobuf) -> MUST send all-zero *SyncEnd with vault & context
	for _, usePB := range []bool{false, true} {
		protoVer := 2
		if usePB {
			protoVer = 3
		}
		mh := newTestWSHarness(t, 202, "p:ws c:* f:*", "", usePB, protoVer)
		mc := mh.ServerConn

		cases := []struct {
			name       string
			ackAction  string
			wantAction string
			invoke     func(msg *pkgapp.WebSocketMessage)
		}{
			{
				name:       "note",
				ackAction:  NoteSyncPageAck,
				wantAction: NoteSyncEnd,
				invoke:     func(msg *pkgapp.WebSocketMessage) { noteHandler.NoteSyncPageAck(mc, msg) },
			},
			{
				name:       "file",
				ackAction:  FileSyncPageAck,
				wantAction: FileSyncEnd,
				invoke:     func(msg *pkgapp.WebSocketMessage) { fileHandler.FileSyncPageAck(mc, msg) },
			},
			{
				name:       "folder",
				ackAction:  FolderSyncPageAck,
				wantAction: FolderSyncEnd,
				invoke:     func(msg *pkgapp.WebSocketMessage) { folderHandler.FolderSyncPageAck(mc, msg) },
			},
			{
				name:       "setting",
				ackAction:  SettingSyncPageAck,
				wantAction: SettingSyncEnd,
				invoke:     func(msg *pkgapp.WebSocketMessage) { settingHandler.SettingSyncPageAck(mc, msg) },
			},
		}

		for _, tc := range cases {
			ctxName := fmt.Sprintf("ctx-missing-%s-pb%t", tc.name, usePB)
			var missingAck []byte
			var err error
			if usePB {
				switch tc.name {
				case "note":
					missingAck, err = proto.Marshal(&v1.NoteSyncPageAckRequest{Context: ctxName, Vault: "v1", PageIndex: 2})
				case "file":
					missingAck, err = proto.Marshal(&v1.FileSyncPageAckRequest{Context: ctxName, Vault: "v1", PageIndex: 2})
				case "folder":
					missingAck, err = proto.Marshal(&v1.FolderSyncPageAckRequest{Context: ctxName, Vault: "v1", PageIndex: 2})
				case "setting":
					missingAck, err = proto.Marshal(&v1.SettingSyncPageAckRequest{Context: ctxName, Vault: "v1", PageIndex: 2})
				}
			} else {
				missingAck, err = json.Marshal(dto.SyncPageAckRequest{Context: ctxName, Vault: "v1", PageIndex: 2})
			}
			require.NoError(t, err)
			tc.invoke(&pkgapp.WebSocketMessage{Type: tc.ackAction, Data: missingAck})

			endResp := mh.Capture.nextFrame(t, 2*time.Second)
			require.Equal(t, tc.wantAction, endResp.Action, "missing %s cache (pb=%t) must reply with SyncEnd, not SyncPage", tc.name, usePB)
			if usePB {
				require.NotNil(t, endResp.PBResp)
				require.Equal(t, "v1", endResp.PBResp.Vault)
				require.Equal(t, ctxName, endResp.PBResp.Context)
				switch tc.name {
				case "note":
					var pbEnd v1.NoteSyncEndMessage
					require.NoError(t, proto.Unmarshal(endResp.PBResp.Data, &pbEnd))
					require.Equal(t, int64(0), pbEnd.LastTime)
					require.Equal(t, int64(0), pbEnd.NeedUploadCount+pbEnd.NeedModifyCount+pbEnd.NeedSyncMtimeCount+pbEnd.NeedDeleteCount)
				case "file":
					var pbEnd v1.FileSyncEndMessage
					require.NoError(t, proto.Unmarshal(endResp.PBResp.Data, &pbEnd))
					require.Equal(t, int64(0), pbEnd.LastTime)
					require.Equal(t, int64(0), pbEnd.NeedUploadCount+pbEnd.NeedModifyCount+pbEnd.NeedSyncMtimeCount+pbEnd.NeedDeleteCount)
				case "folder":
					var pbEnd v1.FolderSyncEndMessage
					require.NoError(t, proto.Unmarshal(endResp.PBResp.Data, &pbEnd))
					require.Equal(t, int64(0), pbEnd.LastTime)
					require.Equal(t, int64(0), pbEnd.NeedModifyCount+pbEnd.NeedDeleteCount)
				case "setting":
					var pbEnd v1.SettingSyncEndMessage
					require.NoError(t, proto.Unmarshal(endResp.PBResp.Data, &pbEnd))
					require.Equal(t, int64(0), pbEnd.LastTime)
					require.Equal(t, int64(0), pbEnd.NeedUploadCount+pbEnd.NeedModifyCount+pbEnd.NeedSyncMtimeCount+pbEnd.NeedDeleteCount)
				}
			} else {
				require.NotNil(t, endResp.Res)
				require.Equal(t, "v1", endResp.Res.Vault)
				require.Equal(t, ctxName, endResp.Res.Context)
				endData, ok := endResp.Res.Data.(map[string]any)
				require.True(t, ok, "expected map data for %s JSON SyncEnd, got %T", tc.name, endResp.Res.Data)
				if lt, exists := endData["lastTime"]; exists {
					require.Equal(t, float64(0), lt, "missing cache SyncEnd must carry lastTime=0")
				}
				for _, countField := range []string{"needUploadCount", "needModifyCount", "needSyncMtimeCount", "needDeleteCount"} {
					if v, exists := endData[countField]; exists {
						require.Equal(t, float64(0), v, "missing cache SyncEnd %s must be 0", countField)
					}
				}
			}
		}
	}
}

// TestDownloadSync_ConnLifecycle_TTL_UIDIsolation_RaceFree verifies:
// 1. Live ConnDone prevents 10-minute TTL eviction (large vault slow page processing).
// 2. Closing ConnDone allows cleanupExpiredDownloadEntries to reclaim the entry.
// 3. Completed tombstone is retained for <60s and reclaimed after >60s.
// 4. UID isolation prevents same-context collision across users.
// 5. Concurrent handlePageAck + cleanupExpiredDownloadEntries has zero data races.
func TestDownloadSync_ConnLifecycle_TTL_UIDIsolation_RaceFree(t *testing.T) {
	connDone := make(chan struct{})
	ctx := "shared-ctx"

	e1 := newTestDownloadEntry(ctx, 5, 2)
	e1.ConnDone = connDone
	syncDownloadStore(1001, ctx, "note", e1)
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{1001, ctx, "note", connDone}) })

	e2 := newTestDownloadEntry(ctx, 3, 2)
	syncDownloadStore(1002, ctx, "note", e2)
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{1002, ctx, "note", nil}) })

	// UID isolation: UID 1001 and UID 1002 with identical context are completely separate entries
	got1, ok1 := syncDownloadGet(syncCacheKey{1001, ctx, "note", connDone})
	got2, ok2 := syncDownloadGet(syncCacheKey{1002, ctx, "note", nil})
	require.True(t, ok1 && ok2)
	require.NotSame(t, got1, got2)

	// Age both entries past 10m TTL (30 minutes ago)
	future := time.Now().Add(30 * time.Minute)
	cleanupExpiredDownloadEntries(future)

	// e1 has live ConnDone -> MUST survive even after 30 minutes and 23 hours!
	_, alive1 := syncDownloadGet(syncCacheKey{1001, ctx, "note", connDone})
	require.True(t, alive1, "active entry with live ConnDone MUST NOT be evicted by 10m TTL")
	cleanupExpiredDownloadEntries(time.Now().Add(23 * time.Hour))
	_, alive1At23h := syncDownloadGet(syncCacheKey{1001, ctx, "note", connDone})
	require.True(t, alive1At23h, "active entry with live ConnDone MUST survive up to 24h max idle")

	// e2 has nil ConnDone -> evicted after 10m TTL
	_, alive2 := syncDownloadGet(syncCacheKey{1002, ctx, "note", nil})
	require.False(t, alive2, "unbound entry past 10m TTL should be evicted")

	// Hard cap: even with live ConnDone, an entry idle past 24h MUST be evicted (PR #490)
	eIdleCap := newTestDownloadEntry("ctx-24h-cap", 4, 2)
	idleCapDone := make(chan struct{})
	defer close(idleCapDone)
	eIdleCap.ConnDone = idleCapDone
	syncDownloadStore(1005, "ctx-24h-cap", "note", eIdleCap)
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{1005, "ctx-24h-cap", "note", idleCapDone}) })
	cleanupExpiredDownloadEntries(time.Now().Add(25 * time.Hour))
	_, aliveAfter24h := syncDownloadGet(syncCacheKey{1005, "ctx-24h-cap", "note", idleCapDone})
	require.False(t, aliveAfter24h, "live-connection entry idle beyond 24h hard cap MUST be evicted")

	// Close ConnDone -> e1 is now reclaimed on next cleanup sweep
	close(connDone)
	cleanupExpiredDownloadEntries(time.Now())
	_, alive1AfterClose := syncDownloadGet(syncCacheKey{1001, ctx, "note", connDone})
	require.False(t, alive1AfterClose, "entry with closed ConnDone MUST be cleaned up")

	// Completed tombstone retention (60s)
	eTomb := newTestDownloadEntry("ctx-tomb", 1, 0)
	eTomb.completedAt = time.Now()
	syncDownloadStore(1003, "ctx-tomb", "note", eTomb)
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{1003, "ctx-tomb", "note", nil}) })

	cleanupExpiredDownloadEntries(time.Now().Add(30 * time.Second))
	_, stillThere := syncDownloadGet(syncCacheKey{1003, "ctx-tomb", "note", nil})
	require.True(t, stillThere, "tombstone must be retained within 60s")

	cleanupExpiredDownloadEntries(time.Now().Add(90 * time.Second))
	_, gone := syncDownloadGet(syncCacheKey{1003, "ctx-tomb", "note", nil})
	require.False(t, gone, "tombstone must be evicted after 60s")

	// Race stress: concurrent handlePageAck + cleanupExpiredDownloadEntries
	var sentMu sync.Mutex
	var sentLog []int
	orig := sendSyncPageFunc
	sendSyncPageFunc = func(c *pkgapp.WebsocketClient, entry *syncDownloadEntry) bool {
		sentMu.Lock()
		sentLog = append(sentLog, entry.SentPage)
		sentMu.Unlock()
		return entry.SentPage == entry.totalPages()-1
	}
	t.Cleanup(func() { sendSyncPageFunc = orig })

	eRace := newTestDownloadEntry("ctx-race", 20, 4)
	raceDone := make(chan struct{})
	eRace.ConnDone = raceDone
	syncDownloadStore(1004, "ctx-race", "note", eRace)
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{1004, "ctx-race", "note", raceDone}) })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		handlePageAck(nil, eRace, -1, "note", zap.NewNop(), "race")
		for p := 0; p < 20; p++ {
			handlePageAck(nil, eRace, p, "note", zap.NewNop(), "race")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			cleanupExpiredDownloadEntries(time.Now())
		}
	}()
	wg.Wait()
	close(raceDone)
}

// TestSendSyncPage_FillContentFailure_NeverSendsEmptyContent verifies P0 #522:
// 1. If FillContent returns an error, the note is excluded (never sent with Content: "").
// 2. If FillContent returns "" while ContentHash != EncodeHash32(""), the invariant guard drops it.
// 3. A genuinely empty note (Content == "" && ContentHash == EncodeHash32("")) IS allowed.
// 4. When noteContentFillPool is closed/full, prepareSyncPageMessages falls back synchronously.
func TestSendSyncPage_FillContentFailure_NeverSendsEmptyContent(t *testing.T) {
	emptyHash := util.EncodeHash32("")
	goodHash := util.EncodeHash32("real body")

	entry := &syncDownloadEntry{
		UID:      301,
		Context:  "ctx-fill",
		TypeName: "note",
		Vault:    "v1",
		PageSize: 10,
		MessageQueue: []dto.WSQueuedMessage{
			{
				Action: NoteSyncModify,
				NoteID: 1,
				Data:   dto.NoteSyncModifyMessage{Path: "good.md", ContentHash: goodHash},
			},
			{
				Action: NoteSyncModify,
				NoteID: 2,
				Data:   dto.NoteSyncModifyMessage{Path: "ghost_err.md", ContentHash: goodHash},
			},
			{
				Action: NoteSyncModify,
				NoteID: 3,
				Data:   dto.NoteSyncModifyMessage{Path: "corrupt_empty.md", ContentHash: goodHash},
			},
			{
				Action: NoteSyncModify,
				NoteID: 4,
				Data:   dto.NoteSyncModifyMessage{Path: "legit_empty.md", ContentHash: emptyHash},
			},
		},
		FillContent: func(ctx context.Context, noteID int64) (string, error) {
			switch noteID {
			case 1:
				return "real body", nil
			case 2:
				return "", errors.New("disk read failed: file missing")
			case 3:
				return "", nil // Corrupt empty content despite non-empty ContentHash
			case 4:
				return "", nil // Legitimately empty note
			default:
				return "", errors.New("unexpected")
			}
		},
	}

	toSend, isLast := prepareSyncPageMessages(context.Background(), entry, 0)
	require.True(t, isLast)
	require.Len(t, toSend, 2, "failed and invariant-violating notes MUST be excluded")

	paths := make(map[string]string)
	for _, m := range toSend {
		nm, ok := m.Data.(dto.NoteSyncModifyMessage)
		require.True(t, ok)
		paths[nm.Path] = nm.Content
	}
	require.Equal(t, "real body", paths["good.md"])
	_, hasLegitEmpty := paths["legit_empty.md"]
	require.True(t, hasLegitEmpty)
	_, hasGhostErr := paths["ghost_err.md"]
	require.False(t, hasGhostErr, "ghost record with FillContent error MUST NOT be sent with empty content")
	_, hasCorruptEmpty := paths["corrupt_empty.md"]
	require.False(t, hasCorruptEmpty, "empty content with non-empty ContentHash MUST be dropped by invariant guard")

	// Also verify synchronous fallback when noteContentFillPool is closed (simulating pool rejection)
	origPool := noteContentFillPool
	closedPool := workerpool.New(&workerpool.Config{MaxWorkers: 1, QueueSize: 1}, nil)
	_ = closedPool.Shutdown(context.Background())
	noteContentFillPool = closedPool
	t.Cleanup(func() { noteContentFillPool = origPool })

	fallbackSend, _ := prepareSyncPageMessages(context.Background(), entry, 0)
	require.Len(t, fallbackSend, 2, "pool rejection MUST fall back to synchronous FillContent instead of dropping valid notes")
}

// TestSyncBatch_AtomicCollect_And_UIDIsolation_RaceFree verifies:
// 1. Concurrent collectBatch calls (including duplicate final batch retransmits) trigger ready==true AT MOST ONCE.
// 2. Concurrent cleanupExpiredBatchEntries does not race with collectBatch.
// 3. Same context across different UIDs is strictly isolated.
func TestSyncBatch_AtomicCollect_And_UIDIsolation_RaceFree(t *testing.T) {
	ctx := "ctx-batch-race"
	t.Cleanup(func() {
		syncBatchCacheMap.Delete(syncCacheKey{501, ctx, "note", nil})
		syncBatchCacheMap.Delete(syncCacheKey{502, ctx, "note", nil})
	})

	// UID isolation
	eA, createdA := syncBatchGetOrCreate(501, ctx, "note", 2)
	eB, createdB := syncBatchGetOrCreate(502, ctx, "note", 2)
	require.True(t, createdA && createdB)
	require.NotSame(t, eA, eB)

	// Concurrent finalization stress with duplicate retransmits
	const totalBatches = 5
	eRace, _ := syncBatchGetOrCreate(503, "ctx-atomic", "note", totalBatches)
	t.Cleanup(func() { syncBatchCacheMap.Delete(syncCacheKey{503, "ctx-atomic", "note", nil}) })

	var readyCount atomic.Int32
	var collectedItems []string
	var collectMu sync.Mutex

	var wg sync.WaitGroup
	// Each batchIndex sent 4 times concurrently to simulate aggressive parallel retransmits
	for b := 0; b < totalBatches; b++ {
		for rep := 0; rep < 4; rep++ {
			batchIdx := b
			wg.Add(1)
			go func() {
				defer wg.Done()
				batch := collectBatch(eRace, batchIdx, []string{fmt.Sprintf("item-%d", batchIdx)}, []string(nil), nil)
				if batch != nil {
					readyCount.Add(1)
					collectMu.Lock()
					collectedItems = batch.items
					collectMu.Unlock()
				}
			}()
		}
	}
	// Run cleanup concurrently to prove zero DATA RACE on UpdatedAt
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			cleanupExpiredBatchEntries(time.Now())
		}
	}()
	wg.Wait()

	require.Equal(t, int32(1), readyCount.Load(), "exactly ONE goroutine must win completion and trigger do*Sync")
	require.Len(t, collectedItems, totalBatches)
}

// TestFileUploadChunkBinary_UnauthenticatedRejected verifies PR #502 defense-in-depth:
// calling FileUploadChunkBinary with c.User == nil returns ErrorNotUserAuthToken instead of panicking.
func TestFileUploadChunkBinary_UnauthenticatedRejected(t *testing.T) {
	testApp := newTestAppWithServices(&app.Services{})
	handler := NewFileWSHandler(testApp)

	h := newTestWSHarness(t, 0, "", "", false, 2)
	h.ServerConn.User = nil

	handler.FileUploadChunkBinary(h.ServerConn, make([]byte, 48))

	frame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, 307, frame.Res.Code, "unauthenticated FileUploadChunkBinary must return ErrorNotUserAuthToken (307)")
}
