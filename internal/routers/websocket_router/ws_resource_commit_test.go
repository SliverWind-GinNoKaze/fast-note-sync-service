package websocket_router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/dao"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	v1 "github.com/haierkeys/fast-note-sync-service/internal/proto/v1"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestResourceCommit(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	require.NoError(t, os.MkdirAll("storage/database", 0755))
	cfg := &config.DatabaseConfig{Type: "sqlite", Path: "storage/database/test.db", EnableWriteQueue: util.Ptr(false)}
	mainDB, err := gorm.Open(sqlite.Open(cfg.Path), &gorm.Config{})
	require.NoError(t, err)
	d := dao.New(mainDB, ctx, dao.WithConfig(cfg), dao.WithUserDatabaseConfig(cfg), dao.WithLogger(zap.NewNop()), dao.WithBleveManager(dao.NewBleveManager(util.Ptr(false), nil, zap.NewNop())))
	t.Cleanup(func() { _ = d.CloseAll() })
	v := new(mocks.MockVaultService)
	v.On("MustGetID", mock.Anything, int64(1), "v").Return(int64(9), nil)
	settings, folders, files := dao.NewSettingRepository(d), dao.NewFolderRepository(d), dao.NewFileRepository(d)
	a := newTestAppWithServices(&app.Services{
		NoteService:    service.NewNoteService(nil, dao.NewNoteRepository(d), nil, nil, nil, nil, v, nil, nil, nil, nil, nil),
		SettingService: service.NewSettingService(settings, v, nil, nil),
		FolderService:  service.NewFolderService(folders, nil, nil, v, nil, nil, nil, nil),
		FileService:    service.NewFileService(nil, files, nil, v, nil, nil, nil, nil, nil),
	})
	require.NoError(t, mainDB.AutoMigrate(&model.User{}))
	require.NoError(t, mainDB.Create(&model.User{UID: 1}).Error)
	vdb := d.ResolveDB("user_vault_1")
	require.NoError(t, vdb.AutoMigrate(&model.Vault{}))
	require.NoError(t, vdb.Create(&model.Vault{ID: 9, Vault: "v"}).Error)
	t.Setenv("FNS_SYNC_JOURNAL_DIR", t.TempDir())
	h := newTestWSHarness(t, 1, "p:ws c:* f:file_rw", "v", false, 3)
	h.WSS.SetSyncOutbox(d)
	c := h.ServerConn
	send := func(action string, p dto.NoteModifyOrCreateRequest) capturedWSFrame {
		raw, err := json.Marshal(p)
		require.NoError(t, err)
		msg := &pkgapp.WebSocketMessage{Type: action, Data: raw}
		switch action {
		case NoteReceiveCommit:
			NewNoteWSHandler(a).NoteCommit(c, msg)
		case SettingReceiveCommit:
			NewSettingWSHandler(a).SettingCommit(c, msg)
		case FolderReceiveCommit:
			NewFolderWSHandler(a).FolderCommit(c, msg)
		case FileReceiveCommit:
			NewFileWSHandler(a).FileCommit(c, msg)
		}
		return h.Capture.nextFrame(t, time.Second)
	}
	p := dto.NoteModifyOrCreateRequest{Vault: "v", Path: ".obsidian/app.json", ClientOpID: "s1", Ctime: 1700000000000, Mtime: 1700000000000, BaseHash: "absent", Content: "{}"}
	p.ContentHash = util.EncodeHash32(p.Content)
	saved := send(SettingReceiveCommit, p)
	require.Equal(t, SettingCommitAck, saved.Action)
	require.True(t, saved.Res.Status)
	require.Equal(t, saved.Res.Data, send(SettingReceiveCommit, p).Res.Data)
	last := int64(requireJSONDataMap(t, saved)["lastTime"].(float64))
	p.BaseHash, err = domain.ReadNoteRevision(last, p.Mtime, strings.NewReader(p.Content))
	require.NoError(t, err)
	p.Content = "[]"
	p.ContentHash = util.EncodeHash32(p.Content)
	require.Equal(t, "OP_ID_REUSED", send(SettingReceiveCommit, p).Res.Details)
	p.ClientOpID = "s2"
	require.True(t, send(SettingReceiveCommit, p).Res.Status)
	p.ClientOpID = "s3"
	require.Equal(t, "REVISION_CHANGED", send(SettingReceiveCommit, p).Res.Details)
	stored, err := settings.GetByPathHash(ctx, util.EncodeHash32(p.Path), 9, 1)
	require.NoError(t, err)
	require.Equal(t, p.Content, stored.Content)

	p.Content, p.ContentHash, p.BaseHash = "", "", "absent"
	p.ClientOpID = "d1"
	p.Path = "docs/a"
	require.Equal(t, "REVISION_CHANGED", send(FolderReceiveCommit, p).Res.Details)
	p.ClientOpID = "d2"
	p.Path = "docs"
	saved = send(FolderReceiveCommit, p)
	require.True(t, saved.Res.Status)
	require.Equal(t, saved.Res.Data, send(FolderReceiveCommit, p).Res.Data)
	p.ClientOpID = "d3"
	p.Path = "docs/a"
	require.True(t, send(FolderReceiveCommit, p).Res.Status)
	sub, err := folders.GetByPathHash(ctx, util.EncodeHash32(p.Path), 9, 1)
	require.NoError(t, err)
	require.Positive(t, sub.FID)

	p.Path = "a.bin"
	p.ClientOpID = "f1"
	chunk := getChunkSizeFromConfig(a.Config())
	body := bytes.Repeat([]byte("x"), int(chunk+11))
	p.Content = fmt.Sprintf("%d:%x", len(body), sha256.Sum256(body))
	p.ContentHash = util.EncodeHash32Bytes(body)
	upload := func(b []byte) capturedWSFrame {
		start := send(FileReceiveCommit, p)
		require.Equal(t, FileUpload, start.Action)
		startData := requireJSONDataMap(t, start)
		id := startData["sessionId"].(string)
		require.Equal(t, p.ClientOpID, startData["clientOpId"])
		other := p
		other.ClientOpID = "competitor"
		require.Equal(t, "UPLOAD_IN_PROGRESS", send(FileReceiveCommit, other).Res.Details)
		retry := p
		retry.Context = "reconnected"
		retryFrame := send(FileReceiveCommit, retry)
		require.Equal(t, FileUpload, retryFrame.Action)
		retryData := requireJSONDataMap(t, retryFrame)
		require.Equal(t, id, retryData["sessionId"])
		require.Equal(t, p.ClientOpID, retryData["clientOpId"])
		wh := NewFileWSHandler(a)
		wh.FileUploadChunkBinary(c, makeBinaryChunkPacket(id, 1, b[chunk:]))
		wh.FileUploadChunkBinary(c, makeBinaryChunkPacket(id, 0, b[:chunk]))
		return h.Capture.nextFrame(t, time.Second)
	}
	bad := bytes.Clone(body)
	bad[0]++
	require.Equal(t, "ATTACHMENT_DIGEST_MISMATCH", upload(bad).Res.Details)
	saved = upload(body)
	require.Equal(t, FileCommitAck, saved.Action)
	require.True(t, saved.Res.Status)
	require.Equal(t, saved.Res.Data, send(FileReceiveCommit, p).Res.Data)
	file, err := files.GetByPathHash(ctx, util.EncodeHash32(p.Path), 9, 1)
	require.NoError(t, err)
	actual, err := os.ReadFile(file.SavePath)
	require.NoError(t, err)
	require.Equal(t, body, actual)
	structure := func(action, id, path, old, base string, ok bool) int64 {
		req := dto.StructureCommitRequest{Vault: "v", Path: path, OldPath: old, BaseHash: base, Context: "round4", ClientOpID: id}
		raw, e := json.Marshal(req)
		require.NoError(t, e)
		msg := &pkgapp.WebSocketMessage{Type: action, Data: raw}
		if strings.HasPrefix(action, "Note") {
			NewNoteWSHandler(a).NoteStructureCommit(c, msg)
		} else {
			NewWSHandler(a).ResourceStructureCommit(c, msg)
		}
		f := h.Capture.nextFrame(t, time.Second)
		require.Equal(t, resolveAckAction(action), f.Action)
		require.Equal(t, ok, f.Res.Status, "%+v", f.Res)
		data := requireJSONDataMap(t, f)
		require.Equal(t, id, data["clientOpId"])
		if !ok {
			return 0
		}
		return int64(data["lastTime"].(float64))
	}
	revision := func(last int64, content string) string {
		base, e := domain.ReadNoteRevision(last, p.Mtime, strings.NewReader(content))
		require.NoError(t, e)
		return base
	}
	base := revision(file.UpdatedTimestamp, string(body))
	moved := structure(FileReceiveCommitRename, "move1", "b.bin", "a.bin", base, true)
	require.Equal(t, moved, structure(FileReceiveCommitRename, "move1", "b.bin", "a.bin", base, true))
	b, err := files.GetByPathHash(ctx, util.EncodeHash32("b.bin"), 9, 1)
	require.NoError(t, err)
	actual, err = os.ReadFile(b.SavePath)
	require.NoError(t, err)
	require.Equal(t, body, actual)
	structure(FileReceiveCommitDelete, "drop1", "b.bin", "", base, false)
	structure(FileReceiveCommitDelete, "drop2", "b.bin", "", revision(moved, string(body)), true)
	structure(SettingReceiveCommitDelete, "drop3", stored.Path, "", revision(stored.UpdatedTimestamp, stored.Content), true)
	parent, err := folders.GetByPathHash(ctx, util.EncodeHash32("docs"), 9, 1)
	require.NoError(t, err)
	structure(FolderReceiveCommitDelete, "drop4", "docs", "", revision(parent.UpdatedTimestamp, ""), false)
	moved = structure(FolderReceiveCommitRename, "move2", "docs/b", "docs/a", revision(sub.UpdatedTimestamp, ""), true)
	structure(FolderReceiveCommitDelete, "drop5", "docs/b", "", revision(moved, ""), true)
	p.Path, p.Content, p.ContentHash, p.ClientOpID = "a.md", "note", util.EncodeHash32("note"), "n1"
	saved = send(NoteReceiveCommit, p)
	require.True(t, saved.Res.Status)
	base = revision(int64(requireJSONDataMap(t, saved)["lastTime"].(float64)), p.Content)
	moved = structure(NoteReceiveCommitRename, "move3", "b.md", "a.md", base, true)
	structure(NoteReceiveCommitDelete, "drop6", "b.md", "", revision(moved, p.Content), true)
	require.Equal(t, moved, structure(NoteReceiveCommitRename, "move3", "b.md", "a.md", base, true))
	for _, k := range []string{"user_1", "user_setting_1", "user_file_1", "user_folder_1"} {
		var pending int64
		require.NoError(t, d.ResolveDB(k).Model(&model.SyncOutbox{}).Count(&pending).Error)
		require.Zero(t, pending, k)
	}
}

