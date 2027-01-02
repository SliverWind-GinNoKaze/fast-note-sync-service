package websocket_router

import (
	"bytes"
	"crypto/sha256"
	stdjson "encoding/json"
	"fmt"

	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	v1 "github.com/haierkeys/fast-note-sync-service/internal/proto/v1"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	pkgjson "github.com/haierkeys/fast-note-sync-service/pkg/json"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

// requireJSONDataMap extracts the JSON response data as a generic map.
func requireJSONDataMap(t *testing.T, f capturedWSFrame) map[string]any {
	t.Helper()
	require.NotNil(t, f.Res, "frame %q must carry a JSON response", f.Action)
	data, ok := f.Res.Data.(map[string]any)
	require.True(t, ok, "expected JSON data map, got %T", f.Res.Data)
	return data
}

// TestClientOpID_MapperRoundTrip covers all 11 request DTOs and all 11 ACK DTOs across
// Protobuf and JSON (including legacy empty clientOpId behavior).
func TestClientOpID_MapperRoundTrip(t *testing.T) {
	const pbOp = "op-req-pb"
	const jsonOp = "op-req-json"

	type reqCase struct {
		name   string
		action string
		pb     proto.Message
		newDTO func() any
		getOp  func(any) string
	}
	reqCases := []reqCase{
		{
			"NoteModify", NoteReceiveModify,
			&v1.NoteModifyOrCreateRequest{Vault: "v1", Path: "a.md", PathHash: "ph", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.NoteModifyOrCreateRequest{} },
			func(v any) string { return v.(*dto.NoteModifyOrCreateRequest).ClientOpID },
		},
		{
			"NoteDelete", NoteReceiveDelete,
			&v1.NoteDeleteRequest{Vault: "v1", Path: "a.md", PathHash: "ph", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.NoteDeleteRequest{} },
			func(v any) string { return v.(*dto.NoteDeleteRequest).ClientOpID },
		},
		{
			"NoteRename", NoteReceiveRename,
			&v1.NoteRenameRequest{Vault: "v1", Path: "b.md", PathHash: "phb", OldPath: "a.md", OldPathHash: "pha", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.NoteRenameRequest{} },
			func(v any) string { return v.(*dto.NoteRenameRequest).ClientOpID },
		},
		{
			"FileUploadCheck", FileReceiveUploadCheck,
			&v1.FileUploadCheckRequest{Vault: "v1", Path: "a.bin", PathHash: "ph", ContentHash: "ch", Size: 4, Ctime: 1, Mtime: 2, Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.FileUpdateCheckRequest{} },
			func(v any) string { return v.(*dto.FileUpdateCheckRequest).ClientOpID },
		},
		{
			"FileDelete", FileReceiveDelete,
			&v1.FileDeleteRequest{Vault: "v1", Path: "a.bin", PathHash: "ph", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.FileDeleteRequest{} },
			func(v any) string { return v.(*dto.FileDeleteRequest).ClientOpID },
		},
		{
			"FileRename", FileReceiveRename,
			&v1.FileRenameRequest{Vault: "v1", Path: "b.bin", PathHash: "phb", OldPath: "a.bin", OldPathHash: "pha", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.FileRenameRequest{} },
			func(v any) string { return v.(*dto.FileRenameRequest).ClientOpID },
		},
		{
			"SettingModify", SettingReceiveModify,
			&v1.SettingModifyOrCreateRequest{Vault: "v1", Path: "s.json", PathHash: "ph", Content: "{}", ContentHash: "ch", Ctime: 1, Mtime: 2, Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.SettingModifyOrCreateRequest{} },
			func(v any) string { return v.(*dto.SettingModifyOrCreateRequest).ClientOpID },
		},
		{
			"SettingDelete", SettingReceiveDelete,
			&v1.SettingDeleteRequest{Vault: "v1", Path: "s.json", PathHash: "ph", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.SettingDeleteRequest{} },
			func(v any) string { return v.(*dto.SettingDeleteRequest).ClientOpID },
		},
		{
			"FolderCreate", FolderReceiveModify,
			&v1.FolderCreateRequest{Vault: "v1", Path: "dir", PathHash: "ph", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.FolderCreateRequest{} },
			func(v any) string { return v.(*dto.FolderCreateRequest).ClientOpID },
		},
		{
			"FolderDelete", FolderReceiveDelete,
			&v1.FolderDeleteRequest{Vault: "v1", Path: "dir", PathHash: "ph", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.FolderDeleteRequest{} },
			func(v any) string { return v.(*dto.FolderDeleteRequest).ClientOpID },
		},
		{
			"FolderRename", FolderReceiveRename,
			&v1.FolderRenameRequest{Vault: "v1", Path: "newdir", PathHash: "phn", OldPath: "olddir", OldPathHash: "pho", Context: "ctx", ClientOpId: pbOp},
			func() any { return &dto.FolderRenameRequest{} },
			func(v any) string { return v.(*dto.FolderRenameRequest).ClientOpID },
		},
	}

	for _, tc := range reqCases {
		t.Run("Request_"+tc.name, func(t *testing.T) {
			rawPB, err := proto.Marshal(tc.pb)
			require.NoError(t, err)
			dtoObj := tc.newDTO()
			ok, err := DeReceiveProtobufToDTO(tc.action, rawPB, dtoObj)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, pbOp, tc.getOp(dtoObj), "protobuf request must map clientOpId into DTO")
			require.Equal(t, pbOp, ExtractClientOpID(true, tc.action, rawPB))

			// JSON DTO parsing via pkg/json accepts clientOpId and legacy payloads.
			jsonObj := tc.newDTO()
			require.NoError(t, pkgjson.Unmarshal([]byte(`{"vault":"v1","path":"a.md","clientOpId":"`+jsonOp+`"}`), jsonObj))
			require.Equal(t, jsonOp, tc.getOp(jsonObj), "JSON request must parse clientOpId")
			require.Equal(t, jsonOp, ExtractClientOpID(false, tc.action, []byte(`{"clientOpId":"`+jsonOp+`"}`)))

			legacy := tc.newDTO()
			require.NoError(t, pkgjson.Unmarshal([]byte(`{"vault":"v1","path":"a.md"}`), legacy))
			require.Empty(t, tc.getOp(legacy), "legacy JSON request without clientOpId must yield empty")
		})
	}

	type ackCase struct {
		name   string
		action WebSocketSendAction
		dto    func(op string) any
		decode func(t *testing.T, raw []byte) (path, op string)
	}
	ackCases := []ackCase{
		{
			"NoteModifyAck", NoteModifyAck,
			func(op string) any {
				return dto.NoteModifyAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.NoteModifyAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"NoteRenameAck", NoteRenameAck,
			func(op string) any {
				return dto.NoteRenameAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.NoteRenameAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"NoteDeleteAck", NoteDeleteAck,
			func(op string) any {
				return dto.NoteDeleteAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.NoteDeleteAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"FileRenameAck", FileRenameAck,
			func(op string) any {
				return dto.FileRenameAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.FileRenameAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"FileUploadAck", FileUploadAck,
			func(op string) any {
				return dto.FileUploadAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.FileUploadAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"FileDeleteAck", FileDeleteAck,
			func(op string) any {
				return dto.FileDeleteAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.FileDeleteAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"SettingModifyAck", SettingModifyAck,
			func(op string) any {
				return dto.SettingModifyAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.SettingModifyAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"SettingDeleteAck", SettingDeleteAck,
			func(op string) any {
				return dto.SettingDeleteAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.SettingDeleteAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"FolderModifyAck", FolderModifyAck,
			func(op string) any {
				return dto.FolderModifyAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.FolderModifyAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"FolderRenameAck", FolderRenameAck,
			func(op string) any {
				return dto.FolderRenameAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.FolderRenameAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
		{
			"FolderDeleteAck", FolderDeleteAck,
			func(op string) any {
				return dto.FolderDeleteAckMessage{LastTime: 1, Path: "p", PathHash: "ph", ClientOpID: op}
			},
			func(t *testing.T, raw []byte) (string, string) {
				var m v1.FolderDeleteAckMessage
				require.NoError(t, proto.Unmarshal(raw, &m))
				return m.GetPath(), m.GetClientOpId()
			},
		},
	}

	decodeLayer := func(t *testing.T, frame []byte) (string, []byte) {
		t.Helper()
		require.True(t, len(frame) > 2 && frame[0] == 'p' && frame[1] == 'b')
		var env v1.WSMessage
		require.NoError(t, proto.Unmarshal(frame[2:], &env))
		var resp v1.WSResponse
		require.NoError(t, proto.Unmarshal(env.Data, &resp))
		return env.GetType(), resp.GetData()
	}

	for _, tc := range ackCases {
		t.Run("Ack_"+tc.name, func(t *testing.T) {
			const op = "op-ack"
			raw, err := EnSendDTOToProtobuf(tc.action, &pkgapp.Res{Code: 1, Status: true, Data: tc.dto(op)})
			require.NoError(t, err)
			actionType, payload := decodeLayer(t, raw)
			require.Equal(t, string(tc.action), actionType)
			path, gotOp := tc.decode(t, payload)
			require.Equal(t, "p", path)
			require.Equal(t, op, gotOp)

			// JSON ACK includes clientOpId when present and omits it when empty.
			withOp, err := stdjson.Marshal(tc.dto(op))
			require.NoError(t, err)
			require.Contains(t, string(withOp), `"clientOpId":"op-ack"`)
			legacy, err := stdjson.Marshal(tc.dto(""))
			require.NoError(t, err)
			require.NotContains(t, string(legacy), "clientOpId")

			// Protobuf error ACK metadata echoes clientOpId too.
			errRaw, err := EnSendDTOToProtobuf(tc.action, &pkgapp.Res{
				Code: code.ErrorInvalidParams.Code(), Status: false,
				Data: map[string]string{"path": "err.md", "clientOpId": "op-err"},
			})
			require.NoError(t, err)
			_, errPayload := decodeLayer(t, errRaw)
			errPath, errOp := tc.decode(t, errPayload)
			require.Equal(t, "err.md", errPath)
			require.Equal(t, "op-err", errOp)

			// Legacy protobuf success and error ACKs leave clientOpId empty.
			legacyRaw, err := EnSendDTOToProtobuf(tc.action, &pkgapp.Res{Code: 1, Status: true, Data: tc.dto("")})
			require.NoError(t, err)
			_, legacyPayload := decodeLayer(t, legacyRaw)
			_, legacyOp := tc.decode(t, legacyPayload)
			require.Empty(t, legacyOp)
			legacyErrRaw, err := EnSendDTOToProtobuf(tc.action, &pkgapp.Res{
				Code: code.ErrorInvalidParams.Code(), Status: false,
				Data: map[string]string{"path": "legacy.md"},
			})
			require.NoError(t, err)
			_, legacyErrPayload := decodeLayer(t, legacyErrRaw)
			legacyErrPath, legacyErrOp := tc.decode(t, legacyErrPayload)
			require.Equal(t, "legacy.md", legacyErrPath)
			require.Empty(t, legacyErrOp)
		})
	}
}

// TestClientOpID_HandlersJSON_AllACKs verifies strict *Commit* JSON ACKs echo clientOpId
// and retired legacy WS write actions return commit-required rejections carrying clientOpId.
func TestClientOpID_HandlersJSON_AllACKs(t *testing.T) {
	testApp, _, h := setupVNextWSFixture(t, 701, false, "p:ws c:* f:note_rw,file_rw,config_rw", "v")
	testApp.Config().App.TempPath = t.TempDir()
	noteH := NewNoteWSHandler(testApp)
	fileH := NewFileWSHandler(testApp)
	settingH := NewSettingWSHandler(testApp)
	folderH := NewFolderWSHandler(testApp)
	c := h.ServerConn

	// --- NoteCommit / NoteCommitRename / NoteCommitDelete ---
	raw, _ := stdjson.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "note-ok.md", PathHash: util.EncodeHash32("note-ok.md"),
		Content: "x", ContentHash: util.EncodeHash32("x"), BaseHash: "absent", Ctime: 1, Mtime: 2, Context: "ctx-nm", ClientOpID: "op-note-ok",
	})
	noteH.NoteCommit(c, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: raw})
	f := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteCommitAck), f.Action)
	require.True(t, f.Res.Status)
	noteAckData := requireJSONDataMap(t, f)
	require.Equal(t, "op-note-ok", noteAckData["clientOpId"])
	require.Equal(t, "note-ok.md", noteAckData["path"])
	noteRev, _ := noteAckData["revision"].(string)
	require.NotEmpty(t, noteRev)

	raw, _ = stdjson.Marshal(dto.StructureCommitRequest{
		Vault: "v", OldPath: "note-ok.md", Path: "note-new.md", BaseHash: noteRev, Context: "ctx-nr", ClientOpID: "op-note-ren",
	})
	noteH.NoteStructureCommit(c, &pkgapp.WebSocketMessage{Type: NoteReceiveCommitRename, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteCommitRenameAck), f.Action)
	require.True(t, f.Res.Status)
	renData := requireJSONDataMap(t, f)
	require.Equal(t, "op-note-ren", renData["clientOpId"])
	renRev, _ := renData["revision"].(string)

	raw, _ = stdjson.Marshal(dto.StructureCommitRequest{
		Vault: "v", Path: "note-new.md", BaseHash: renRev, Context: "ctx-nd", ClientOpID: "op-note-del",
	})
	noteH.NoteStructureCommit(c, &pkgapp.WebSocketMessage{Type: NoteReceiveCommitDelete, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteCommitDeleteAck), f.Action)
	require.True(t, f.Res.Status)
	require.Equal(t, "op-note-del", requireJSONDataMap(t, f)["clientOpId"])

	// --- SettingCommit / SettingCommitDelete ---
	raw, _ = stdjson.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "setting-ok.json", PathHash: util.EncodeHash32("setting-ok.json"),
		Content: "{}", ContentHash: util.EncodeHash32("{}"), BaseHash: "absent", Ctime: 1, Mtime: 2, Context: "ctx-sm", ClientOpID: "op-set-ok",
	})
	settingH.SettingCommit(c, &pkgapp.WebSocketMessage{Type: SettingReceiveCommit, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingCommitAck), f.Action)
	require.True(t, f.Res.Status)
	setData := requireJSONDataMap(t, f)
	require.Equal(t, "op-set-ok", setData["clientOpId"])
	setRev, _ := setData["revision"].(string)

	raw, _ = stdjson.Marshal(dto.StructureCommitRequest{
		Vault: "v", Path: "setting-ok.json", BaseHash: setRev, Context: "ctx-sd", ClientOpID: "op-set-del",
	})
	settingH.ResourceStructureCommit(c, &pkgapp.WebSocketMessage{Type: SettingReceiveCommitDelete, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(SettingCommitDeleteAck), f.Action)
	require.True(t, f.Res.Status)
	require.Equal(t, "op-set-del", requireJSONDataMap(t, f)["clientOpId"])

	// --- FolderCommit / FolderCommitRename / FolderCommitDelete ---
	raw, _ = stdjson.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "folder-ok", PathHash: util.EncodeHash32("folder-ok"),
		BaseHash: "absent", Ctime: 1, Mtime: 2, Context: "ctx-fa", ClientOpID: "op-folder-add",
	})
	folderH.FolderCommit(c, &pkgapp.WebSocketMessage{Type: FolderReceiveCommit, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FolderCommitAck), f.Action)
	require.True(t, f.Res.Status)
	dirData := requireJSONDataMap(t, f)
	require.Equal(t, "op-folder-add", dirData["clientOpId"])
	dirRev, _ := dirData["revision"].(string)

	raw, _ = stdjson.Marshal(dto.StructureCommitRequest{
		Vault: "v", OldPath: "folder-ok", Path: "folder-new", BaseHash: dirRev, Context: "ctx-fr", ClientOpID: "op-folder-ren",
	})
	folderH.ResourceStructureCommit(c, &pkgapp.WebSocketMessage{Type: FolderReceiveCommitRename, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FolderCommitRenameAck), f.Action)
	require.True(t, f.Res.Status)
	dirRenData := requireJSONDataMap(t, f)
	require.Equal(t, "op-folder-ren", dirRenData["clientOpId"])
	dirRenRev, _ := dirRenData["revision"].(string)

	raw, _ = stdjson.Marshal(dto.StructureCommitRequest{
		Vault: "v", Path: "folder-new", BaseHash: dirRenRev, Context: "ctx-fd", ClientOpID: "op-folder-del",
	})
	folderH.ResourceStructureCommit(c, &pkgapp.WebSocketMessage{Type: FolderReceiveCommitDelete, Data: raw})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FolderCommitDeleteAck), f.Action)
	require.True(t, f.Res.Status)
	require.Equal(t, "op-folder-del", requireJSONDataMap(t, f)["clientOpId"])

	// --- Legacy handlers reject with echoed clientOpId ---
	rawLegacy, _ := stdjson.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "legacy.md", PathHash: util.EncodeHash32("legacy.md"),
		Content: "x", ContentHash: "ch", Ctime: 1, Mtime: 2, Context: "ctx-legacy", ClientOpID: "op-legacy-note",
	})
	noteH.NoteModify(c, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: rawLegacy})
	fLegacy := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteModifyAck), fLegacy.Action)
	require.False(t, fLegacy.Res.Status)
	require.Equal(t, "NOTE_COMMIT_REQUIRED", fLegacy.Res.Details)
	require.Equal(t, "op-legacy-note", requireJSONDataMap(t, fLegacy)["clientOpId"])

	rawLegacyFile, _ := stdjson.Marshal(dto.FileUpdateCheckRequest{
		Vault: "v", Path: "legacy.bin", PathHash: util.EncodeHash32("legacy.bin"),
		ContentHash: "ch", Size: 4, Ctime: 1, Mtime: 2, Context: "ctx-lf", ClientOpID: "op-legacy-file",
	})
	fileH.FileUploadCheck(c, &pkgapp.WebSocketMessage{Type: FileReceiveUploadCheck, Data: rawLegacyFile})
	fLegacyFile := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileUploadAck), fLegacyFile.Action)
	require.False(t, fLegacyFile.Res.Status)
	require.Equal(t, "FILE_COMMIT_REQUIRED", fLegacyFile.Res.Details)
	require.Equal(t, "op-legacy-file", requireJSONDataMap(t, fLegacyFile)["clientOpId"])
}

