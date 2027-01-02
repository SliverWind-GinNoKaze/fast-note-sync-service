package websocket_router

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type fileCommitMock struct {
	service.FileService
	commitFn func(ctx context.Context, uid int64, p *dto.NoteModifyOrCreateRequest, temp string) (domain.CommittedResource, error)
}

func (m *fileCommitMock) WithClient(string, string, string) service.FileService { return m }
func (m *fileCommitMock) CommitResource(ctx context.Context, uid int64, p *dto.NoteModifyOrCreateRequest, temp string) (domain.CommittedResource, error) {
	return m.commitFn(ctx, uid, p, temp)
}

type noteCommitMock struct {
	service.NoteService
	commitFn func(ctx context.Context, uid int64, p *dto.NoteModifyOrCreateRequest) (*dto.NoteDTO, bool, error)
}

func (m *noteCommitMock) WithClient(string, string, string) service.NoteService { return m }
func (m *noteCommitMock) CommitNote(ctx context.Context, uid int64, p *dto.NoteModifyOrCreateRequest) (*dto.NoteDTO, bool, error) {
	return m.commitFn(ctx, uid, p)
}

func TestSyncRejectsIncompleteInventoryAndPages(t *testing.T) {
	const uid int64 = 9235
	for _, scenario := range []string{"non-pull-rejected", "pull-ignores-del-notes", "read-error", "changed-after-list"} {
		t.Run(scenario, func(t *testing.T) {
			h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w", "", false, 3)
			n, v := new(mocks.MockNoteService), new(mocks.MockVaultService)
			a := newTestAppWithServices(&app.Services{NoteService: n, VaultService: v})
			if scenario == "non-pull-rejected" {
				raw, err := json.Marshal(dto.NoteSyncRequest{Vault: "v", Context: scenario, LastTime: 100})
				require.NoError(t, err)
				NewNoteWSHandler(a).NoteSync(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveSync, Data: raw})
				frame := h.Capture.nextFrame(t, time.Second)
				require.Equal(t, NoteReceiveSync, frame.Action)
				require.False(t, frame.Res.Status)
				require.Equal(t, "STRICT_SYNC_READ_ONLY", frame.Res.Details)
				require.Equal(t, scenario, frame.Res.Context)
				n.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
				n.AssertNotCalled(t, "ExistsBatch", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
				return
			}
			n.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(n)
			v.On("GetByName", mock.Anything, uid, "v").Return(&domain.Vault{ID: 1}, nil)
			p := &dto.NoteSyncRequest{Vault: "v", Context: scenario, LastTime: 100, Direction: syncPull}
			var rows []*dto.NoteDTO
			if scenario == "pull-ignores-del-notes" {
				p.DelNotes = []dto.NoteSyncDelNote{{Path: "example.md"}}
				rows = []*dto.NoteDTO{{ID: 1, Path: "example.md", PathHash: util.EncodeHash32("example.md"), ContentHash: util.EncodeHash32("old"), UpdatedTimestamp: 200}}
			} else {
				rows = []*dto.NoteDTO{{ID: 1, Path: "example.md", PathHash: util.EncodeHash32("example.md"), ContentHash: util.EncodeHash32("old"), UpdatedTimestamp: 200}}
			}
			n.On("ListByLastTime", mock.Anything, uid, mock.Anything).Return(rows, nil)
			defer syncDownloadCacheMap.Delete(syncCacheKey{uid, scenario, "note", connDoneChan(h.ServerConn)})
			NewNoteWSHandler(a).doNoteSync(h.ServerConn, p)
			frame := h.Capture.nextFrame(t, time.Second)
			if scenario == "pull-ignores-del-notes" {
				require.Equal(t, NoteSyncEnd, frame.Action)
				require.True(t, frame.Res.Status)
				require.Equal(t, float64(0), frame.Res.Data.(map[string]any)["needModifyCount"])
				n.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything, mock.Anything)
				n.AssertNotCalled(t, "ExistsBatch", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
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
			require.Equal(t, NoteReceiveSync, f.Action)
			require.False(t, f.Res.Status)
			require.Equal(t, scenario, f.Res.Context)
			require.Empty(t, e.MessageQueue)
		})
	}
}

func TestUnchangedFileUploadReleasesSlot(t *testing.T) {
	const uid int64 = 9236
	h := newTestWSHarness(t, uid, "p:ws c:* f:file_r,file_w", "", false, 3)
	files := &fileCommitMock{
		commitFn: func(_ context.Context, _ int64, p *dto.NoteModifyOrCreateRequest, temp string) (domain.CommittedResource, error) {
			require.Empty(t, temp)
			return domain.CommittedResource{LastTime: 123, Revision: "sha256:same", Replay: true}, nil
		},
	}
	a := newTestAppWithServices(&app.Services{FileService: files})
	body := []byte("x")
	data, err := json.Marshal(dto.NoteModifyOrCreateRequest{
		Vault:       "v",
		Path:        "same.png",
		PathHash:    util.EncodeHash32("same.png"),
		Content:     fmt.Sprintf("%d:%x", len(body), sha256.Sum256(body)),
		ContentHash: util.EncodeHash32Bytes(body),
		BaseHash:    "absent",
		Ctime:       10,
		Mtime:       20,
		Context:     "ctx",
		ClientOpID:  "op-same-file",
	})
	require.NoError(t, err)
	NewFileWSHandler(a).FileCommit(h.ServerConn, &pkgapp.WebSocketMessage{Type: FileReceiveCommit, Data: data})
	f := h.Capture.nextFrame(t, time.Second)
	require.Equal(t, FileCommitAck, f.Action)
	require.True(t, f.Res.Status)
	require.Equal(t, "ctx", f.Res.Context)
	m := requireJSONDataMap(t, f)
	require.Equal(t, "same.png", m["path"])
	require.Equal(t, "op-same-file", m["clientOpId"])
	require.Equal(t, "sha256:same", m["revision"])
}

func TestConflictResolutionRejectsNewerRemote(t *testing.T) {
	const uid int64 = 9237
	h := newTestWSHarness(t, uid, "p:ws c:* f:note_r,note_w", "", false, 3)
	notes := &noteCommitMock{
		commitFn: func(_ context.Context, _ int64, p *dto.NoteModifyOrCreateRequest) (*dto.NoteDTO, bool, error) {
			return nil, false, &domain.PreconditionError{
				Cause:       "modified",
				Kind:        "note",
				Path:        p.Path,
				Exists:      true,
				Revision:    "sha256:latest-remote",
				Content:     "another edit",
				ContentHash: util.EncodeHash32("another edit"),
			}
		},
	}
	a := newTestAppWithServices(&app.Services{NoteService: notes})
	data, err := json.Marshal(dto.NoteModifyOrCreateRequest{
		Vault:       "v",
		Path:        "a.md",
		PathHash:    util.EncodeHash32("a.md"),
		Content:     "merge",
		ContentHash: util.EncodeHash32("merge"),
		BaseHash:    "sha256:stale-base",
		Ctime:       10,
		Mtime:       20,
		ClientOpID:  "op-conflict-1",
	})
	require.NoError(t, err)
	NewNoteWSHandler(a).NoteCommit(h.ServerConn, &pkgapp.WebSocketMessage{Type: NoteReceiveCommit, Data: data})
	f := h.Capture.nextFrame(t, time.Second)
	require.Equal(t, NoteCommitAck, f.Action)
	require.Equal(t, code.ErrorNoteConflict.Code(), f.Res.Code)
	require.Equal(t, "REVISION_CHANGED", f.Res.Details)
	m := requireJSONDataMap(t, f)
	require.Equal(t, "op-conflict-1", m["clientOpId"])
	conflict := m["conflict"].(map[string]any)
	require.Equal(t, "another edit", conflict["content"])
	require.Equal(t, "sha256:latest-remote", conflict["revision"])
}
