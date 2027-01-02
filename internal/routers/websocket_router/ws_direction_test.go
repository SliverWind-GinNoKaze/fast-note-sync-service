package websocket_router

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	v1 "github.com/haierkeys/fast-note-sync-service/internal/proto/v1"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

type directionLog struct {
	service.SyncLogService
	events []string
}

func (l *directionLog) Log(_, _ int64, kind domain.SyncLogType, action domain.SyncLogAction, _, _, _, _, _, _ string, _ int64) {
	l.events = append(l.events, string(kind)+":"+string(action))
}

func TestSyncDirectionProtocol(t *testing.T) {
	for _, d := range []string{"", syncPull, syncPush} {
		for _, tc := range []struct {
			action string
			msg    proto.Message
			dst    any
		}{
			{NoteReceiveSync, &v1.NoteSyncRequest{Direction: d}, &dto.NoteSyncRequest{}},
			{FolderReceiveSync, &v1.FolderSyncRequest{Direction: d}, &dto.FolderSyncRequest{}},
			{FileReceiveSync, &v1.FileSyncRequest{Direction: d}, &dto.FileSyncRequest{}},
		} {
			b, err := proto.Marshal(tc.msg)
			require.NoError(t, err)
			ok, err := DeReceiveProtobufToDTO(tc.action, b, tc.dst)
			require.NoError(t, err)
			require.True(t, ok)
			encoded, err := json.Marshal(tc.dst)
			require.NoError(t, err)
			var data map[string]any
			require.NoError(t, json.Unmarshal(encoded, &data))
			if d == "" {
				require.NotContains(t, data, "direction")
			} else {
				require.Equal(t, d, data["direction"])
			}
		}
	}
}