// TestClientOpID_HandlersProtobuf_MainPaths verifies Protobuf strict commit paths end-to-end
// (request decode -> ACK encode) and legacy rejection with clientOpId echo.
func TestClientOpID_HandlersProtobuf_MainPaths(t *testing.T) {
	testApp, _, h := setupVNextWSFixture(t, 702, true, "p:ws c:* f:note_rw,file_rw,config_rw", "v")
	testApp.Config().App.TempPath = t.TempDir()
	noteH := NewNoteWSHandler(testApp)
	fileH := NewFileWSHandler(testApp)
	c := h.ServerConn
	require.True(t, c.UseProtobuf())

	// --- Protobuf NoteCommit success ---
	pbReq, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault: "v", Path: "pb-note.md", PathHash: util.EncodeHash32("pb-note.md"),
		Content: "x", ContentHash: util.EncodeHash32("x"), BaseHash: "absent",
		Ctime: 1, Mtime: 2, Context: "ctx-pb", ClientOpId: "op-pb-note",
	})
	require.NoError(t, err)
	noteH.NoteCommit(c, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: pbReq})
	f := h.Capture.nextFrame(t, 2*time.Second)
	require.True(t, f.IsBinary)
	require.Equal(t, string(NoteCommitAck), f.Action)
	var noteAck v1.NoteModifyAckMessage
	require.NoError(t, proto.Unmarshal(f.PBResp.Data, &noteAck))
	require.Equal(t, "pb-note.md", noteAck.GetPath())
	require.Equal(t, "op-pb-note", noteAck.GetClientOpId())

	// --- Protobuf legacy FileUploadCheck rejection preserves clientOpId ---
	pbFileHash := util.EncodeHash32("pb-file.bin")
	pbReq, err = proto.Marshal(&v1.FileUploadCheckRequest{
		Vault: "v", Path: "pb-file.bin", PathHash: pbFileHash, ContentHash: "ch",
		Size: 4, Ctime: 1, Mtime: 2, Context: "ctx-pb-file", ClientOpId: "op-pb-file",
	})
	require.NoError(t, err)
	fileH.FileUploadCheck(c, &pkgapp.WebSocketMessage{Type: FileReceiveUploadCheck, Data: pbReq})
	f = h.Capture.nextFrame(t, 2*time.Second)
	require.True(t, f.IsBinary)
	require.Equal(t, string(FileUploadAck), f.Action)
	require.False(t, f.PBResp.Status)
	var fileAck v1.FileUploadAckMessage
	require.NoError(t, proto.Unmarshal(f.PBResp.Data, &fileAck))
	require.Equal(t, "pb-file.bin", fileAck.GetPath())
	require.Equal(t, "op-pb-file", fileAck.GetClientOpId())
}

