package websocket_router

import (
	"encoding/binary"
	"encoding/json"
	"errors"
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

// TestNoteModify_NilGuard_UpdateMtimeContext_And_Tombstone verifies #504, #489, PR #480:
// 1. ModifyOrCreate returning (false, nil, nil) does not panic, sends NoteModifyAck with vault & context.
// 2. UpdateMtime branch sends NoteSyncMtime carrying both vault AND context.
// 3. ModifyOrCreate returning note.Action == "delete" (tombstone) sends NoteModifyAck + NoteSyncDelete.
func TestNoteModify_NilGuard_UpdateMtimeContext_And_Tombstone(t *testing.T) {
	mockNoteSvc := new(mocks.MockNoteService)
	mockVaultSvc := new(mocks.MockVaultService)
	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockVaultSvc.On("GetOrCreate", mock.Anything, int64(601), "v1").Return(&domain.Vault{ID: 1}, nil)

	testApp := newTestAppWithServices(&app.Services{
		NoteService:  mockNoteSvc,
		VaultService: mockVaultSvc,
	})
	handler := NewNoteWSHandler(testApp)
	h := newTestWSHarness(t, 601, "p:ws c:* f:note_rw", "", false, 2)
	c := h.ServerConn

	// Case 1: ModifyOrCreate returns nil note -> no panic, NoteModifyAck sent with fallback checkedNote timestamp
	mockNoteSvc.On("UpdateCheckWithNote", mock.Anything, int64(601), mock.MatchedBy(func(r *dto.NoteUpdateCheckRequest) bool {
		return r.Path == "nilcase.md"
	})).Return("Create", &domain.Note{Path: "nilcase.md", PathHash: "ph-nil", UpdatedTimestamp: 9999}, (*dto.NoteDTO)(nil), nil).Once()
	mockNoteSvc.On("ModifyOrCreate", mock.Anything, int64(601), mock.MatchedBy(func(r *dto.NoteModifyOrCreateRequest) bool {
		return r.Path == "nilcase.md"
	}), true, mock.Anything).Return(false, (*dto.NoteDTO)(nil), nil).Once()

	raw1, _ := json.Marshal(dto.NoteModifyOrCreateRequest{
		Vault:       "v1",
		Path:        "nilcase.md",
		PathHash:    "ph-nil",
		Content:     "abc",
		ContentHash: "ch-1",
		Ctime:       100,
		Mtime:       200,
		Context:     "ctx-nil",
	})
	require.NotPanics(t, func() {
		handler.NoteModify(c, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: raw1})
	})
	f1 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteModifyAck), f1.Action)
	require.Equal(t, "v1", f1.Res.Vault)
	require.Equal(t, "ctx-nil", f1.Res.Context)

	// Case 2: UpdateMtime branch preserves BOTH vault AND context (#489)
	mockNoteSvc.On("UpdateCheckWithNote", mock.Anything, int64(601), mock.MatchedBy(func(r *dto.NoteUpdateCheckRequest) bool {
		return r.Path == "mtime.md"
	})).Return("UpdateMtime", (*domain.Note)(nil), &dto.NoteDTO{
		Path:             "mtime.md",
		PathHash:         "ph-m",
		Ctime:            100,
		Mtime:            500,
		UpdatedTimestamp: 555,
	}, nil).Once()

	raw2, _ := json.Marshal(dto.NoteModifyOrCreateRequest{
		Vault:       "v1",
		Path:        "mtime.md",
		PathHash:    "ph-m",
		Content:     "same",
		ContentHash: "ch-same",
		Ctime:       100,
		Mtime:       200,
		Context:     "ctx-mtime",
	})
	handler.NoteModify(c, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: raw2})
	f2 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncMtime), f2.Action)
	require.Equal(t, "v1", f2.Res.Vault)
	require.Equal(t, "ctx-mtime", f2.Res.Context)

	// Case 3: Tombstone anti-resurrection (PR #480) -> NoteModifyAck + NoteSyncDelete, NO broadcast
	mockNoteSvc.On("UpdateCheckWithNote", mock.Anything, int64(601), mock.MatchedBy(func(r *dto.NoteUpdateCheckRequest) bool {
		return r.Path == "tomb.md"
	})).Return("Create", (*domain.Note)(nil), (*dto.NoteDTO)(nil), nil).Once()
	mockNoteSvc.On("ModifyOrCreate", mock.Anything, int64(601), mock.MatchedBy(func(r *dto.NoteModifyOrCreateRequest) bool {
		return r.Path == "tomb.md"
	}), true, mock.Anything).Return(false, &dto.NoteDTO{
		Action:           "delete",
		Path:             "tomb.md",
		PathHash:         "ph-tomb",
		UpdatedTimestamp: 8888,
	}, nil).Once()

	raw3, _ := json.Marshal(dto.NoteModifyOrCreateRequest{
		Vault:       "v1",
		Path:        "tomb.md",
		PathHash:    "ph-tomb",
		Content:     "stale",
		ContentHash: "ch-stale",
		Ctime:       100,
		Mtime:       200,
		Context:     "ctx-tomb",
	})
	handler.NoteModify(c, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: raw3})
	fAck := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteModifyAck), fAck.Action)
	require.Equal(t, "ctx-tomb", fAck.Res.Context)
	fDel := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncDelete), fDel.Action)
	require.Equal(t, "v1", fDel.Res.Vault)
	require.Equal(t, "ctx-tomb", fDel.Res.Context)

	mockNoteSvc.AssertExpectations(t)
}

