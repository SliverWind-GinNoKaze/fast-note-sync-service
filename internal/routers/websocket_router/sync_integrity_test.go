package websocket_router

import (
	"context"
	"errors"
	"testing"
	"time"

	"encoding/json"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestSyncRejectsIncompleteInventoryAndPages(t *testing.T) {
	const uid int64 = 9235
	for _, scenario := range []string{"delete-query-error", "read-error", "changed-after-list"} {
		t.Run(scenario, func(t *testing.T) {
			h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w", "", false, 2)
			n, v := new(mocks.MockNoteService), new(mocks.MockVaultService)
			a := newTestAppWithServices(&app.Services{NoteService: n, VaultService: v})
			n.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(n)
			v.On("GetOrCreate", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
			p := &dto.NoteSyncRequest{Vault: "v", Context: scenario, LastTime: 100}
			var rows []*dto.NoteDTO
			if scenario == "delete-query-error" {
				p.DelNotes = []dto.NoteSyncDelNote{{Path: "example.md"}}
				n.On("ExistsBatch", mock.Anything, uid, "v", mock.Anything).Return(nil, errors.New("db busy")).Once()
			} else {
				rows = []*dto.NoteDTO{{ID: 1, Path: "example.md", PathHash: util.EncodeHash32("example.md"), ContentHash: util.EncodeHash32("old"), UpdatedTimestamp: 200}}
			}
			n.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return(rows, nil)
			defer syncDownloadCacheMap.Delete(syncCacheKey{uid, scenario, "note", connDoneChan(h.ServerConn)})
			NewNoteWSHandler(a).doNoteSync(h.ServerConn, p)
			frame := h.Capture.nextFrame(t, time.Second)
			t.Log(string(frame.Raw))
			if scenario == "delete-query-error" {
				n.AssertExpectations(t)
				n.AssertNotCalled(t, "Delete", mock.Anything, uid, mock.Anything)
				require.Equal(t, NoteReceiveSync, frame.Action)
				require.False(t, frame.Res.Status)
				require.Equal(t, scenario, frame.Res.Context)
				return
			}
			e, found := syncDownloadGet(syncCacheKey{uid, scenario, "note", connDoneChan(h.ServerConn)})
			require.True(t, found)
			e.FillContent = func(context.Context, int64) (string, error) {
				if scenario == "read-error" {
					return "", errors.New("read failed")
				}
				return "new", nil
			}
			sendSyncPage(h.ServerConn, e)
			f := h.Capture.nextFrame(t, time.Second)
			t.Log(string(f.Raw))
			require.Equal(t, NoteReceiveSync, f.Action)
			require.False(t, f.Res.Status)
			require.Equal(t, scenario, f.Res.Context)
			require.Empty(t, e.MessageQueue)
		})
	}
}

func TestUnchangedFileUploadReleasesSlot(t *testing.T) {
	const uid int64 = 9236
	h := newTestWSHarness(t, uid, "p:ws c:* f:file_r,file_w", "", false, 2)
	files, v := new(mocks.MockFileService), new(mocks.MockVaultService)
	files.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(files)
	v.On("GetOrCreate", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
	files.On("UploadCheck", mock.Anything, uid, mock.Anything).Return("", &dto.FileDTO{Path: "same.png", UpdatedTimestamp: 123}, nil)
	a := newTestAppWithServices(&app.Services{FileService: files, VaultService: v})
	data, err := json.Marshal(dto.FileUpdateCheckRequest{Vault: "v", Path: "same.png", PathHash: util.EncodeHash32("same.png"), ContentHash: "123", Size: 1, Ctime: 10, Mtime: 20, Context: "ctx"})
	require.NoError(t, err)
	NewFileWSHandler(a).FileUploadCheck(h.ServerConn, &pkgapp.WebSocketMessage{Type: FileReceiveUploadCheck, Data: data})
	f := h.Capture.nextFrame(t, time.Second)
	require.Equal(t, FileUploadAck, f.Action)
	require.Equal(t, "ctx", f.Res.Context)
	require.Equal(t, "same.png", f.Res.Data.(map[string]any)["path"])
}

func TestConflictResolutionRejectsNewerRemote(t *testing.T) {
	const uid int64 = 9237
	h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w", "manualMerge", false, 2)
	notes, v := new(mocks.MockNoteService), new(mocks.MockVaultService)
	notes.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(notes)
	v.On("GetOrCreate", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
	latest := &dto.NoteDTO{Path: "a.md", Content: "another edit", ContentHash: util.EncodeHash32("another edit")}
	notes.On("UpdateCheckWithNote", mock.Anything, uid, mock.Anything).Return("UpdateContent", (*domain.Note)(nil), latest, nil)
	a := newTestAppWithServices(&app.Services{NoteService: notes, VaultService: v})
	data, err := json.Marshal(dto.NoteModifyOrCreateRequest{Vault: "v", Path: "a.md", PathHash: util.EncodeHash32("a.md"),
		Content: "merge", ContentHash: util.EncodeHash32("merge"), BaseHash: util.EncodeHash32("old"), IsConflictResolved: true, Ctime: 10, Mtime: 20})
	require.NoError(t, err)
	NewNoteWSHandler(a).NoteModify(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveModify, Data: data})
	f := h.Capture.nextFrame(t, time.Second)
	require.Equal(t, NoteSyncNeedPush, f.Action)
	require.Equal(t, 530, f.Res.Code)
	require.Equal(t, latest.Content, f.Res.Data.(map[string]any)["serverContent"])
}
