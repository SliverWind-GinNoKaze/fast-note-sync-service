package websocket_router

import (
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	v1 "github.com/haierkeys/fast-note-sync-service/internal/proto/v1"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// TestCheckVaultAccess_ProtobufFailClosed verifies P0 #458:
// Under Protobuf mode with a vault-restricted token, checkVaultAccess MUST decode the Protobuf
// payload via ExtractMsgMeta and strictly fail-closed on disallowed vault, empty vault, or
// malformed payload (never silently returning true).
func TestCheckVaultAccess_ProtobufFailClosed(t *testing.T) {
	h := newTestWSHarness(t, 101, "p:ws c:* f:note_rw", "vault-a", true, 3)
	c := h.ServerConn
	require.True(t, c.UseProtobuf(), "test harness client must be in Protobuf mode")

	// 1. Disallowed vault in Protobuf payload -> MUST be rejected
	pbDisallowed, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault:   "vault-b",
		Path:    "secret.md",
		Context: "ctx-disallowed",
	})
	require.NoError(t, err)
	allowed := checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: NoteReceiveModify,
		Data: pbDisallowed,
	}, zap.NewNop())
	require.False(t, allowed, "Protobuf NoteModify for disallowed vault MUST be rejected")

	f := h.Capture.nextFrame(t, 2*time.Second)
	require.True(t, f.IsBinary)
	require.Equal(t, string(NoteModifyAck), f.Action)
	require.NotNil(t, f.PBResp)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f.PBResp.Code)
	require.Equal(t, "vault-b", f.PBResp.Vault)
	require.Equal(t, "ctx-disallowed", f.PBResp.Context)
	var deniedAck v1.NoteModifyAckMessage
	require.NoError(t, proto.Unmarshal(f.PBResp.Data, &deniedAck))
	require.Equal(t, "secret.md", deniedAck.Path)

	// 2. Empty vault in Protobuf payload -> MUST fail-closed (rejected)
	pbEmptyVault, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault:   "",
		Path:    "secret.md",
		Context: "ctx-empty",
	})
	require.NoError(t, err)
	allowed = checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: NoteReceiveModify,
		Data: pbEmptyVault,
	}, zap.NewNop())
	require.False(t, allowed, "Protobuf NoteModify with empty vault MUST fail-closed")

	f = h.Capture.nextFrame(t, 2*time.Second)
	require.NotNil(t, f.PBResp)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f.PBResp.Code)
	require.Equal(t, "ctx-empty", f.PBResp.Context)
	require.NoError(t, proto.Unmarshal(f.PBResp.Data, &deniedAck))
	require.Equal(t, "secret.md", deniedAck.Path)

	// 3. Corrupted Protobuf payload -> MUST fail-closed (rejected)
	allowed = checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: NoteReceiveModify,
		Data: []byte{0xff, 0xff, 0xff, 0xff, 0x01},
	}, zap.NewNop())
	require.False(t, allowed, "corrupted Protobuf payload MUST fail-closed")

	f = h.Capture.nextFrame(t, 2*time.Second)
	require.NotNil(t, f.PBResp)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f.PBResp.Code)

	// 4. Allowed vault in Protobuf payload -> MUST pass
	pbAllowed, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault:   "vault-a",
		Path:    "ok.md",
		Context: "ctx-ok",
	})
	require.NoError(t, err)
	allowed = checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: NoteReceiveModify,
		Data: pbAllowed,
	}, zap.NewNop())
	require.True(t, allowed, "Protobuf NoteModify for allowed vault MUST pass")

	// 5. Protobuf PageAck for disallowed vault -> MUST be rejected
	pbAckDisallowed, err := proto.Marshal(&v1.NoteSyncPageAckRequest{
		Vault:     "vault-b",
		Context:   "ctx-ack",
		PageIndex: -1,
	})
	require.NoError(t, err)
	allowed = checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: NoteSyncPageAck,
		Data: pbAckDisallowed,
	}, zap.NewNop())
	require.False(t, allowed, "Protobuf NoteSyncPageAck for disallowed vault MUST be rejected")
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncPageAck), f.Action)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f.PBResp.Code)
}

