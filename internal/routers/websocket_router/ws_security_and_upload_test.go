package websocket_router

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/dao"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	"github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestTriggerRePush_DoesNotLeakWithoutReadPerm(t *testing.T) {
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

	noteRepo := dao.NewNoteRepository(d)
	a := newTestAppWithServices(&app.Services{
		NoteService: service.NewNoteService(nil, noteRepo, nil, nil, nil, nil, v, nil, nil, nil, nil, nil),
	})
	_, err = noteRepo.Create(ctx, &domain.Note{
		VaultID: 9, Path: "secret.md", PathHash: util.EncodeHash32("secret.md"),
		Content: "TOP_SECRET_CONTENT", ContentHash: util.EncodeHash32("TOP_SECRET_CONTENT"),
		Action: domain.NoteActionCreate, Ctime: 1000, Mtime: 1000, UpdatedTimestamp: 1000,
	}, 1)
	require.NoError(t, err)

	// file_r-only token has neither note_w nor note_r: must receive denial only, never NoteSyncModify
	hFileOnly := newTestWSHarness(t, 1, "p:ws c:* f:file_r", "v", false, 3)
	interceptor := NewMessageInterceptor(a)
	rawMod, _ := json.Marshal(dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "secret.md", PathHash: util.EncodeHash32("secret.md"),
		Content: "x", ContentHash: util.EncodeHash32("x"), BaseHash: "absent", ClientOpID: "op-sec-1",
	})
	for _, action := range []string{NoteReceiveCommit, NoteReceiveModify} {
		require.False(t, interceptor(hFileOnly.ServerConn, &pkgapp.WebSocketMessage{Type: action, Data: rawMod}))
		f1 := hFileOnly.Capture.nextFrame(t, time.Second)
		require.False(t, f1.Res.Status)
		select {
		case unexpected := <-hFileOnly.Capture.frames:
			t.Fatalf("token without note_r must not receive triggerRePush frame for %s, got %s", action, unexpected.Action)
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func TestFileUploadSessionCreate_EvictsClosedOwnerButBlocksLiveConcurrent(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll("storage/temp", 0755))
	a := newTestAppWithServices(&app.Services{})
	a.Config().App.UploadSessionTimeout = "1d"
	a.Config().App.TempPath = "storage/temp"

	h1 := newTestWSHarness(t, 1, "p:ws c:* f:file_rw", "v", false, 3)
	fileH := NewFileWSHandler(a)
	cmd1 := &dto.NoteModifyOrCreateRequest{
		Vault: "v", Path: "big.bin", PathHash: util.EncodeHash32("big.bin"),
		ClientOpID: "op-1", BaseHash: "absent", ContentHash: "h1", Mtime: 1000, Ctime: 1000,
	}
	sess1, err := fileH.handleFileUploadSessionCreate(h1.ServerConn, "v", "big.bin", util.EncodeHash32("big.bin"), "h1", 1024, 1000, 1000, "", "op-1", cmd1)
	require.NoError(t, err)
	require.NotNil(t, sess1)

	// While h1 is still LIVE, another op-2 must still be rejected with UPLOAD_IN_PROGRESS.
	cmd2 := *cmd1
	cmd2.ClientOpID = "op-2"
	sessBlocked, err := fileH.handleFileUploadSessionCreate(h1.ServerConn, "v", "big.bin", util.EncodeHash32("big.bin"), "h1", 1024, 1000, 1000, "", "op-2", &cmd2)
	require.Nil(t, sessBlocked)
	require.Error(t, err)
	require.Contains(t, err.Error(), "UPLOAD_IN_PROGRESS")

	// Close h1 (simulating dropped WS connection), then reconnect on h2 with op-2 sharing same WSS.
	_ = h1.ClientConn.WriteClose(1000, nil)
	require.Eventually(t, func() bool {
		return h1.ServerConn.IsClosed()
	}, 2*time.Second, 20*time.Millisecond)

	// Register a fresh live connection on the same WebsocketServer (h1.WSS) via helper harness pattern:
	c2 := &pkgapp.WebsocketClient{
		Server: h1.WSS,
		User:   h1.ServerConn.User,
	}
	sess2, err := fileH.handleFileUploadSessionCreate(c2, "v", "big.bin", util.EncodeHash32("big.bin"), "h1", 1024, 1000, 1000, "", "op-2", &cmd2)
	require.NoError(t, err)
	require.NotNil(t, sess2)
	require.NotEqual(t, sess1.ID, sess2.ID)
	sess2.Cleanup()
}