func TestDirectionalRound(t *testing.T) {
	const uid int64 = 703

	t.Run("pull", func(t *testing.T) {
		h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w,file_r,file_w,config_r,config_w", "", false, 3)
		notes, files, folders, settings, vaults := new(mocks.MockNoteService), new(mocks.MockFileService), new(mocks.MockFolderService), new(mocks.MockSettingService), new(mocks.MockVaultService)
		log := new(directionLog)
		a := newTestAppWithServices(&app.Services{
			NoteService:    notes,
			FileService:    files,
			FolderService:  folders,
			SettingService: settings,
			VaultService:   vaults,
			SyncLogService: log,
		})
		for _, m := range []interface {
			On(string, ...interface{}) *mock.Call
		}{notes, files, folders, settings} {
			m.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(m)
		}
		vaults.On("GetByName", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
		hash := util.EncodeHash32
		notes.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.NoteDTO{
			{Path: "remote", PathHash: hash("remote")}, {Path: "gone", PathHash: hash("gone"), Action: "delete"},
		}, nil)
		files.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.FileDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
		folders.On("ListByUpdatedTimestamp", mock.Anything, uid, "v", int64(0)).Return([]*dto.FolderDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
		settings.On("Sync", mock.Anything, uid, mock.Anything).Return([]*dto.SettingDTO{{Path: ".obsidian/app.json", PathHash: hash(".obsidian/app.json"), Content: "{}"}}, nil)
		for _, kind := range []string{"note", "file", "folder", "setting"} {
			t.Cleanup(func() {
				syncDownloadCacheMap.Delete(syncCacheKey{uid, syncPull, kind, connDoneChan(h.ServerConn)})
				syncBatchCacheMap.Delete(syncCacheKey{uid, syncPull, kind, connDoneChan(h.ServerConn)})
			})
		}
		handler := NewNoteWSHandler(a)
		for i := 1; i >= 0; i-- {
			req := dto.NoteSyncRequest{Context: syncPull, Vault: "v", Direction: syncPull, BatchIndex: i, TotalBatches: 2}
			if i == 0 {
				req.Notes = []dto.NoteSyncCheckRequest{{Path: "local"}, {Path: "gone"}}
				req.DelNotes = []dto.NoteSyncDelNote{{Path: "excluded"}}
			}
			b, err := json.Marshal(req)
			require.NoError(t, err)
			handler.NoteSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveSync, Data: b})
			require.Equal(t, string(NoteSyncBatchAck), h.Capture.nextFrame(t, time.Second).Action)
		}
		require.Equal(t, string(NoteSyncEnd), h.Capture.nextFrame(t, time.Second).Action)
		require.Equal(t, []string{"pull:sync_start"}, log.events)

		f := &dto.FileSyncRequest{Vault: "v", Context: syncPull, Direction: syncPull, Files: []dto.FileSyncCheckRequest{{Path: "local"}}, DelFiles: []dto.FileSyncDelFile{{Path: "excluded"}}}
		g := &dto.FolderSyncRequest{Vault: "v", Context: syncPull, Direction: syncPull, Folders: []dto.FolderSyncCheckRequest{{Path: "local"}}, DelFolders: []dto.FolderSyncDelFolder{{Path: "excluded"}}}
		NewFileWSHandler(a).doFileSync(h.ServerConn, f)
		require.Equal(t, string(FileSyncEnd), h.Capture.nextFrame(t, time.Second).Action)
		NewFolderWSHandler(a).doFolderSync(h.ServerConn, g)
		require.Equal(t, string(FolderSyncEnd), h.Capture.nextFrame(t, time.Second).Action)

		// SettingSync accepts direction="pull" cleanly in strict mode.
		settingPullRaw, err := json.Marshal(map[string]any{"vault": "v", "context": syncPull, "direction": syncPull})
		require.NoError(t, err)
		NewSettingWSHandler(a).SettingSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: SettingReceiveSync, Data: settingPullRaw})
		require.Equal(t, string(SettingSyncEnd), h.Capture.nextFrame(t, time.Second).Action)

		for kind, want := range map[string]string{
			"note":    NoteSyncModify,
			"file":    FileSyncUpdate,
			"folder":  FolderSyncModify,
			"setting": SettingSyncModify,
		} {
			e, found := syncDownloadGet(syncCacheKey{uid, syncPull, kind, connDoneChan(h.ServerConn)})
			require.True(t, found, kind)
			require.Len(t, e.MessageQueue, 1)
			require.Equal(t, want, e.MessageQueue[0].Action)
		}
	})

	t.Run("strict read-only rejects non-pull sync and delSettings", func(t *testing.T) {
		h := newTestWSHarness(t, uid, "p:ws c:* f:*", "", false, 3)
		a := newTestAppWithServices(&app.Services{})
		noteH := NewNoteWSHandler(a)
		fileH := NewFileWSHandler(a)
		folderH := NewFolderWSHandler(a)
		settingH := NewSettingWSHandler(a)

		for _, dir := range []string{"", syncPush} {
			nRaw, _ := json.Marshal(dto.NoteSyncRequest{Vault: "v", Context: "c-n", Direction: dir})
			noteH.NoteSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveSync, Data: nRaw})
			f := h.Capture.nextFrame(t, time.Second)
			require.Equal(t, NoteReceiveSync, f.Action)
			require.False(t, f.Res.Status)
			require.Equal(t, "STRICT_SYNC_READ_ONLY", f.Res.Details)

			fRaw, _ := json.Marshal(dto.FileSyncRequest{Vault: "v", Context: "c-f", Direction: dir})
			fileH.FileSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: FileReceiveSync, Data: fRaw})
			f = h.Capture.nextFrame(t, time.Second)
			require.Equal(t, FileReceiveSync, f.Action)
			require.False(t, f.Res.Status)
			require.Equal(t, "STRICT_SYNC_READ_ONLY", f.Res.Details)

			dRaw, _ := json.Marshal(dto.FolderSyncRequest{Vault: "v", Context: "c-d", Direction: dir})
			folderH.FolderSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: FolderReceiveSync, Data: dRaw})
			f = h.Capture.nextFrame(t, time.Second)
			require.Equal(t, FolderReceiveSync, f.Action)
			require.False(t, f.Res.Status)
			require.Equal(t, "STRICT_SYNC_READ_ONLY", f.Res.Details)
		}

		// SettingSync rejects delSettings and direction="push" with STRICT_SYNC_READ_ONLY.
		sDelRaw, _ := json.Marshal(dto.SettingSyncRequest{
			Vault: "v", Context: "c-sdel",
			DelSettings: []dto.SettingSyncDelSetting{{Path: ".obsidian/a.json", PathHash: util.EncodeHash32(".obsidian/a.json")}},
		})
		settingH.SettingSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: SettingReceiveSync, Data: sDelRaw})
		f := h.Capture.nextFrame(t, time.Second)
		require.Equal(t, SettingReceiveSync, f.Action)
		require.False(t, f.Res.Status)
		require.Equal(t, "STRICT_SYNC_READ_ONLY", f.Res.Details)

		sPushRaw, _ := json.Marshal(map[string]any{"vault": "v", "context": "c-spush", "direction": syncPush})
		settingH.SettingSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: SettingReceiveSync, Data: sPushRaw})
		f = h.Capture.nextFrame(t, time.Second)
		require.Equal(t, SettingReceiveSync, f.Action)
		require.False(t, f.Res.Status)
		require.Equal(t, "STRICT_SYNC_READ_ONLY", f.Res.Details)
	})
}