// TestNoteModifyCheck_And_SettingModifyCheck_NilOnCreate verifies P0 #504 and SettingModify default timestamp.
func TestNoteModifyCheck_And_SettingModifyCheck_NilOnCreate(t *testing.T) {
	mockNoteSvc := new(mocks.MockNoteService)
	mockSettingSvc := new(mocks.MockSettingService)
	mockVaultSvc := new(mocks.MockVaultService)
	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockSettingSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockSettingSvc)
	mockVaultSvc.On("GetOrCreate", mock.Anything, int64(602), "v1").Return(&domain.Vault{ID: 1}, nil)

	mockNoteSvc.On("UpdateCheck", mock.Anything, int64(602), mock.Anything).Return("Create", (*dto.NoteDTO)(nil), nil).Once()
	mockSettingSvc.On("UpdateCheck", mock.Anything, int64(602), mock.MatchedBy(func(r *dto.SettingUpdateCheckRequest) bool {
		return r.Path == "theme.json"
	})).Return("Create", (*dto.SettingDTO)(nil), nil).Once()
	mockSettingSvc.On("UpdateCheck", mock.Anything, int64(602), mock.MatchedBy(func(r *dto.SettingUpdateCheckRequest) bool {
		return r.Path == "unchanged.json"
	})).Return("", &dto.SettingDTO{
		Path:             "unchanged.json",
		PathHash:         "sh2",
		UpdatedTimestamp: 77777,
	}, nil).Once()

	testApp := newTestAppWithServices(&app.Services{
		NoteService:    mockNoteSvc,
		SettingService: mockSettingSvc,
		VaultService:   mockVaultSvc,
	})
	noteH := NewNoteWSHandler(testApp)
	settingH := NewSettingWSHandler(testApp)
	h := newTestWSHarness(t, 602, "p:ws c:* f:note_rw,config_rw", "", false, 2)
	c := h.ServerConn

	// NoteModifyCheck on Create (nodeCheck == nil) -> MUST NOT panic, includes vault & context
	rawNoteCheck := []byte(`{"vault":"v1","path":"new.md","pathHash":"ph-new","contentHash":"ch","ctime":1,"mtime":2,"context":"ctx-nc"}`)
	require.NotPanics(t, func() {
		noteH.NoteModifyCheck(c, &pkgapp.WebSocketMessage{Type: NoteReceiveCheck, Data: rawNoteCheck})
	})
	fn := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncNeedPush), fn.Action)
	require.Equal(t, "v1", fn.Res.Vault)
	require.Equal(t, "ctx-nc", fn.Res.Context)
	dm := fn.Res.Data.(map[string]any)
	require.Equal(t, "new.md", dm["path"])
	require.Equal(t, "ph-new", dm["pathHash"])

	// SettingModifyCheck on Create (settingCheck == nil) -> MUST NOT panic, includes vault & context
	rawSetCheck := []byte(`{"vault":"v1","path":"theme.json","pathHash":"sh1","contentHash":"ch","ctime":1,"mtime":2,"context":"ctx-sc"}`)
	require.NotPanics(t, func() {
		settingH.SettingModifyCheck(c, &pkgapp.WebSocketMessage{Type: SettingReceiveCheck, Data: rawSetCheck})
	})
	fs := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingSyncNeedUpload), fs.Action)
	require.Equal(t, "v1", fs.Res.Vault)
	require.Equal(t, "ctx-sc", fs.Res.Context)

	// SettingModify default branch (no update) -> Ack LastTime MUST be settingCheck.UpdatedTimestamp (77777), NOT params.Mtime (222)
	rawSetMod := []byte(`{"vault":"v1","path":"unchanged.json","pathHash":"sh2","content":"{}","contentHash":"ch","ctime":111,"mtime":222,"context":"ctx-sm"}`)
	settingH.SettingModify(c, &pkgapp.WebSocketMessage{Type: SettingReceiveModify, Data: rawSetMod})
	fsm := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingModifyAck), fsm.Action)
	smData := fsm.Res.Data.(map[string]any)
	require.Equal(t, float64(77777), smData["lastTime"], "no-update Ack must use server UpdatedTimestamp, not client params.Mtime")
}