// TestCheckVaultAccess_JSONFailClosed ensures JSON mode also fails closed on invalid JSON / empty vault.
func TestCheckVaultAccess_JSONFailClosed(t *testing.T) {
	h := newTestWSHarness(t, 102, "p:ws c:* f:note_rw,file_rw", "vault-a", false, 1)
	c := h.ServerConn
	require.False(t, c.UseProtobuf())

	require.False(t, checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: NoteReceiveModify,
		Data: []byte(`{invalid-json`),
	}, zap.NewNop()))
	f := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteModifyAck), f.Action)
	require.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), f.Res.Code)

	require.False(t, checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: FileReceiveUploadCheck,
		Data: []byte(`{"vault":"vault-b","context":"ctx-f1","path":"image.jpg"}`),
	}, zap.NewNop()))
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileUploadAck), f.Action, "FileUploadCheck must map to FileUploadAck, not FileUploadCheckAck")
	require.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), f.Res.Code)
	require.Equal(t, "vault-b", f.Res.Vault)
	require.Equal(t, "ctx-f1", f.Res.Context)
	require.Equal(t, map[string]any{"path": "image.jpg"}, f.Res.Data)
}

// TestResolveRBACFunction_And_TriggerRePush_Protobuf verifies:
// 1. All four *SyncPageAck actions are enforced by RBAC (note_r / file_r / config_r).
// 2. FolderModify permission denial queries FolderService (not NoteRePush) and emits FolderSyncModify/Delete.
// 3. Protobuf NoteModify permission denial directly queries NoteService and emits NoteSyncModify without "unknown action: NoteModify".
func TestResolveRBACFunction_And_TriggerRePush_Protobuf(t *testing.T) {
	require.Equal(t, "note_r", resolveRBACFunction(NoteSyncPageAck))
	require.Equal(t, "note_r", resolveRBACFunction(FolderSyncPageAck))
	require.Equal(t, "file_r", resolveRBACFunction(FileSyncPageAck))
	require.Equal(t, "config_r", resolveRBACFunction(SettingSyncPageAck))

	mockNoteSvc := new(mocks.MockNoteService)
	mockFolderSvc := new(mocks.MockFolderService)

	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockFolderSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFolderSvc)

	mockFolderSvc.On("Get", mock.Anything, int64(103), mock.MatchedBy(func(req *dto.FolderGetRequest) bool {
		return req.Vault == "v1" && req.Path == "dir/sub"
	})).Return(&dto.FolderDTO{
		Path:             "dir/sub",
		PathHash:         "fhash",
		UpdatedTimestamp: 12345,
	}, nil).Once()

	mockNoteSvc.On("Get", mock.Anything, int64(103), mock.MatchedBy(func(req *dto.NoteGetRequest) bool {
		return req.Vault == "v1" && req.Path == "doc.md"
	})).Return(&dto.NoteDTO{
		Path:             "doc.md",
		PathHash:         "nhash",
		Content:          "server authoritative content",
		ContentHash:      "chash",
		UpdatedTimestamp: 54321,
	}, nil).Once()

	testApp := newTestAppWithServices(&app.Services{
		NoteService:   mockNoteSvc,
		FolderService: mockFolderSvc,
	})

	// Read-only token (note_r only, no note_w) in Protobuf mode
	h := newTestWSHarness(t, 103, "p:ws c:* f:note_r", "", true, 3)
	c := h.ServerConn
	interceptor := NewMessageInterceptor(testApp)

	// 0. Strict NoteCommit denied -> NoteCommitAck(315) with NO compensating re-push
	pbNoteCommit, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault:      "v1",
		Path:       "doc.md",
		PathHash:   "nhash",
		Content:    "unauthorized commit",
		BaseHash:   "absent",
		ClientOpId: "op-commit-denied",
		Context:    "ctx-commit",
	})
	require.NoError(t, err)
	require.False(t, interceptor(c, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: pbNoteCommit}))
	f0 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, NoteCommitAck, f0.Action)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f0.PBResp.Code)
	var commitDeniedAck v1.NoteModifyAckMessage
	require.NoError(t, proto.Unmarshal(f0.PBResp.Data, &commitDeniedAck))
	require.Equal(t, "op-commit-denied", commitDeniedAck.GetClientOpId())

	// 1. FolderModify denied -> FolderModifyAck(315) + FolderSyncModify (NOT NoteRePush!)
	pbFolderMod, err := proto.Marshal(&v1.FolderCreateRequest{
		Vault:    "v1",
		Path:     "dir\\sub",
		PathHash: "oldhash",
		Context:  "ctx-folder",
	})
	require.NoError(t, err)
	require.False(t, interceptor(c, &pkgapp.WebSocketMessage{Type: FolderReceiveModify, Data: pbFolderMod}))

	f1 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FolderModifyAck), f1.Action)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f1.PBResp.Code)

	f2 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FolderSyncModify), f2.Action)
	var pbFolderMsg v1.FolderSyncModifyMessage
	require.NoError(t, proto.Unmarshal(f2.PBResp.Data, &pbFolderMsg))
	require.Equal(t, "dir/sub", pbFolderMsg.Path)

	// 2. NoteModify denied in Protobuf mode -> NoteModifyAck(315) + NoteSyncModify
	pbNoteMod, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault:    "v1",
		Path:     "doc.md",
		PathHash: "nhash",
		Content:  "unauthorized local edit",
		Context:  "ctx-note",
	})
	require.NoError(t, err)
	require.False(t, interceptor(c, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: pbNoteMod}))

	f3 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteModifyAck), f3.Action)
	require.Equal(t, int32(code.ErrorAuthTokenScopeRestricted.Code()), f3.PBResp.Code)

	f4 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncModify), f4.Action)
	var pbNoteMsg v1.NoteSyncModifyMessage
	require.NoError(t, proto.Unmarshal(f4.PBResp.Data, &pbNoteMsg))
	require.Equal(t, "server authoritative content", pbNoteMsg.Content)

	// 3. Protobuf NoteRename denied -> NoteRenameAck(315) + NoteSyncRename rollback
	pbNoteRename, err := proto.Marshal(&v1.NoteRenameRequest{
		Vault:       "v1",
		Path:        "new.md",
		PathHash:    "newh",
		OldPath:     "old.md",
		OldPathHash: "oldh",
		Context:     "ctx-ren",
	})
	require.NoError(t, err)
	require.False(t, interceptor(c, &pkgapp.WebSocketMessage{Type: NoteReceiveRename, Data: pbNoteRename}))

	f5 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteRenameAck), f5.Action)
	f6 := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncRename), f6.Action)
	var pbRenMsg v1.NoteSyncRenameMessage
	require.NoError(t, proto.Unmarshal(f6.PBResp.Data, &pbRenMsg))
	require.Equal(t, "old.md", pbRenMsg.Path)
	require.Equal(t, "new.md", pbRenMsg.OldPath)

	mockFolderSvc.AssertExpectations(t)
	mockNoteSvc.AssertExpectations(t)
}