// TestClientOpID_InterceptorEchoesBothProtocols verifies vault/permission interception error
// ACKs echo clientOpId in JSON and Protobuf, while compensating messages never leak it.
func TestClientOpID_InterceptorEchoesBothProtocols(t *testing.T) {
	// --- JSON vault-scope rejection ---
	h := newTestWSHarness(t, 703, "p:ws c:* f:note_r", "vault-a", false, 3)
	c := h.ServerConn
	require.False(t, checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: FileReceiveCommit,
		Data: []byte(`{"vault":"vault-b","path":"image.jpg","context":"ctx-v","clientOpId":"op-vault-json"}`),
	}, zap.NewNop()))
	f := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileCommitAck), f.Action)
	require.Equal(t, code.ErrorAuthTokenScopeRestricted.Code(), f.Res.Code)
	require.Equal(t, "op-vault-json", requireJSONDataMap(t, f)["clientOpId"])
	require.Equal(t, "image.jpg", requireJSONDataMap(t, f)["path"])

	// Legacy JSON vault rejection keeps the exact path-only data map when clientOpId is absent.
	require.False(t, checkVaultAccess(c, &pkgapp.WebSocketMessage{
		Type: FileReceiveCommit,
		Data: []byte(`{"vault":"vault-b","path":"legacy.jpg","context":"ctx-v"}`),
	}, zap.NewNop()))
	legacyFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, map[string]any{"path": "legacy.jpg"}, legacyFrame.Res.Data)

	// --- JSON permission denial on NoteCommit (does not leak opId into compensating NoteSyncModify) ---
	mockNoteSvc := new(mocks.MockNoteService)
	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockNoteSvc.On("Get", mock.Anything, int64(704), mock.MatchedBy(func(r *dto.NoteGetRequest) bool {
		return r.Path == "doc.md"
	})).Return(&dto.NoteDTO{
		Path: "doc.md", PathHash: "ph-doc", Content: "server", ContentHash: "sh-doc",
		Ctime: 1, Mtime: 2, UpdatedTimestamp: 1234,
	}, nil).Once()
	appContainer := newTestAppWithServices(&app.Services{NoteService: mockNoteSvc})
	interceptor := NewMessageInterceptor(appContainer)
	hRBAC := newTestWSHarness(t, 704, "p:ws c:* f:note_r", "", false, 3)
	cRBAC := hRBAC.ServerConn
	raw, _ := stdjson.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v1", Path: "doc.md", PathHash: "ph-doc", Context: "ctx-rbac", ClientOpID: "op-rbac-json",
	})
	require.False(t, interceptor(cRBAC, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: raw}))
	fAck := hRBAC.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteCommitAck), fAck.Action)
	require.False(t, fAck.Res.Status)
	require.Equal(t, "op-rbac-json", requireJSONDataMap(t, fAck)["clientOpId"])
	require.Equal(t, "doc.md", requireJSONDataMap(t, fAck)["path"])
	// Strict commits never trigger rollback. Only a denied legacy write
	// from a reader should receive a separate, uncorrelated correction.
	require.Empty(t, hRBAC.Capture.drainFrames(20*time.Millisecond))
	require.False(t, interceptor(cRBAC, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: raw}))
	require.Equal(t, NoteModifyAck, hRBAC.Capture.nextFrame(t, time.Second).Action)
	fRePush := hRBAC.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncModify), fRePush.Action)
	require.NotContains(t, requireJSONDataMap(t, fRePush), "clientOpId")
	rawRePush, err := stdjson.Marshal(fRePush.Res)
	require.NoError(t, err)
	require.NotContains(t, string(rawRePush), "op-rbac-json")
	mockNoteSvc.AssertExpectations(t)

	// --- Protobuf vault-scope rejection ---
	hPB := newTestWSHarness(t, 705, "p:ws c:* f:note_rw", "vault-a", true, 3)
	cPB := hPB.ServerConn
	pbReq, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault: "vault-b", Path: "secret.md", PathHash: "ph-s", Context: "ctx-pb-v", ClientOpId: "op-vault-pb",
	})
	require.NoError(t, err)
	require.False(t, checkVaultAccess(cPB, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: pbReq}, zap.NewNop()))
	fPB := hPB.Capture.nextFrame(t, 2*time.Second)
	require.True(t, fPB.IsBinary)
	require.Equal(t, string(NoteCommitAck), fPB.Action)
	var deniedAck v1.NoteModifyAckMessage
	require.NoError(t, proto.Unmarshal(fPB.PBResp.Data, &deniedAck))
	require.Equal(t, "secret.md", deniedAck.GetPath())
	require.Equal(t, "op-vault-pb", deniedAck.GetClientOpId())

	// Protobuf rejection leaves clientOpId empty when request omits it.
	pbLegacy, err := proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault: "vault-b", Path: "legacy-secret.md", PathHash: "ph-ls", Context: "ctx-pb-l",
	})
	require.NoError(t, err)
	require.False(t, checkVaultAccess(cPB, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: pbLegacy}, zap.NewNop()))
	fPBLegacy := hPB.Capture.nextFrame(t, 2*time.Second)
	var legacyDenied v1.NoteModifyAckMessage
	require.NoError(t, proto.Unmarshal(fPBLegacy.PBResp.Data, &legacyDenied))
	require.Equal(t, "legacy-secret.md", legacyDenied.GetPath())
	require.Empty(t, legacyDenied.GetClientOpId())

	// --- Protobuf permission denial on NoteCommit ---
	mockNoteSvcPB := new(mocks.MockNoteService)
	mockNoteSvcPB.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvcPB)
	mockNoteSvcPB.On("Get", mock.Anything, int64(706), mock.MatchedBy(func(r *dto.NoteGetRequest) bool {
		return r.Path == "doc.md"
	})).Return(&dto.NoteDTO{
		Path: "doc.md", PathHash: "ph-doc", Content: "server", ContentHash: "sh-doc",
		Ctime: 1, Mtime: 2, UpdatedTimestamp: 1234,
	}, nil).Once()
	appContainerPB := newTestAppWithServices(&app.Services{NoteService: mockNoteSvcPB})
	interceptorPB := NewMessageInterceptor(appContainerPB)
	hRBACPB := newTestWSHarness(t, 706, "p:ws c:* f:note_r", "", true, 3)
	cRBACPB := hRBACPB.ServerConn
	pbReq, err = proto.Marshal(&v1.NoteModifyOrCreateRequest{
		Vault: "v1", Path: "doc.md", PathHash: "ph-doc", Context: "ctx-rbac-pb", ClientOpId: "op-rbac-pb",
	})
	require.NoError(t, err)
	require.False(t, interceptorPB(cRBACPB, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: pbReq}))
	fPBAck := hRBACPB.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteCommitAck), fPBAck.Action)
	require.False(t, fPBAck.PBResp.Status)
	var rbacDenied v1.NoteModifyAckMessage
	require.NoError(t, proto.Unmarshal(fPBAck.PBResp.Data, &rbacDenied))
	require.Equal(t, "op-rbac-pb", rbacDenied.GetClientOpId())
	require.Equal(t, "doc.md", rbacDenied.GetPath())
	require.Empty(t, hRBACPB.Capture.drainFrames(20*time.Millisecond))
	require.False(t, interceptorPB(cRBACPB, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: pbReq}))
	require.Equal(t, NoteModifyAck, hRBACPB.Capture.nextFrame(t, time.Second).Action)
	fPBMod := hRBACPB.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(NoteSyncModify), fPBMod.Action)
	require.False(t, bytes.Contains(fPBMod.Raw, []byte("op-rbac-pb")), "compensating NoteSyncModify must not carry clientOpId")
	require.False(t, bytes.Contains(fPBMod.PBResp.Data, []byte("op-rbac-pb")))
	mockNoteSvcPB.AssertExpectations(t)
}

