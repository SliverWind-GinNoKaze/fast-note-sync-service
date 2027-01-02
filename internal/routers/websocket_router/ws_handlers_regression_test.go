package websocket_router

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Historical Modify/Check handlers could write mtimes or resurrect deleted
// rows. Even direct dispatch must reject them before reaching any service.
func TestLegacyModifyAndCheckRejectWithoutService(t *testing.T) {
	a := newTestAppWithServices(&app.Services{})
	h := newTestWSHarness(t, 601, "p:ws c:* f:*", "", false, 3)
	note, setting, file := NewNoteWSHandler(a), NewSettingWSHandler(a), NewFileWSHandler(a)
	for _, tc := range []struct {
		action, reason string
		handle         func(*pkgapp.WebsocketClient, *pkgapp.WebSocketMessage)
	}{
		{NoteReceiveModify, "NOTE_COMMIT_REQUIRED", note.NoteModify},
		{NoteReceiveCheck, "COMMIT_REQUIRED", note.NoteModifyCheck},
		{SettingReceiveModify, "COMMIT_REQUIRED", setting.SettingModify},
		{SettingReceiveCheck, "COMMIT_REQUIRED", setting.SettingModifyCheck},
		{FileReceiveUploadCheck, "FILE_COMMIT_REQUIRED", file.FileUploadCheck},
	} {
		t.Run(tc.action, func(t *testing.T) {
			raw := []byte(`{"vault":"v1","path":"x.md","contentHash":"same","mtime":200,"context":"ctx-mtime","clientOpId":"op-mtime"}`)
			tc.handle(h.ServerConn, &pkgapp.WebSocketMessage{Type: tc.action, Data: raw})
			frame := h.Capture.nextFrame(t, time.Second)
			require.Equal(t, resolveAckAction(tc.action), frame.Action)
			require.False(t, frame.Res.Status)
			require.Equal(t, tc.reason, frame.Res.Details)
			require.Equal(t, "v1", frame.Res.Vault)
			require.Equal(t, "ctx-mtime", frame.Res.Context)
			require.Equal(t, "x.md", requireJSONDataMap(t, frame)["path"])
		})
	}
	require.Empty(t, h.Capture.drainFrames(50*time.Millisecond))
}

func bindTestUpload(s *FileUploadBinaryChunkSession, content string) {
	s.ClientOpID = "op-" + s.Path
	s.ContentHash = util.EncodeHash32(content)
	s.commit = &dto.NoteModifyOrCreateRequest{
		Vault: s.Vault, Path: s.Path, PathHash: s.PathHash, Context: s.Context, ClientOpID: s.ClientOpID,
		Content:     fmt.Sprintf("%d:%x", len(content), sha256.Sum256([]byte(content))),
		ContentHash: s.ContentHash, BaseHash: "absent", Ctime: 1, Mtime: 2,
	}
}

func makeBinaryChunkPacket(sessionID string, chunkIndex uint32, payload []byte) []byte {
	pkt := make([]byte, 40+len(payload))
	copy(pkt[:36], []byte(sessionID))
	binary.BigEndian.PutUint32(pkt[36:40], chunkIndex)
	copy(pkt[40:], payload)
	return pkt
}

func TestFileUploadErrorCorrelatesShortOrDeniedChunks(t *testing.T) {
	h := newTestWSHarness(t, 607, "p:ws c:* f:file_r", "", true, 3)
	fileH := NewFileWSHandler(newTestAppWithServices(&app.Services{}))
	id := uuid.New().String()
	for _, tc := range []struct {
		scope string
		want  *code.Code
	}{
		{"p:ws c:* f:file_r", code.ErrorAuthTokenScopeRestricted},
		{"p:ws c:* f:file_rw", code.ErrorInvalidParams},
	} {
		h.ServerConn.SetPermissions(tc.scope, "")
		fileH.FileUploadChunkBinary(h.ServerConn, []byte(id))
		frame := h.Capture.nextFrame(t, 2*time.Second)
		require.False(t, frame.IsBinary)
		require.Empty(t, frame.Action)
		require.Equal(t, tc.want.Code(), frame.Res.Code)
		require.Equal(t, map[string]any{"sessionID": id}, frame.Res.Data)
	}
}