func TestStrictWireContracts(t *testing.T) {
	for _, action := range []string{NoteReceiveCommitDelete, NoteReceiveCommitRename, FolderReceiveCommitDelete, FolderReceiveCommitRename, FileReceiveCommitDelete, FileReceiveCommitRename, SettingReceiveCommitDelete} {
		raw, err := proto.Marshal(&v1.StructureCommitRequest{Vault: "v", Path: "p", OldPath: "o", ClientOpId: "op", BaseHash: "b", Context: "c"})
		require.NoError(t, err)
		v, path, _, old, _, ctx, err := ExtractMsgMeta(true, action, raw)
		require.NoError(t, err)
		require.Equal(t, []string{"v", "p", "o", "c", "op"}, []string{v, path, old, ctx, ExtractClientOpID(true, action, raw)})
		var dest dto.StructureCommitRequest
		ok, err := DeReceiveProtobufToDTO(action, raw, &dest)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "b", dest.BaseHash)
		require.True(t, isVaultScopedAction(action))
		require.True(t, isCommitAction(action))
		require.True(t, strings.HasSuffix(resolveRBACFunction(action), "_w"))
		require.Equal(t, action+"Ack", resolveAckAction(action))
	}
}

func TestStrictUploadSessionRace(t *testing.T) {
	t.Chdir(t.TempDir())
	a := newTestAppWithServices(&app.Services{})
	h := newTestWSHarness(t, 19, "p:ws c:* f:file_w", "v", false, 3)
	wh := NewFileWSHandler(a)
	type result struct {
		session *FileUploadBinaryChunkSession
		err     error
	}
	results := make(chan result, 12)
	start := make(chan struct{})
	for i := 0; i < cap(results); i++ {
		go func() {
			<-start
			p := &dto.NoteModifyOrCreateRequest{Vault: "v", Path: "a.bin", ClientOpID: "same"}
			s, err := wh.handleFileUploadSessionCreate(h.ServerConn, "v", "a.bin", "hash", "42", 4, 1, 2, "ctx", "same", p)
			results <- result{s, err}
		}()
	}
	close(start)
	var session *FileUploadBinaryChunkSession
	for i := 0; i < cap(results); i++ {
		r := <-results
		require.NoError(t, r.err)
		if session != nil {
			require.Same(t, session, r.session)
		}
		session = r.session
	}
	session.abortCompletion(h.ServerConn)
}

