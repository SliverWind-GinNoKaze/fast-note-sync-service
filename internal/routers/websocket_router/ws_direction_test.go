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
	for _, direction := range []string{syncPull, syncPush} {
		t.Run(direction, func(t *testing.T) {
			h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w,file_r,file_w", "", false, 2)
			notes, files, folders, vaults := new(mocks.MockNoteService), new(mocks.MockFileService), new(mocks.MockFolderService), new(mocks.MockVaultService)
			log := new(directionLog)
			a := newTestAppWithServices(&app.Services{NoteService: notes, FileService: files, FolderService: folders, VaultService: vaults, SyncLogService: log})
			for _, m := range []interface {
				On(string, ...interface{}) *mock.Call
			}{notes, files, folders} {
				m.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(m)
			}
			if direction == syncPull {
				vaults.On("GetByName", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
			} else {
				vaults.On("GetOrCreate", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
			}
			hash := util.EncodeHash32
			notes.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.NoteDTO{
				{Path: "remote", PathHash: hash("remote")}, {Path: "gone", PathHash: hash("gone"), Action: "delete"},
			}, nil)
			files.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.FileDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
			folders.On("ListByUpdatedTimestamp", mock.Anything, uid, "v", int64(0)).Return([]*dto.FolderDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
			for _, kind := range []string{"note", "file", "folder"} {
				t.Cleanup(func() {
					syncDownloadCacheMap.Delete(syncCacheKey{uid, direction, kind, connDoneChan(h.ServerConn)})
					syncBatchCacheMap.Delete(syncCacheKey{uid, direction, kind, connDoneChan(h.ServerConn)})
				})
			}
			handler := NewNoteWSHandler(a)
			for i := 1; i >= 0; i-- {
				req := dto.NoteSyncRequest{Context: direction, Vault: "v", Direction: direction, BatchIndex: i, TotalBatches: 2}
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
			require.Equal(t, []string{direction + ":sync_start"}, log.events)
			f := &dto.FileSyncRequest{Vault: "v", Context: direction, Direction: direction, DelFiles: []dto.FileSyncDelFile{{Path: "excluded"}}}
			g := &dto.FolderSyncRequest{Vault: "v", Context: direction, Direction: direction, DelFolders: []dto.FolderSyncDelFolder{{Path: "excluded"}}}
			if direction == syncPull {
				f.Files = []dto.FileSyncCheckRequest{{Path: "local"}}
				g.Folders = []dto.FolderSyncCheckRequest{{Path: "local"}}
			}
			NewFileWSHandler(a).doFileSync(h.ServerConn, f)
			NewFolderWSHandler(a).doFolderSync(h.ServerConn, g)
			for kind, want := range map[string]string{"note": NoteSyncModify, "file": FileSyncUpdate, "folder": FolderSyncModify} {
				e, found := syncDownloadGet(syncCacheKey{uid, direction, kind, connDoneChan(h.ServerConn)})
				if direction == syncPush {
					if kind != "note" {
						require.False(t, found)
						continue
					}
					want = NoteSyncNeedPush
				}
				require.True(t, found, kind)
				require.Len(t, e.MessageQueue, 1)
				require.Equal(t, want, e.MessageQueue[0].Action)
			}
		})
	}
}

func TestMirrorSourceWins(t *testing.T) {
	const uid int64 = 712
	for _, direction := range []string{syncPull, syncPush} {
		t.Run(direction, func(t *testing.T) {
			ctx := "mirror-v1-" + direction + ":test"
			h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w,file_r,file_w", "", false, 2)
			notes, files, folders, vaults := new(mocks.MockNoteService), new(mocks.MockFileService), new(mocks.MockFolderService), new(mocks.MockVaultService)
			log := new(directionLog)
			a := newTestAppWithServices(&app.Services{NoteService: notes, FileService: files, FolderService: folders, VaultService: vaults, SyncLogService: log})
			for _, m := range []interface {
				On(string, ...interface{}) *mock.Call
			}{notes, files, folders} {
				m.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(m)
			}
			if direction == syncPull {
				vaults.On("GetByName", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
			} else {
				vaults.On("GetOrCreate", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
			}
			hash := util.EncodeHash32
			notes.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.NoteDTO{
				{Path: "remote", PathHash: hash("remote"), ContentHash: "server", Mtime: 20}, {Path: "gone", PathHash: hash("gone"), Action: "delete"},
			}, nil)
			files.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return([]*dto.FileDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
			folders.On("ListByUpdatedTimestamp", mock.Anything, uid, "v", int64(0)).Return([]*dto.FolderDTO{{Path: "remote", PathHash: hash("remote")}}, nil)
			for _, kind := range []string{"note", "file", "folder"} {
				t.Cleanup(func() {
					syncDownloadCacheMap.Delete(syncCacheKey{uid, ctx, kind, connDoneChan(h.ServerConn)})
					syncBatchCacheMap.Delete(syncCacheKey{uid, ctx, kind, connDoneChan(h.ServerConn)})
				})
			}
			handler := NewNoteWSHandler(a)
			for i := 1; i >= 0; i-- {
				req := dto.NoteSyncRequest{Context: ctx, Vault: "v", Direction: direction, BatchIndex: i, TotalBatches: 2}
				if i == 0 {
					req.Notes = []dto.NoteSyncCheckRequest{{Path: "remote", ContentHash: "client", Mtime: 10}, {Path: "gone"}}
					if direction == syncPull {
						req.Notes[0].Mtime = 30
					}
					req.DelNotes = []dto.NoteSyncDelNote{{Path: "excluded"}}
				}
				b, err := json.Marshal(req)
				require.NoError(t, err)
				handler.NoteSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveSync, Data: b})
				require.Equal(t, string(NoteSyncBatchAck), h.Capture.nextFrame(t, time.Second).Action)
			}
			require.Equal(t, string(NoteSyncEnd), h.Capture.nextFrame(t, time.Second).Action)
			require.Equal(t, []string{direction + ":sync_start"}, log.events)
			f := &dto.FileSyncRequest{Vault: "v", Context: ctx, Direction: direction, DelFiles: []dto.FileSyncDelFile{{Path: "excluded"}}}
			g := &dto.FolderSyncRequest{Vault: "v", Context: ctx, Direction: direction, DelFolders: []dto.FolderSyncDelFolder{{Path: "excluded"}}}
			if direction == syncPull {
				f.Files = []dto.FileSyncCheckRequest{{Path: "local"}}
				g.Folders = []dto.FolderSyncCheckRequest{{Path: "local"}}
			}
			NewFileWSHandler(a).doFileSync(h.ServerConn, f)
			NewFolderWSHandler(a).doFolderSync(h.ServerConn, g)
			for kind, want := range map[string]string{"note": NoteSyncModify, "file": FileSyncUpdate, "folder": FolderSyncModify} {
				e, found := syncDownloadGet(syncCacheKey{uid, ctx, kind, connDoneChan(h.ServerConn)})
				if direction == syncPush {
					if kind != "note" {
						require.False(t, found)
						continue
					}
					want = NoteSyncNeedPush
				}
				require.True(t, found, kind)
				if direction == syncPush {
					require.Len(t, e.MessageQueue, 2)
				} else {
					require.Len(t, e.MessageQueue, 1)
				}
				require.Equal(t, want, e.MessageQueue[0].Action)
			}
		})
	}
}

func TestDirectionRejectsInvalidOrMixedBatches(t *testing.T) {
	h := newTestWSHarness(t, 704, "p:ws c:* f:note_r", "", false, 2)
	defer syncBatchCacheMap.Delete(syncCacheKey{704, "round", "note", connDoneChan(h.ServerConn)})
	for _, d := range []string{"bad", syncPush, syncPull, ""} {
		_, _, ok := beginSyncBatch(h.ServerConn, "round", "note", syncBatchScope{vault: "v", direction: d}, 0, 2)
		require.Equal(t, d == syncPull, ok)
	}
}