// TestFileUploadChunkBinary_ConcurrentDuplicateAndBoundsAndCleanup verifies:
// 1. Concurrent duplicate chunks & repeated final chunks trigger CommitResource EXACTLY ONCE (no nil FileHandle panic).
// 2. Out-of-bounds chunks are rejected; 0-byte file (chunkIndex==0 && len==0) succeeds cleanly.
// 3. Vault-restricted token cannot upload chunks to a disallowed vault session (#458).
// 4. CommitResource failure cleans up both session and temp file on disk.
func TestFileUploadChunkBinary_ConcurrentDuplicateAndBoundsAndCleanup(t *testing.T) {
	tempDir := t.TempDir()

	var commitCalls atomic.Int32
	files := &fileCommitMock{commitFn: func(_ context.Context, _ int64, p *dto.NoteModifyOrCreateRequest, temp string) (domain.CommittedResource, error) {
		written, err := os.ReadFile(temp)
		if err != nil {
			return domain.CommittedResource{}, err
		}
		switch p.Path {
		case "big.bin":
			commitCalls.Add(1)
			if string(written) != "0123456789abcdef" {
				t.Errorf("corrupt upload %q", written)
			}
		case "empty.bin":
			require.Empty(t, written)
		case "fail.bin":
			return domain.CommittedResource{}, code.ErrorFileModifyOrCreateFailed
		default:
			t.Errorf("unexpected commit %s", p.Path)
		}
		return domain.CommittedResource{LastTime: 1000, Replay: true}, nil
	}}
	testApp := newTestAppWithServices(&app.Services{FileService: files})
	testApp.Config().App.TempPath = tempDir
	fileH := NewFileWSHandler(testApp)

	h := newTestWSHarness(t, 604, "p:ws c:* f:file_rw", "v1", false, 3)
	c := h.ServerConn

	// 1. Concurrent duplicate chunks on a 2-chunk (16 bytes, chunkSize=8) upload
	sessID := uuid.New().String()
	sess := &FileUploadBinaryChunkSession{
		ID:             sessID,
		Vault:          "v1",
		Path:           "big.bin",
		PathHash:       "ph-big",
		ContentHash:    "ch-big",
		Size:           16,
		ChunkSize:      8,
		TotalChunks:    2,
		SavePath:       filepath.Join(tempDir, "big.tmp"),
		CreatedAt:      time.Now(),
		inflightChunks: make(map[uint32]struct{}),
		uploadedChunks: make(map[uint32]struct{}),
		Context:        "ctx-big",
	}
	bindTestUpload(sess, "0123456789abcdef")
	c.Server.SetSession(c.UserID(), sessID, sess)

	// Send out-of-bounds chunk first -> rejected, does not corrupt session
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(sessID, 5, []byte("oob")))
	oobFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, code.ErrorInvalidParams.Code(), oobFrame.Res.Code)

	// Blast chunk 0 and chunk 1 from 12 concurrent goroutines!
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(sessID, 0, []byte("01234567")))
		}()
		go func() {
			defer wg.Done()
			fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(sessID, 1, []byte("89abcdef")))
		}()
	}
	wg.Wait()

	require.Equal(t, int32(1), commitCalls.Load(), "CommitResource MUST execute exactly ONCE despite concurrent duplicate chunks")
	require.Nil(t, c.Server.GetSession(c.UserID(), sessID), "completed session must be removed from server")
	require.NoFileExists(t, sess.SavePath)
	_ = h.Capture.drainFrames(50 * time.Millisecond)

	// 2. 0-byte file upload (Size==0, chunkIndex==0, len==0) succeeds cleanly
	emptySessID := uuid.New().String()
	emptySess := &FileUploadBinaryChunkSession{
		ID:             emptySessID,
		Vault:          "v1",
		Path:           "empty.bin",
		PathHash:       "ph-empty",
		Size:           0,
		ChunkSize:      8,
		TotalChunks:    0, // util.Ceil(0, 8) == 0
		SavePath:       filepath.Join(tempDir, "empty.tmp"),
		CreatedAt:      time.Now(),
		inflightChunks: make(map[uint32]struct{}),
		uploadedChunks: make(map[uint32]struct{}),
		Context:        "ctx-empty",
	}
	bindTestUpload(emptySess, "")
	c.Server.SetSession(c.UserID(), emptySessID, emptySess)
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(emptySessID, 0, nil))
	ef := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileCommitAck), ef.Action)
	require.Equal(t, "ctx-empty", ef.Res.Context)

	// 3. Vault-restricted token attempting to upload chunk to disallowed vault "v2" -> rejected (#458)
	disallowedSessID := uuid.New().String()
	disallowedSess := &FileUploadBinaryChunkSession{
		ID:             disallowedSessID,
		Vault:          "v2", // Not allowed by client's Vaults="v1"
		Path:           "secret.bin",
		PathHash:       "ph-sec",
		Size:           4,
		ChunkSize:      4,
		TotalChunks:    1,
		SavePath:       filepath.Join(tempDir, "sec.tmp"),
		CreatedAt:      time.Now(),
		inflightChunks: make(map[uint32]struct{}),
		uploadedChunks: make(map[uint32]struct{}),
		Context:        "ctx-sec",
	}
	bindTestUpload(disallowedSess, "abcd")
	c.Server.SetSession(c.UserID(), disallowedSessID, disallowedSess)
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(disallowedSessID, 0, []byte("abcd")))
	vf := h.Capture.nextFrame(t, 2*time.Second)
	require.Empty(t, vf.Action)
	require.Equal(t, map[string]any{"sessionID": disallowedSessID, "path": "secret.bin"}, vf.Res.Data)
	require.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), vf.Res.Code)
	require.Equal(t, "v2", vf.Res.Vault)
	require.Equal(t, "ctx-sec", vf.Res.Context)
	c.Server.RemoveSession(c.UserID(), disallowedSessID)

	// 4. CommitResource failure cleans up session AND deletes temp file on disk
	failSessID := uuid.New().String()
	failTmp := filepath.Join(tempDir, "fail.tmp")
	failSess := &FileUploadBinaryChunkSession{
		ID:             failSessID,
		Vault:          "v1",
		Path:           "fail.bin",
		PathHash:       "ph-fail",
		Size:           4,
		ChunkSize:      4,
		TotalChunks:    1,
		SavePath:       failTmp,
		CreatedAt:      time.Now(),
		inflightChunks: make(map[uint32]struct{}),
		uploadedChunks: make(map[uint32]struct{}),
		Context:        "ctx-fail",
	}
	bindTestUpload(failSess, "fail")
	c.Server.SetSession(c.UserID(), failSessID, failSess)
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(failSessID, 0, []byte("fail")))
	ff := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, code.ErrorFileModifyOrCreateFailed.Code(), ff.Res.Code)
	require.Nil(t, c.Server.GetSession(c.UserID(), failSessID), "failed upload session must be removed")
	_, statErr := os.Stat(failTmp)
	require.True(t, os.IsNotExist(statErr), "temp file must be removed when CommitResource fails")

	require.Equal(t, FileCommitAck, ff.Action)
	require.Equal(t, "ctx-fail", ff.Res.Context)
}