// TestFileUploadCheck_UpdateMtimeHasVaultAndContext verifies #489.
func TestFileUploadCheck_UpdateMtimeHasVaultAndContext(t *testing.T) {
	mockFileSvc := new(mocks.MockFileService)
	mockVaultSvc := new(mocks.MockVaultService)
	mockFileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFileSvc)
	mockVaultSvc.On("GetOrCreate", mock.Anything, int64(603), "v1").Return(&domain.Vault{ID: 1}, nil)

	mockFileSvc.On("UploadCheck", mock.Anything, int64(603), mock.Anything).Return("UpdateMtime", &dto.FileDTO{
		Path:             "img.png",
		Ctime:            100,
		Mtime:            500,
		UpdatedTimestamp: 600,
	}, nil).Once()

	testApp := newTestAppWithServices(&app.Services{
		FileService:  mockFileSvc,
		VaultService: mockVaultSvc,
	})
	fileH := NewFileWSHandler(testApp)
	h := newTestWSHarness(t, 603, "p:ws c:* f:file_rw", "", false, 2)

	raw, _ := json.Marshal(dto.FileUpdateCheckRequest{
		Vault:       "v1",
		Path:        "img.png",
		PathHash:    "fh1",
		ContentHash: "ch1",
		Size:        128,
		Ctime:       100,
		Mtime:       200,
		Context:     "ctx-file-mtime",
	})
	fileH.FileUploadCheck(h.ServerConn, &pkgapp.WebSocketMessage{Type: FileReceiveUploadCheck, Data: raw})
	f := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileSyncMtime), f.Action)
	require.Equal(t, "v1", f.Res.Vault)
	require.Equal(t, "ctx-file-mtime", f.Res.Context)
}

func makeBinaryChunkPacket(sessionID string, chunkIndex uint32, payload []byte) []byte {
	pkt := make([]byte, 40+len(payload))
	copy(pkt[:36], []byte(sessionID))
	binary.BigEndian.PutUint32(pkt[36:40], chunkIndex)
	copy(pkt[40:], payload)
	return pkt
}

