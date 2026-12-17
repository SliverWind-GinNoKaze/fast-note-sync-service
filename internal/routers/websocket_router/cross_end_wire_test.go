package websocket_router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
)

// TestCrossEndWire is the Go half of tests/cross-end-wire.test.mjs in the
// plugin. A temporary fixture directory avoids shell argument size limits.
func TestCrossEndWire(t *testing.T) {
	dir := os.Getenv("FNS_CROSS_END_FIXTURES")
	if dir == "" {
		t.Skip("run node --test tests/cross-end-wire.test.mjs from the plugin")
	}
	var input struct {
		Frames [][]byte
		Sizes  []int
	}
	raw, err := os.ReadFile(filepath.Join(dir, "client.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &input))
	var result struct {
		Requests []any
		Frames   [][]byte
		Hashes   []string
	}
	for _, size := range input.Sizes {
		require.GreaterOrEqual(t, size, 0)
		require.LessOrEqual(t, size, 32<<20)
		b := make([]byte, size)
		for i := range b {
			b[i] = byte(i*31 + i/8191 + 7)
		}
		result.Hashes = append(result.Hashes, util.EncodeHash32Bytes(b))
	}
	for _, frame := range input.Frames {
		action, payload, err := DeReceivePacket(frame)
		require.NoError(t, err)
		var request any
		switch action {
		case NoteReceiveSync:
			request = &dto.NoteSyncRequest{}
		case FileReceiveSync:
			request = &dto.FileSyncRequest{}
		case FolderReceiveSync:
			request = &dto.FolderSyncRequest{}
		case NoteReceiveModify:
			request = &dto.NoteModifyOrCreateRequest{}
		case FileReceiveUploadCheck:
			request = &dto.FileUpdateCheckRequest{}
		case NoteSyncPageAck, FileSyncPageAck, FolderSyncPageAck, SettingSyncPageAck:
			request = &dto.SyncPageAckRequest{}
		default:
			t.Fatalf("unknown fixture action %q", action)
		}
		ok, err := DeReceiveProtobufToDTO(action, payload, request)
		require.NoError(t, err)
		require.True(t, ok)
		result.Requests = append(result.Requests, request)
		res := &pkgapp.Res{Code: 1, Status: true}
		var responseAction WebSocketSendAction
		switch p := request.(type) {
		case *dto.NoteModifyOrCreateRequest:
			require.Equal(t, util.EncodeHash32(p.Content), p.ContentHash)
			require.Equal(t, util.EncodeHash32(p.Path), p.PathHash)
			responseAction = NoteSyncModify
			res.Context, res.Vault, res.PageIndex = p.Context, p.Vault, 1
			res.Data = dto.NoteSyncModifyMessage{Path: p.Path, PathHash: p.PathHash, Content: p.Content, ContentHash: p.ContentHash, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedTimestamp: p.Mtime}
		case *dto.FileUpdateCheckRequest:
			responseAction = FileSyncUpdate
			res.Context, res.Vault, res.PageIndex = p.Context, p.Vault, 2
			res.Data = dto.FileSyncModifyMessage{Path: p.Path, PathHash: p.PathHash, ContentHash: p.ContentHash, Size: p.Size, Ctime: p.Ctime, Mtime: p.Mtime, UpdatedTimestamp: p.Mtime}
		case *dto.SyncPageAckRequest:
			responseAction = map[WebSocketReceiveAction]WebSocketSendAction{NoteSyncPageAck: NoteSyncPage, FileSyncPageAck: FileSyncPage, FolderSyncPageAck: FolderSyncPage, SettingSyncPageAck: SettingSyncPage}[action]
			res.Context, res.Vault, res.PageIndex = p.Context, p.Vault, p.PageIndex+2
			res.Data = dto.SyncPageMessage{PageIndex: p.PageIndex + 1, PageSize: 1, TotalCount: 1, IsLast: true}
		default:
			continue
		}
		response, err := EnSendDTOToProtobuf(responseAction, res)
		require.NoError(t, err)
		result.Frames = append(result.Frames, response)
	}
	out, err := json.Marshal(result)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "server.json"), out, 0600))
}