func TestMirrorSourceWins(t *testing.T) {
	const uid int64 = 712
	ctx := "mirror-v1-pull:test"
	h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w,file_r,file_w", "", false, 3)
	notes, files, folders, vaults := new(mocks.MockNoteService), new(mocks.MockFileService), new(mocks.MockFolderService), new(mocks.MockVaultService)
	log := new(directionLog)
	a := newTestAppWithServices(&app.Services{NoteService: notes, FileService: files, FolderService: folders, VaultService: vaults, SyncLogService: log})
	for _, m := range []interface {
		On(string, ...interface{}) *mock.Call
	}{notes, files, folders} {
		m.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(m)
	}
	vaults.On("GetByName", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
	hash := util.EncodeHash32
	notes.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.NoteDTO{
		{Path: "remote", PathHash: hash("remote"), ContentHash: "server", Mtime: 20},
		{Path: "gone", PathHash: hash("gone"), Action: "delete"},
	}, nil)
	files.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.FileDTO{{Path: "remote", PathHash: hash("remote"), ContentHash: "server", Mtime: 20}}, nil)
	folders.On("ListByUpdatedTimestamp", mock.Anything, uid, "v", int64(0)).Return([]*dto.FolderDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
	for _, kind := range []string{"note", "file", "folder"} {
		t.Cleanup(func() {
			syncDownloadCacheMap.Delete(syncCacheKey{uid, ctx, kind, connDoneChan(h.ServerConn)})
			syncBatchCacheMap.Delete(syncCacheKey{uid, ctx, kind, connDoneChan(h.ServerConn)})
		})
	}
	handler := NewNoteWSHandler(a)
	for i := 1; i >= 0; i-- {
		req := dto.NoteSyncRequest{Context: ctx, Vault: "v", Direction: syncPull, BatchIndex: i, TotalBatches: 2}
		if i == 0 {
			req.Notes = []dto.NoteSyncCheckRequest{{Path: "remote", ContentHash: "client", Mtime: 30}, {Path: "gone"}}
			req.DelNotes = []dto.NoteSyncDelNote{{Path: "excluded"}}
		}
		b, err := json.Marshal(req)
		require.NoError(t, err)
		handler.NoteSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveSync, Data: b})
		require.Equal(t, string(NoteSyncBatchAck), h.Capture.nextFrame(t, time.Second).Action)
	}
	require.Equal(t, string(NoteSyncEnd), h.Capture.nextFrame(t, time.Second).Action)
	require.Equal(t, []string{"pull:sync_start"}, log.events)

	f := &dto.FileSyncRequest{
		Vault: "v", Context: ctx, Direction: syncPull,
		Files:    []dto.FileSyncCheckRequest{{Path: "remote", ContentHash: "client", Mtime: 30}},
		DelFiles: []dto.FileSyncDelFile{{Path: "excluded"}},
	}
	g := &dto.FolderSyncRequest{
		Vault: "v", Context: ctx, Direction: syncPull,
		Folders:    []dto.FolderSyncCheckRequest{{Path: "local"}},
		DelFolders: []dto.FolderSyncDelFolder{{Path: "excluded"}},
	}
	NewFileWSHandler(a).doFileSync(h.ServerConn, f)
	NewFolderWSHandler(a).doFolderSync(h.ServerConn, g)
	for kind, want := range map[string]string{"note": NoteSyncModify, "file": FileSyncUpdate, "folder": FolderSyncModify} {
		e, found := syncDownloadGet(syncCacheKey{uid, ctx, kind, connDoneChan(h.ServerConn)})
		require.True(t, found, kind)
		require.Len(t, e.MessageQueue, 1)
		require.Equal(t, want, e.MessageQueue[0].Action)
	}
}

func TestDirectionRejectsInvalidOrMixedBatches(t *testing.T) {
	h := newTestWSHarness(t, 704, "p:ws c:* f:note_r", "", false, 3)
	defer syncBatchCacheMap.Delete(syncCacheKey{704, "round", "note", connDoneChan(h.ServerConn)})
	for _, d := range []string{"bad", syncPush, syncPull, ""} {
		_, _, ok := beginSyncBatch(h.ServerConn, "round", "note", syncBatchScope{vault: "v", direction: d}, 0, 2)
		require.Equal(t, d == syncPull, ok)
	}
}