func TestFileUploadErrorCorrelatesShortOrDeniedChunks(t *testing.T) {
	h := newTestWSHarness(t, 607, "p:ws c:* f:file_r", "", true, 2)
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
// 1. Concurrent duplicate chunks & repeated final chunks trigger UploadComplete EXACTLY ONCE (no nil FileHandle panic).
// 2. Out-of-bounds chunks are rejected; 0-byte file (chunkIndex==0 && len==0) succeeds cleanly.
// 3. Vault-restricted token cannot upload chunks to a disallowed vault session (#458).
// 4. UploadComplete failure cleans up both session and temp file on disk.
func TestFileUploadChunkBinary_ConcurrentDuplicateAndBoundsAndCleanup(t *testing.T) {
	tempDir := t.TempDir()

	mockFileSvc := new(mocks.MockFileService)
	mockVaultSvc := new(mocks.MockVaultService)
	mockFileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFileSvc)
	mockVaultSvc.On("GetOrCreate", mock.Anything, int64(604), mock.Anything).Return(&domain.Vault{ID: 1}, nil)

	var uploadCompleteCalls atomic.Int32
	mockFileSvc.On("UploadComplete", mock.Anything, int64(604), mock.MatchedBy(func(r *dto.FileUpdateRequest) bool {
		return r.Path == "big.bin"
	})).Run(func(args mock.Arguments) {
		uploadCompleteCalls.Add(1)
	}).Return(true, &dto.FileDTO{
		Path:             "big.bin",
		PathHash:         "ph-big",
		ContentHash:      "ch-big",
		Size:             16,
		UpdatedTimestamp: 1000,
	}, nil)

	mockFileSvc.On("UploadComplete", mock.Anything, int64(604), mock.MatchedBy(func(r *dto.FileUpdateRequest) bool {
		return r.Path == "empty.bin"
	})).Return(true, &dto.FileDTO{
		Path:             "empty.bin",
		PathHash:         "ph-empty",
		Size:             0,
		UpdatedTimestamp: 1001,
	}, nil).Once()

	mockFileSvc.On("UploadComplete", mock.Anything, int64(604), mock.MatchedBy(func(r *dto.FileUpdateRequest) bool {
		return r.Path == "fail.bin"
	})).Return(false, (*dto.FileDTO)(nil), errors.New("db write error")).Once()

	testApp := newTestAppWithServices(&app.Services{
		FileService:  mockFileSvc,
		VaultService: mockVaultSvc,
	})
	testApp.Config().App.TempPath = tempDir
	fileH := NewFileWSHandler(testApp)

	h := newTestWSHarness(t, 604, "p:ws c:* f:file_rw", "v1", false, 2)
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

	require.Equal(t, int32(1), uploadCompleteCalls.Load(), "UploadComplete MUST execute exactly ONCE despite concurrent duplicate chunks")
	require.Nil(t, c.Server.GetSession(c.UserID(), sessID), "completed session must be removed from server")
	// Verify file contents written to temp file are intact (not truncated/corrupted)
	written, err := os.ReadFile(filepath.Join(tempDir, "big.tmp"))
	require.NoError(t, err)
	require.Equal(t, "0123456789abcdef", string(written))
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
	c.Server.SetSession(c.UserID(), emptySessID, emptySess)
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(emptySessID, 0, nil))
	ef := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileUploadAck), ef.Action)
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
	c.Server.SetSession(c.UserID(), disallowedSessID, disallowedSess)
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(disallowedSessID, 0, []byte("abcd")))
	vf := h.Capture.nextFrame(t, 2*time.Second)
	require.Empty(t, vf.Action)
	require.Equal(t, map[string]any{"sessionID": disallowedSessID, "path": "secret.bin"}, vf.Res.Data)
	require.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), vf.Res.Code)
	require.Equal(t, "v2", vf.Res.Vault)
	require.Equal(t, "ctx-sec", vf.Res.Context)
	c.Server.RemoveSession(c.UserID(), disallowedSessID)

	// 4. UploadComplete failure cleans up session AND deletes temp file on disk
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
	c.Server.SetSession(c.UserID(), failSessID, failSess)
	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(failSessID, 0, []byte("fail")))
	ff := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, code.ErrorFileModifyOrCreateFailed.Code(), ff.Res.Code)
	require.Nil(t, c.Server.GetSession(c.UserID(), failSessID), "failed upload session must be removed")
	_, statErr := os.Stat(failTmp)
	require.True(t, os.IsNotExist(statErr), "temp file must be removed when UploadComplete fails")

	mockFileSvc.AssertExpectations(t)
}