func TestLegacyRenameCannotRedirectInFlightFileCommit(t *testing.T) {
	tempDir := t.TempDir()
	inCommit, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	files := &fileCommitMock{commitFn: func(_ context.Context, _ int64, p *dto.NoteModifyOrCreateRequest, temp string) (domain.CommittedResource, error) {
		close(inCommit)
		<-release
		if p.Vault != "vault-a" || p.Path != "old.png" {
			t.Errorf("redirected upload: %s %s", p.Vault, p.Path)
		}
		return domain.CommittedResource{LastTime: 1000, Replay: true}, nil
	}}
	fileH := NewFileWSHandler(newTestAppWithServices(&app.Services{FileService: files}))
	h := newTestWSHarness(t, 605, "p:ws c:* f:file_rw", "", false, 3)
	c := h.ServerConn
	sessID := uuid.New().String()
	sess := &FileUploadBinaryChunkSession{
		ID:             sessID,
		Vault:          "vault-a",
		Path:           "old.png",
		PathHash:       util.EncodeHash32("old.png"),
		ContentHash:    "ch1",
		Size:           4,
		ChunkSize:      4,
		TotalChunks:    1,
		SavePath:       filepath.Join(tempDir, "old.tmp"),
		CreatedAt:      time.Now(),
		inflightChunks: make(map[uint32]struct{}),
		uploadedChunks: make(map[uint32]struct{}),
		Context:        "ctx-up",
	}
	bindTestUpload(sess, "data")
	c.Server.SetSession(c.UserID(), sessID, sess)

	// Start upload in background goroutine; wait until it enters CommitResource
	uploadDone := make(chan struct{})
	go func() {
		defer close(uploadDone)
		fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(sessID, 0, []byte("data")))
	}()
	select {
	case <-inCommit:
	case <-time.After(2 * time.Second):
		t.Fatal("upload never entered commit")
	}

	// Timeout/disconnect cleanup must leave the temporary file to the completion goroutine.
	sess.Cleanup()
	data, err := os.ReadFile(filepath.Join(tempDir, "old.tmp"))
	require.NoError(t, err)
	require.Equal(t, "data", string(data))

	for _, vault := range []string{"vault-b", "vault-a"} {
		raw, err := json.Marshal(dto.FileRenameRequest{Vault: vault, Path: "new.png", PathHash: util.EncodeHash32("new.png"), OldPath: "old.png", OldPathHash: util.EncodeHash32("old.png"), Context: "rename"})
		require.NoError(t, err)
		fileH.FileRename(c, &pkgapp.WebSocketMessage{Type: FileReceiveRename, Data: raw})
		f := h.Capture.nextFrame(t, time.Second)
		require.Equal(t, FileRenameAck, f.Action)
		require.False(t, f.Res.Status)
		require.Equal(t, "COMMIT_REQUIRED", f.Res.Details)
		require.Equal(t, vault, f.Res.Vault)
		require.Equal(t, util.EncodeHash32("old.png"), sess.GetPathHash())
	}
	unblock()
	<-uploadDone
	f := h.Capture.nextFrame(t, time.Second)
	require.Equal(t, FileCommitAck, f.Action)
	require.True(t, f.Res.Status)
	ack := requireJSONDataMap(t, f)
	require.Equal(t, "old.png", ack["path"])
	require.Equal(t, sess.ClientOpID, ack["clientOpId"])
	require.Equal(t, float64(1000), ack["lastTime"])
	require.NoFileExists(t, sess.SavePath)
}