func TestStrictLegacyGate(t *testing.T) {
	a := newTestAppWithServices(&app.Services{})
	noteH := NewNoteWSHandler(a)
	fileH := NewFileWSHandler(a)
	settingH := NewSettingWSHandler(a)
	folderH := NewFolderWSHandler(a)

	type legacyCase struct {
		action       string
		wantAck      string
		wantDetail   string
		hasPath      bool
		hasOpID      bool
		pbPayload    func() []byte
		invokeDirect func(c *pkgapp.WebsocketClient, msg *pkgapp.WebSocketMessage)
	}
	mustPB := func(m proto.Message) []byte {
		b, err := proto.Marshal(m)
		require.NoError(t, err)
		return b
	}
	cases := []legacyCase{
		{
			action: NoteReceiveCheck, wantAck: NoteReceiveCheck, wantDetail: "COMMIT_REQUIRED",
			pbPayload:    func() []byte { return mustPB(&v1.NoteUpdateCheckRequest{Vault: "v", Path: "doc", Mtime: 999}) },
			invokeDirect: noteH.NoteModifyCheck,
		},
		{
			action: SettingReceiveCheck, wantAck: SettingReceiveCheck, wantDetail: "COMMIT_REQUIRED",
			pbPayload:    func() []byte { return mustPB(&v1.SettingUpdateCheckRequest{Vault: "v", Path: "doc", Mtime: 999}) },
			invokeDirect: settingH.SettingModifyCheck,
		},
		{
			action: NoteReceiveModify, wantAck: string(NoteModifyAck), wantDetail: "NOTE_COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.NoteModifyOrCreateRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: noteH.NoteModify,
		},
		{
			action: NoteReceiveDelete, wantAck: string(NoteDeleteAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.NoteDeleteRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: noteH.NoteDelete,
		},
		{
			action: NoteReceiveRename, wantAck: string(NoteRenameAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.NoteRenameRequest{Vault: "v", Path: "doc", OldPath: "old", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: noteH.NoteRename,
		},
		{
			action: FileReceiveUploadCheck, wantAck: string(FileUploadAck), wantDetail: "FILE_COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.FileUploadCheckRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: fileH.FileUploadCheck,
		},
		{
			action: FileReceiveDelete, wantAck: string(FileDeleteAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.FileDeleteRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: fileH.FileDelete,
		},
		{
			action: FileReceiveRename, wantAck: string(FileRenameAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.FileRenameRequest{Vault: "v", Path: "doc", OldPath: "old", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: fileH.FileRename,
		},
		{
			action: SettingReceiveModify, wantAck: string(SettingModifyAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.SettingModifyOrCreateRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: settingH.SettingModify,
		},
		{
			action: SettingReceiveDelete, wantAck: string(SettingDeleteAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.SettingDeleteRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: settingH.SettingDelete,
		},
		{
			action: SettingReceiveClear, wantAck: SettingReceiveClear, wantDetail: "COMMIT_REQUIRED",
			hasPath: false, hasOpID: false,
			pbPayload:    func() []byte { return mustPB(&v1.SettingClearRequest{Vault: "v"}) },
			invokeDirect: settingH.SettingClear,
		},
		{
			action: FolderReceiveModify, wantAck: string(FolderModifyAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.FolderCreateRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: folderH.FolderModify,
		},
		{
			action: FolderReceiveDelete, wantAck: string(FolderDeleteAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.FolderDeleteRequest{Vault: "v", Path: "doc", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: folderH.FolderDelete,
		},
		{
			action: FolderReceiveRename, wantAck: string(FolderRenameAck), wantDetail: "COMMIT_REQUIRED",
			hasPath: true, hasOpID: true,
			pbPayload: func() []byte {
				return mustPB(&v1.FolderRenameRequest{Vault: "v", Path: "doc", OldPath: "old", Context: "ctx-l", ClientOpId: "gate"})
			},
			invokeDirect: folderH.FolderRename,
		},
	}

	interceptor := NewMessageInterceptor(a)
	for _, pb := range []bool{false, true} {
		mode := "json"
		if pb {
			mode = "protobuf"
		}
		t.Run(mode, func(t *testing.T) {
			h := newTestWSHarness(t, 20, "p:ws c:* f:*", "v", pb, 3)
			jsonRaw := []byte(`{"vault":"v","path":"doc","context":"ctx-l","clientOpId":"gate"}`)
			assertRejected := func(tc legacyCase, frame capturedWSFrame, wantDetail string) {
				require.Equal(t, tc.wantAck, frame.Action, tc.action)
				if pb {
					require.NotNil(t, frame.PBResp)
					require.False(t, frame.PBResp.Status)
					require.Equal(t, wantDetail, frame.PBResp.Details)
					require.Equal(t, "v", frame.PBResp.Vault)
					if tc.hasPath {
						require.Equal(t, "ctx-l", frame.PBResp.Context)
					}
				} else {
					require.NotNil(t, frame.Res)
					require.False(t, frame.Res.Status)
					require.Equal(t, wantDetail, frame.Res.Details)
					require.Equal(t, "v", frame.Res.Vault)
					require.Equal(t, "ctx-l", frame.Res.Context)
					m := requireJSONDataMap(t, frame)
					require.Equal(t, "doc", m["path"])
					require.Equal(t, "gate", m["clientOpId"])
				}
			}
			for _, tc := range cases {
				payload := jsonRaw
				if pb {
					payload = tc.pbPayload()
				}
				msg := &pkgapp.WebSocketMessage{Type: tc.action, Data: payload}

				// 1. Full interceptor rejects with COMMIT_REQUIRED on exact ACK action.
				require.False(t, interceptor(h.ServerConn, msg), tc.action)
				assertRejected(tc, h.Capture.nextFrame(t, time.Second), "COMMIT_REQUIRED")

				// 2. Direct legacy handler stub also deterministically rejects with expected detail.
				tc.invokeDirect(h.ServerConn, msg)
				assertRejected(tc, h.Capture.nextFrame(t, time.Second), tc.wantDetail)
			}
		})
	}
}