// TestClientOpID_FileCommitDelayedAck verifies clientOpId survives
// FileCommit -> upload session -> binary chunks -> FileCommitAck.
func TestClientOpID_FileCommitDelayedAck(t *testing.T) {
	testApp, _, h := setupVNextWSFixture(t, 707, false, "p:ws c:* f:file_rw", "v")
	testApp.Config().App.TempPath = t.TempDir()
	fileH := NewFileWSHandler(testApp)
	c := h.ServerConn

	payload := []byte("data")
	pathHash := util.EncodeHash32("commit.bin")
	sum := sha256.Sum256(payload)
	manifest := fmt.Sprintf("%d:%x", len(payload), sum)
	raw, _ := stdjson.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "commit.bin", PathHash: pathHash, Content: manifest,
		ContentHash: util.EncodeHash32(string(payload)), BaseHash: "absent",
		Ctime: 1, Mtime: 2, Context: "ctx-up-commit", ClientOpID: "op-upload-commit",
	})
	fileH.FileCommit(c, &pkgapp.WebSocketMessage{Type: FileReceiveCommit, Data: raw})
	uploadFrame := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileUpload), uploadFrame.Action)
	uploadData := requireJSONDataMap(t, uploadFrame)
	sessionID, ok := uploadData["sessionId"].(string)
	require.True(t, ok)
	require.NotEmpty(t, sessionID)
	require.Equal(t, "op-upload-commit", uploadData["clientOpId"])

	sessRaw := c.Server.GetSession(c.UserID(), sessionID)
	require.NotNil(t, sessRaw)
	sess := sessRaw.(*FileUploadBinaryChunkSession)
	sess.mu.Lock()
	require.Equal(t, "op-upload-commit", sess.ClientOpID)
	sess.mu.Unlock()

	fileH.FileUploadChunkBinary(c, makeBinaryChunkPacket(sessionID, 0, payload))
	fAck := h.Capture.nextFrame(t, 2*time.Second)
	require.Equal(t, string(FileCommitAck), fAck.Action)
	require.True(t, fAck.Res.Status)
	ackData := requireJSONDataMap(t, fAck)
	require.Equal(t, "commit.bin", ackData["path"])
	require.Equal(t, "op-upload-commit", ackData["clientOpId"])
	require.Nil(t, c.Server.GetSession(c.UserID(), sessionID))
}