// TestProtobufMapper_ValuePtrAndNoJSONFallbackAndUTF8 verifies #436 and #448:
// 1. FileSyncUpdate encodes both value and pointer dto.FileSyncModifyMessage into valid Protobuf.
// 2. Known action with mismatched payload type returns an error instead of falling back to json.Marshal.
// 3. Invalid UTF-8 strings in content/path/message are sanitized with U+FFFD and encode cleanly.
func TestProtobufMapper_ValuePtrAndNoJSONFallbackAndUTF8(t *testing.T) {
	// 1. Value & pointer compatibility for FileSyncUpdate (#436)
	valMsg := dto.FileSyncModifyMessage{
		Path:             "img/a.png",
		PathHash:         "ph1",
		ContentHash:      "ch1",
		Size:             1024,
		Ctime:            100,
		Mtime:            200,
		UpdatedTimestamp: 300,
	}
	for _, tc := range []struct {
		name string
		data any
	}{
		{"value", valMsg},
		{"pointer", &valMsg},
	} {
		t.Run("FileSyncUpdate_"+tc.name, func(t *testing.T) {
			raw, err := EnSendDTOToProtobuf(FileSyncUpdate, &pkgapp.Res{
				Code:   1,
				Status: true,
				Vault:  "v1",
				Data:   tc.data,
			})
			require.NoError(t, err)
			require.Equal(t, "pb", string(raw[:2]))

			var env v1.WSMessage
			require.NoError(t, proto.Unmarshal(raw[2:], &env))
			require.Equal(t, string(FileSyncUpdate), env.Type)

			var wsResp v1.WSResponse
			require.NoError(t, proto.Unmarshal(env.Data, &wsResp))

			var pbFile v1.FileSyncModifyMessage
			require.NoError(t, proto.Unmarshal(wsResp.Data, &pbFile))
			require.Equal(t, "img/a.png", pbFile.Path)
			require.Equal(t, int64(1024), pbFile.Size)
			require.Equal(t, int64(300), pbFile.LastTime)
		})
	}

	// 2. Known action with wrong payload type MUST return error (NO silent JSON fallback into PB bytes!)
	_, err := EnSendDTOToProtobuf(FileSyncUpdate, &pkgapp.Res{
		Code:   1,
		Status: true,
		Vault:  "v1",
		Path:   "bad.png",
		Data:   "wrong-type-string",
	})
	require.Error(t, err, "known Protobuf action with mismatched payload type MUST return error")
	require.Contains(t, err.Error(), string(FileSyncUpdate))
	require.Contains(t, err.Error(), "v1")

	_, err = EnSendDTOToProtobuf(NoteSyncModify, &pkgapp.Res{
		Code:   1,
		Status: true,
		Vault:  "v2",
		Data:   (*dto.NoteSyncModifyMessage)(nil),
	})
	require.Error(t, err, "nil pointer payload for known action MUST return error")

	metadata := map[string]string{"path": "x.bin", "sessionID": "test-session"}
	_, err = EnSendDTOToProtobuf(FileUploadAck, &pkgapp.Res{Code: 1, Status: true, Data: metadata})
	require.Error(t, err, "success ACKs must still use typed DTOs")
	errorFrame, err := EnSendDTOToProtobuf(FileUploadAck, &pkgapp.Res{
		Code: code.ErrorInvalidParams.Code(), Status: false, Data: metadata,
	})
	require.NoError(t, err)
	var errorEnvelope v1.WSMessage
	require.NoError(t, proto.Unmarshal(errorFrame[2:], &errorEnvelope))
	var errorResp v1.WSResponse
	require.NoError(t, proto.Unmarshal(errorEnvelope.Data, &errorResp))
	require.JSONEq(t, `{"sessionID":"test-session","path":"x.bin"}`, string(errorResp.Data))

	// 3. Invalid UTF-8 bytes are sanitized cleanly (#448)
	invalidUTF8 := "hello \xff\xfe world"
	raw, err := EnSendDTOToProtobuf(NoteSyncModify, &pkgapp.Res{
		Code:    1,
		Status:  true,
		Vault:   "v\xff1",
		Message: "ok \xfe",
		Data: dto.NoteSyncModifyMessage{
			Path:        "notes/bad\xff.md",
			PathHash:    "ph",
			Content:     invalidUTF8,
			ContentHash: "ch",
		},
	})
	require.NoError(t, err, "invalid UTF-8 MUST be sanitized rather than failing proto.Marshal")

	var env v1.WSMessage
	require.NoError(t, proto.Unmarshal(raw[2:], &env))
	var wsResp v1.WSResponse
	require.NoError(t, proto.Unmarshal(env.Data, &wsResp))
	var pbNote v1.NoteSyncModifyMessage
	require.NoError(t, proto.Unmarshal(wsResp.Data, &pbNote))
	require.Equal(t, "hello \uFFFD world", pbNote.Content)
	require.Equal(t, "notes/bad\uFFFD.md", pbNote.Path)
	require.Equal(t, "v\uFFFD1", wsResp.Vault)
}