// TestFileRename_DuringUploadComplete_CompensatingRename_And_CrossVaultIsolation verifies #395:
//  1. FileRename in vault-b MUST NOT touch an active upload session in vault-a with the same OldPathHash.
//  2. When FileRename arrives while UploadComplete is in flight and updates session.Path/PathHash
//     (receiving ErrorFileNotFound from DB), UploadComplete detects the rename after commit and
//     immediately runs a compensating fileService.Rename, closing the 456 race completely.
func TestFileRename_DuringUploadComplete_CompensatingRename_And_CrossVaultIsolation(t *testing.T) {
	tempDir := t.TempDir()
	mockFileSvc := new(mocks.MockFileService)
	mockVaultSvc := new(mocks.MockVaultService)
	mockFileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFileSvc)
	mockVaultSvc.On("GetOrCreate", mock.Anything, int64(605), mock.Anything).Return(&domain.Vault{ID: 1}, nil)

	inUploadComplete := make(chan struct{})
	releaseUploadComplete := make(chan struct{})

	// UploadComplete pauses so FileRename runs strictly while UploadComplete is in flight
	mockFileSvc.On("UploadComplete", mock.Anything, int64(605), mock.MatchedBy(func(r *dto.FileUpdateRequest) bool {
		return r.Vault == "vault-a" && r.Path == "old.png"
	})).Run(func(args mock.Arguments) {
		close(inUploadComplete)
		<-releaseUploadComplete
	}).Return(true, &dto.FileDTO{
		Path:             "old.png",
		PathHash:         util.EncodeHash32("old.png"),
		ContentHash:      "ch1",
		Size:             4,
		UpdatedTimestamp: 1000,
	}, nil).Once()

	// Cross-vault FileRename for vault-b fails with ErrorFileNotFound (no active session in vault-b!)
	mockFileSvc.On("Rename", mock.Anything, int64(605), mock.MatchedBy(func(r *dto.FileRenameRequest) bool {
		return r.Vault == "vault-b" && r.OldPath == "old.png"
	})).Return((*dto.FileDTO)(nil), (*dto.FileDTO)(nil), code.ErrorFileNotFound).Once()

	// First Rename for vault-a (during UploadComplete) sees DB record not committed yet -> ErrorFileNotFound
	mockFileSvc.On("Rename", mock.Anything, int64(605), mock.MatchedBy(func(r *dto.FileRenameRequest) bool {
		return r.Vault == "vault-a" && r.OldPath == "old.png" && r.Path == "new.png"
	})).Return((*dto.FileDTO)(nil), (*dto.FileDTO)(nil), code.ErrorFileNotFound).Once()

	// Second Rename for vault-a (compensating rename triggered by UploadComplete!) succeeds!
	var compensatingCalled atomic.Bool
	mockFileSvc.On("Rename", mock.Anything, int64(605), mock.MatchedBy(func(r *dto.FileRenameRequest) bool {
		return r.Vault == "vault-a" && r.OldPath == "old.png" && r.Path == "new.png"
	})).Run(func(args mock.Arguments) {
		compensatingCalled.Store(true)
	}).Return(&dto.FileDTO{Path: "old.png", PathHash: util.EncodeHash32("old.png")}, &dto.FileDTO{
		Path:             "new.png",
		PathHash:         util.EncodeHash32("new.png"),
		ContentHash:      "ch1",
		Size:             4,
		UpdatedTimestamp: 2000,
	}, nil).Once()

	testApp := newTestAppWithServices(&app.Services{
		FileService:  mockFileSvc,
		VaultService: mockVaultSvc,
	})
	fileH := NewFileWSHandler(testApp)
	h := newTestWSHarness(t, 605, "p:ws c:* f:file_rw", "", false, 2)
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
	c.Server.SetSession(c.UserID(), sessID, sess)

	// Start upload in background goroutine; wait until it enters UploadComplete
	uploadDone := make(chan struct{})
	go func() {
		defer close(uploadDone)
		fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(sessID, 0, []byte("data")))
	}()
	<-inUploadComplete

	// Timeout/disconnect cleanup must leave the temporary file to the completion goroutine.
	sess.Cleanup()
	data, err := os.ReadFile(filepath.Join(tempDir, "old.tmp"))
	require.NoError(t, err)
	require.Equal(t, "data", string(data))

	// 1. Cross-vault FileRename in vault-b MUST NOT redirect vault-a's session!
	rawOtherVault, _ := json.Marshal(dto.FileRenameRequest{
		Vault:       "vault-b",
		Path:        "hijacked.png",
		PathHash:    util.EncodeHash32("hijacked.png"),
		OldPath:     "old.png",
		OldPathHash: util.EncodeHash32("old.png"),
		Context:     "ctx-vb",
	})
	fileH.FileRename(c, &pkgapp.WebSocketMessage{Type: FileReceiveRename, Data: rawOtherVault})
	require.Equal(t, util.EncodeHash32("old.png"), sess.GetPathHash(), "vault-b rename MUST NOT mutate vault-a session")
	fVB := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, code.ErrorFileNotFound.Code(), fVB.Res.Code)
	require.Equal(t, map[string]any{"path": "hijacked.png"}, fVB.Res.Data)

	// 2. Same-vault FileRename in vault-a while UploadComplete is in flight redirects session & gets FileRenameAck
	rawSameVault, _ := json.Marshal(dto.FileRenameRequest{
		Vault:       "vault-a",
		Path:        "new.png",
		PathHash:    util.EncodeHash32("new.png"),
		OldPath:     "old.png",
		OldPathHash: util.EncodeHash32("old.png"),
		Context:     "ctx-va",
	})
	fileH.FileRename(c, &pkgapp.WebSocketMessage{Type: FileReceiveRename, Data: rawSameVault})
	fRenAck := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileRenameAck), fRenAck.Action)

	// 3. Release UploadComplete -> MUST execute compensating Rename and emit FileUploadAck for "new.png"
	close(releaseUploadComplete)
	<-uploadDone

	require.True(t, compensatingCalled.Load(), "UploadComplete MUST execute compensating Rename when session was renamed in flight")
	fUpAck := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileUploadAck), fUpAck.Action)
	ackData := fUpAck.Res.Data.(map[string]any)
	require.Equal(t, "new.png", ackData["path"])
	require.Equal(t, float64(2000), ackData["lastTime"])

	mockFileSvc.AssertExpectations(t)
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
	mockVaultSvc.On("GetOrCreate", mock.Anything, int64(606), "v1").Return(&domain.Vault{ID: 1}, nil)

	keepHash := util.EncodeHash32("keep.md")
	delLocalHash := util.EncodeHash32("del_local.md")
	delGhostHash := util.EncodeHash32("del_ghost.md")
	normNoteHash := util.EncodeHash32("sub/win.md")

	// Server list has:
	// - keep.md (server newer, content differs) -> triggers offlineSyncStrategy switch
	// - del_local.md (Action="delete", client HAS it) -> MUST emit NoteSyncDelete even when LastTime==0
	// - del_ghost.md (Action="delete", client does NOT have it) -> MUST be filtered when LastTime==0, kept when LastTime>0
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
	h := newTestWSHarness(t, 606, "p:ws c:* f:note_r,file_r,config_r", "", false, 2)
	c := h.ServerConn

	// Set an unrecognized offlineSyncStrategy via ClientInfo to test #440 fallback
	ciJSON := `{"name":"TestMac","version":"2.4.1","type":"obsidianPlugin","offlineSyncStrategy":"unknownFutureStrategy","protobuf":false}`
	h.WSS.ClientInfo(c, &pkgapp.WebSocketMessage{Type: ClientReceiveInfo, Data: []byte(ciJSON)})
	_ = h.Capture.nextFrame(t, 2*time.Second)

	// 1. Full sync (LastTime == 0) on NoteSync with read-only token + Windows backslash path + DelNotes + local-only note
	noteSyncCtx := "ctx-note-full-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, noteSyncCtx, "note", connDoneChan(c)}) })
	noteH.doNoteSync(c, &dto.NoteSyncRequest{
		Context:  noteSyncCtx,
		Vault:    "v1",
		LastTime: 0,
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
	// Full sync (LastTime==0) delete filter (#471): ONLY del_local.md emitted, del_ghost.md skipped!
	require.Equal(t, float64(1), endData["needDeleteCount"], "LastTime==0 must only emit NoteSyncDelete for notes present on client")

	// 2. Incremental sync (LastTime > 0) MUST still emit del_ghost.md as NoteSyncDelete
	incCtx := "ctx-note-inc"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, incCtx, "note", connDoneChan(c)}) })
	noteH.doNoteSync(c, &dto.NoteSyncRequest{
		Context:  incCtx,
		Vault:    "v1",
		LastTime: 100,
	})
	incEnd := h.Capture.nextFrame(t, 2*time.Second)
	incData := incEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(2), incData["needDeleteCount"], "LastTime>0 incremental sync must still emit all server deletions")

	// 3. FolderSync with read-only token + LastTime==0: DelFolders skipped, UpdateOrCreate NOT called, ghost delete filtered
	mockFolderSvc.On("ListByUpdatedTimestamp", mock.Anything, int64(606), "v1", int64(0)).Return([]*dto.FolderDTO{
		{Action: "delete", Path: "gone_dir", PathHash: util.EncodeHash32("gone_dir"), UpdatedTimestamp: 100},
	}, nil).Once()
	folderCtx := "ctx-folder-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, folderCtx, "folder", connDoneChan(c)}) })
	folderH.doFolderSync(c, &dto.FolderSyncRequest{
		Context:  folderCtx,
		Vault:    "v1",
		LastTime: 0,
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
		Context:  fileCtx,
		Vault:    "v1",
		LastTime: 0,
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

	// 5. SettingSync with read-only token + LastTime==0: skips DelSettings, skips SettingSyncNeedUpload, filters ghost delete
	mockSettingSvc.On("Sync", mock.Anything, int64(606), mock.Anything).Return([]*dto.SettingDTO{
		{Action: "delete", Path: "ghost.json", PathHash: util.EncodeHash32("ghost.json"), UpdatedTimestamp: 100},
		{Path: "app.json", PathHash: util.EncodeHash32("app.json"), ContentHash: "srv", Mtime: 100, UpdatedTimestamp: 100},
	}, nil).Once()
	setCtx := "ctx-setting-ro"
	t.Cleanup(func() { syncDownloadCacheMap.Delete(syncCacheKey{606, setCtx, "setting", connDoneChan(c)}) })
	settingH.doSettingSync(c, &dto.SettingSyncRequest{
		Context:  setCtx,
		Vault:    "v1",
		LastTime: 0,
		Settings: []dto.SettingSyncCheckRequest{
			{Path: "app.json", PathHash: util.EncodeHash32("app.json"), ContentHash: "cli-newer", Mtime: 999},
		},
		DelSettings: []dto.SettingSyncDelSetting{
			{Path: "ro_del.json", PathHash: util.EncodeHash32("ro_del.json")},
		},
	})
	fSetEnd := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingSyncEnd), fSetEnd.Action)
	fSetData := fSetEnd.Res.Data.(map[string]any)
	require.Equal(t, float64(0), fSetData["needUploadCount"], "read-only token must not emit SettingSyncNeedUpload even when client mtime is newer")
	require.Equal(t, float64(0), fSetData["needDeleteCount"])

	mockNoteSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	mockFileSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	mockSettingSvc.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
	mockNoteSvc.AssertExpectations(t)
	mockFolderSvc.AssertExpectations(t)
	mockFileSvc.AssertExpectations(t)
	mockSettingSvc.AssertExpectations(t)
}