// TestDoSync_ReadOnly_FullSyncDeleteFilter_UnknownStrategy_And_PathNorm verifies #514, #471, #440, #451, #436:
func TestDoSync_ReadOnly_FullSyncDeleteFilter_UnknownStrategy_And_PathNorm(t *testing.T) {
	mockNoteSvc := new(mocks.MockNoteService)
	mockFolderSvc := new(mocks.MockFolderService)
	mockFileSvc := new(mocks.MockFileService)
	mockSettingSvc := new(mocks.MockSettingService)
	mockVaultSvc := new(mocks.MockVaultService)

	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockFolderSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFolderSvc)
	mockFileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFileSvc)
	mockSettingSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockSettingSvc)
	mockVaultSvc.On("GetByName", mock.Anything, int64(606), "v1").Return(&domain.Vault{ID: 1}, nil)

	keepHash := util.EncodeHash32("keep.md")
	delLocalHash := util.EncodeHash32("del_local.md")
	delGhostHash := util.EncodeHash32("del_ghost.md")
	normNoteHash := util.EncodeHash32("sub/win.md")

	// Server list has:
	// - keep.md (server newer, content differs) -> triggers offlineSyncStrategy switch
	// - del_local.md (Action="delete", client HAS it) -> skipped under strict pull-only NoteSync (same as FileSync/FolderSync pullOnly)
	// - del_ghost.md (Action="delete", client does NOT have it) -> skipped under strict pull-only NoteSync
	// - sub/win.md (matches client's "sub\\win.md" after normalization!)
	mockNoteSvc.On("ListByLastTime", mock.Anything, int64(606), mock.Anything).Return([]*dto.NoteDTO{
		{ID: 1, Path: "keep.md", PathHash: keepHash, ContentHash: "srv-hash", Mtime: 200, Ctime: 100, UpdatedTimestamp: 200},
		{ID: 2, Action: "delete", Path: "del_local.md", PathHash: delLocalHash, UpdatedTimestamp: 200},
		{ID: 3, Action: "delete", Path: "del_ghost.md", PathHash: delGhostHash, UpdatedTimestamp: 200},
		{ID: 4, Path: "sub/win.md", PathHash: normNoteHash, ContentHash: "same-hash", Mtime: 300, Ctime: 100, UpdatedTimestamp: 300},
	}, nil)
	// Note: Delete & ExistsBatch MUST NOT be called for read-only token!

	testApp := newTestAppWithServices(&app.Services{
		NoteService:    mockNoteSvc,
		FolderService:  mockFolderSvc,
		FileService:    mockFileSvc,
		SettingService: mockSettingSvc,
		VaultService:   mockVaultSvc,
	})
	noteH := NewNoteWSHandler(testApp)
	folderH := NewFolderWSHandler(testApp)
	fileH := NewFileWSHandler(testApp)
	settingH := NewSettingWSHandler(testApp)

	// Read-only token: ONLY *_r scopes (no note_w, no file_w, no config_w)
	h := newTestWSHarness(t, 606, "p:ws c:* f:note_r,file_r,config_r", "", false, 3)
	c := h.ServerConn

	// Set an unrecognized offlineSyncStrategy via ClientInfo to test #440 fallback
	ciJSON := `{"name":"TestMac","version":"4.0.0","type":"obsidianPlugin","offlineSyncStrategy":"unknownFutureStrategy","protobuf":false}`
	h.WSS.ClientInfo(c, &pkgapp.WebSocketMessage{Type: ClientReceiveInfo, Data: []byte(ciJSON)})
	_ = h.Capture.nextFrame(t, 2*time.Second)

	// 1. Full sync (LastTime == 0) on NoteSync with read-only token + Windows backslash path + DelNotes + local-only note
	noteSyncCtx := "ctx-note-full-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, noteSyncCtx, "note", connDoneChan(c)}) })
	noteH.doNoteSync(c, &dto.NoteSyncRequest{
		Direction: syncPull,
		Context:   noteSyncCtx,
		Vault:     "v1",
		LastTime:  0,
		Notes: []dto.NoteSyncCheckRequest{
			{Path: "keep.md", PathHash: keepHash, ContentHash: "cli-hash", Mtime: 100},
			{Path: "del_local.md", PathHash: delLocalHash, ContentHash: "x", Mtime: 100},
			{Path: "sub\\win.md", PathHash: "wrong-win-hash", ContentHash: "same-hash", Mtime: 300}, // Should normalize to sub/win.md and match!
			{Path: "local_only.md", PathHash: util.EncodeHash32("local_only.md"), ContentHash: "lo", Mtime: 400},
		},
		DelNotes: []dto.NoteSyncDelNote{
			{Path: "must_not_delete.md", PathHash: util.EncodeHash32("must_not_delete.md")},
		},
	})
	endF := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncEnd), endF.Action)
	endData := endF.Res.Data.(map[string]any)
	// Read-only: NeedUploadCount MUST be 0 (no NoteSyncNeedPush for local_only.md)
	require.Equal(t, float64(0), endData["needUploadCount"], "read-only token must NOT receive NoteSyncNeedPush")
	// Unrecognized strategy fallback (#440): keep.md queued as NoteSyncModify (NeedModifyCount == 1; sub\win.md matched after norm!)
	require.Equal(t, float64(1), endData["needModifyCount"], "unrecognized offlineSyncStrategy must fall back to NoteSyncModify, and sub\\win.md must match after normalization")
	// Strict pull-only NoteSync skips server tombstones (same pullOnly semantics as FileSync/FolderSync)
	require.Equal(t, float64(0), endData["needDeleteCount"], "strict pull-only NoteSync must skip server tombstones when LastTime==0")

	// 2. Incremental pull-only NoteSync (LastTime > 0) also skips server tombstones (deletions converge via ResourceHeads/live broadcasts)
	incCtx := "ctx-note-inc"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, incCtx, "note", connDoneChan(c)}) })
	noteH.doNoteSync(c, &dto.NoteSyncRequest{
		Direction: syncPull,
		Context:   incCtx,
		Vault:     "v1",
		LastTime:  100,
	})
	incEnd := h.Capture.nextFrame(t, 2*time.Second)
	incData := incEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(0), incData["needDeleteCount"], "strict pull-only NoteSync must skip server tombstones when LastTime>0")

	// 3. FolderSync with read-only token + LastTime==0: DelFolders skipped, UpdateOrCreate NOT called, ghost delete filtered
	mockFolderSvc.On("ListByUpdatedTimestamp", mock.Anything, int64(606), "v1", int64(0)).Return([]*dto.FolderDTO{
		{Action: "delete", Path: "gone_dir", PathHash: util.EncodeHash32("gone_dir"), UpdatedTimestamp: 100},
	}, nil).Once()
	folderCtx := "ctx-folder-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, folderCtx, "folder", connDoneChan(c)}) })
	folderH.doFolderSync(c, &dto.FolderSyncRequest{
		Direction: syncPull,
		Context:   folderCtx,
		Vault:     "v1",
		LastTime:  0,
		Folders: []dto.FolderSyncCheckRequest{
			{Path: "client_new_dir", PathHash: util.EncodeHash32("client_new_dir"), Mtime: 100},
		},
		DelFolders: []dto.FolderSyncDelFolder{
			{Path: "ro_del_dir", PathHash: util.EncodeHash32("ro_del_dir")},
		},
	})
	fFolderEnd := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FolderSyncEnd), fFolderEnd.Action)
	fFolderData := fFolderEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(0), fFolderData["needDeleteCount"])
	mockFolderSvc.AssertNotCalled(t, "UpdateOrCreate", mock.Anything, mock.Anything, mock.Anything)
	mockFolderSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)

	// 4. FileSync with read-only token + LastTime==0 + server newer file -> value-type FileSyncModifyMessage (#436)
	srvFileHash := util.EncodeHash32("pic.png")
	mockFileSvc.On("ListByLastTime", mock.Anything, int64(606), mock.Anything).Return([]*dto.FileDTO{
		{Path: "pic.png", PathHash: srvFileHash, ContentHash: "srv-ch", Size: 50, Ctime: 10, Mtime: 500, UpdatedTimestamp: 500},
		{Action: "delete", Path: "ghost.png", PathHash: util.EncodeHash32("ghost.png"), UpdatedTimestamp: 500},
	}, nil).Once()
	fileCtx := "ctx-file-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, fileCtx, "file", connDoneChan(c)}) })
	fileH.doFileSync(c, &dto.FileSyncRequest{
		Direction: syncPull,
		Context:   fileCtx,
		Vault:     "v1",
		LastTime:  0,
		Files: []dto.FileSyncCheckRequest{
			{Path: "pic.png", PathHash: srvFileHash, ContentHash: "cli-ch", Size: 40, Ctime: 10, Mtime: 100},
			{Path: "local_only.png", PathHash: util.EncodeHash32("local_only.png"), ContentHash: "x", Size: 10, Ctime: 10, Mtime: 100},
		},
		DelFiles: []dto.FileSyncDelFile{
			{Path: "ro_del.png", PathHash: util.EncodeHash32("ro_del.png")},
		},
	})
	fFileEnd := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileSyncEnd), fFileEnd.Action)
	fFileData := fFileEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(0), fFileData["needUploadCount"])
	require.Equal(t, float64(1), fFileData["needModifyCount"])
	require.Equal(t, float64(0), fFileData["needDeleteCount"])

	// Verify queued FileSyncUpdate payload is VALUE type dto.FileSyncModifyMessage (#436)
	fileEntry, ok := syncDownloadGet(syncCacheKey{606, fileCtx, "file", connDoneChan(c)})
	require.True(t, ok)
	require.Len(t, fileEntry.MessageQueue, 1)
	_, isValueType := fileEntry.MessageQueue[0].Data.(dto.FileSyncModifyMessage)
	require.True(t, isValueType, "FileSyncUpdate queued Data MUST be value type dto.FileSyncModifyMessage")

	// 5. SettingSync with read-only token + LastTime==0 / LastTime>0: skips DelSettings, skips SettingSyncNeedUpload, enforces #471 delete filter
	delLocalSetHash := util.EncodeHash32("del_local.json")
	mockSettingSvc.On("Sync", mock.Anything, int64(606), mock.Anything).Return([]*dto.SettingDTO{
		{Action: "delete", Path: "del_local.json", PathHash: delLocalSetHash, UpdatedTimestamp: 100},
		{Action: "delete", Path: "ghost.json", PathHash: util.EncodeHash32("ghost.json"), UpdatedTimestamp: 100},
		{Path: "app.json", PathHash: util.EncodeHash32("app.json"), ContentHash: "srv", Mtime: 100, UpdatedTimestamp: 100},
	}, nil).Twice()
	setCtx := "ctx-setting-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, setCtx, "setting", connDoneChan(c)}) })
	settingH.doSettingSync(c, &dto.SettingSyncRequest{
		Context:  setCtx,
		Vault:    "v1",
		LastTime: 0,
		Settings: []dto.SettingSyncCheckRequest{
			{Path: "app.json", PathHash: util.EncodeHash32("app.json"), ContentHash: "cli-newer", Mtime: 999},
			{Path: "del_local.json", PathHash: delLocalSetHash, ContentHash: "x", Mtime: 100},
		},
		DelSettings: []dto.SettingSyncDelSetting{
			{Path: "ro_del.json", PathHash: util.EncodeHash32("ro_del.json")},
		},
	})
	fSetEnd := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingSyncEnd), fSetEnd.Action)
	fSetData := fSetEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(0), fSetData["needUploadCount"], "read-only token must not emit SettingSyncNeedUpload even when client mtime is newer")
	require.Equal(t, float64(1), fSetData["needDeleteCount"], "LastTime==0 must only emit SettingSyncDelete for settings present on client (#471)")

	setIncCtx := "ctx-setting-inc"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, setIncCtx, "setting", connDoneChan(c)}) })
	settingH.doSettingSync(c, &dto.SettingSyncRequest{
		Context:  setIncCtx,
		Vault:    "v1",
		LastTime: 50,
	})
	fSetIncEnd := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingSyncEnd), fSetIncEnd.Action)
	fSetIncData := fSetIncEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(2), fSetIncData["needDeleteCount"], "LastTime>0 incremental SettingSync must emit all server deletions")

	mockNoteSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	mockFileSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	mockSettingSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	mockNoteSvc.AssertExpectations(t)
	mockFolderSvc.AssertExpectations(t)
	mockFileSvc.AssertExpectations(t)
	mockSettingSvc.AssertExpectations(t)
}
