package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	servicemocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/diff"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/sergi/go-diff/diffmatchpatch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestNoteHistoryService_ProcessDelay_UsesSafePatchAndBatchCleanup(t *testing.T) {
	ctx := context.Background()
	historyRepo := new(domainmocks.MockNoteHistoryRepository)
	noteRepo := new(domainmocks.MockNoteRepository)

	// Large 120KB note with small edit to exercise diff.PatchTextSafe (#499)
	base := strings.Repeat("Line of markdown text with some 中文内容.\n", 3000)
	modified := base[:50000] + "\nINSERTED-HUNK\n" + base[50000:]

	noteRepo.On("GetByID", mock.Anything, int64(42), int64(1)).Return(&domain.Note{
		ID:                      42,
		VaultID:                 10,
		Path:                    "big.md",
		Content:                 modified,
		ContentHash:             util.EncodeHash32(modified),
		ContentLastSnapshot:     base,
		ContentLastSnapshotHash: util.EncodeHash32(base),
		UpdatedAt:               time.Now(),
	}, nil)
	historyRepo.On("GetLatestVersion", mock.Anything, int64(42), int64(1)).Return(int64(4), nil)

	var savedPatch string
	historyRepo.On("Create", mock.Anything, mock.MatchedBy(func(h *domain.NoteHistory) bool {
		savedPatch = h.DiffPatch
		return h.NoteID == 42 && h.Version == 5 && h.DiffPatch != ""
	}), int64(1)).Return(&domain.NoteHistory{ID: 100, NoteID: 42, Version: 5}, nil)
	noteRepo.On("UpdateSnapshot", mock.Anything, modified, util.EncodeHash32(modified), int64(5), int64(42), int64(1)).Return(nil)
	// Must call DeleteExcessByNoteID directly instead of ListByNoteID (#499)
	keep := 20
	historyRepo.On("DeleteExcessByNoteID", mock.Anything, int64(42), 20, int64(1)).Return(nil)

	svc := service.NewNoteHistoryService(historyRepo, noteRepo, nil, nil, nil, nil, nil, nil, zap.NewNop(), &service.AppServiceConfig{
		HistoryKeepVersions: &keep,
	})

	err := svc.ProcessDelay(ctx, 42, 1)
	require.NoError(t, err)

	// Verify savedPatch accurately reconstructs modified from base
	dmp := diffmatchpatch.New()
	patches, pErr := dmp.PatchFromText(savedPatch)
	require.NoError(t, pErr)
	reconstructed, results := dmp.PatchApply(patches, base)
	for _, ok := range results {
		assert.True(t, ok)
	}
	assert.Equal(t, modified, reconstructed)

	historyRepo.AssertNotCalled(t, "ListByNoteID", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	historyRepo.AssertExpectations(t)
	noteRepo.AssertExpectations(t)
}

func TestNoteHistoryService_RestoreFromHistory_AllowsLegitimateEmptyContentAndUpdatesSizeAndVersion(t *testing.T) {
	ctx := context.Background()
	historyRepo := new(domainmocks.MockNoteHistoryRepository)
	noteRepo := new(domainmocks.MockNoteRepository)

	// History version that emptied the note ("old text" -> "")
	emptyPatch := diff.PatchTextSafe("old text", "")
	historyRepo.On("GetByID", mock.Anything, int64(7), int64(1)).Return(&domain.NoteHistory{
		ID:        7,
		NoteID:    42,
		VaultID:   10,
		Path:      "empty.md",
		Content:   "old text",
		DiffPatch: emptyPatch,
		Version:   2,
	}, nil)

	currentNote := &domain.Note{
		ID:                  42,
		VaultID:             10,
		Action:              domain.NoteActionModify,
		Path:                "empty.md",
		PathHash:            util.EncodeHash32("empty.md"),
		Content:             "newer non-empty text",
		ContentLastSnapshot: "newer non-empty text",
		Size:                20,
		Version:             3,
	}
	noteRepo.On("GetByID", mock.Anything, int64(42), int64(1)).Return(currentNote, nil).Once()
	noteRepo.On("Update", mock.Anything, mock.MatchedBy(func(n *domain.Note) bool {
		return n.ID == 42 && n.Content == "" && n.Size == 0 && n.Version == 4
	}), int64(1)).Return(&domain.Note{
		ID:          42,
		VaultID:     10,
		Action:      domain.NoteActionModify,
		Path:        "empty.md",
		PathHash:    util.EncodeHash32("empty.md"),
		Content:     "",
		ContentHash: util.EncodeHash32(""),
		Size:        0,
		Version:     4,
	}, nil)
	// ProcessDelay inside RestoreFromHistory
	noteRepo.On("GetByID", mock.Anything, int64(42), int64(1)).Return(&domain.Note{
		ID:                  42,
		Content:             "",
		ContentLastSnapshot: "",
	}, nil).Once()

	svc := service.NewNoteHistoryService(historyRepo, noteRepo, nil, nil, nil, nil, nil, nil, zap.NewNop(), nil)
	got, err := svc.RestoreFromHistory(ctx, 1, 7)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "", got.Content)
	assert.Equal(t, int64(0), got.Size)
	assert.Equal(t, int64(4), got.Version)
	noteRepo.AssertExpectations(t)
}

func TestNoteHistoryService_RestoreFromHistory_RejectsMalformedPatchAndCrossVault(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects malformed patch text", func(t *testing.T) {
		historyRepo := new(domainmocks.MockNoteHistoryRepository)
		noteRepo := new(domainmocks.MockNoteRepository)
		historyRepo.On("GetByID", mock.Anything, int64(8), int64(1)).Return(&domain.NoteHistory{
			ID:        8,
			NoteID:    42,
			VaultID:   10,
			Content:   "hello",
			DiffPatch: "@@ INVALID PATCH HEADER @@\n",
		}, nil)
		noteRepo.On("GetByID", mock.Anything, int64(42), int64(1)).Return(&domain.Note{ID: 42, VaultID: 10}, nil)

		svc := service.NewNoteHistoryService(historyRepo, noteRepo, nil, nil, nil, nil, nil, nil, zap.NewNop(), nil)
		got, err := svc.RestoreFromHistory(ctx, 1, 8)
		assert.Nil(t, got)
		assert.Error(t, err)
		noteRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("RestoreFromHistoryInVault rejects history belonging to another vault (#458)", func(t *testing.T) {
		historyRepo := new(domainmocks.MockNoteHistoryRepository)
		noteRepo := new(domainmocks.MockNoteRepository)
		vaultSvc := new(servicemocks.MockVaultService)

		vaultSvc.On("MustGetID", mock.Anything, int64(1), "vault-A").Return(int64(10), nil)
		historyRepo.On("GetByID", mock.Anything, int64(9), int64(1)).Return(&domain.NoteHistory{
			ID:      9,
			NoteID:  42,
			VaultID: 99, // belongs to vault-B, NOT vault-A!
		}, nil)

		svc := service.NewNoteHistoryService(historyRepo, noteRepo, nil, vaultSvc, nil, nil, nil, nil, zap.NewNop(), nil)
		vr, ok := svc.(service.NoteHistoryVaultRestorer)
		require.True(t, ok, "noteHistoryService must implement NoteHistoryVaultRestorer")

		got, err := vr.RestoreFromHistoryInVault(ctx, 1, "vault-A", 9)
		assert.Nil(t, got)
		assert.ErrorIs(t, err, code.ErrorHistoryNotFound)
		noteRepo.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
	})
}

func TestNoteHistoryDelayPush_NonBlockingWhenChannelFull(t *testing.T) {
	// Drain before and after test
	drain := func() {
		for {
			select {
			case <-service.NoteHistoryChannel:
			default:
				return
			}
		}
	}
	drain()
	defer drain()

	// Fill channel to capacity
	for i := 0; i < cap(service.NoteHistoryChannel); i++ {
		service.NoteHistoryChannel <- service.NoteHistoryMsg{NoteID: int64(i), UID: 1}
	}

	// Must return immediately without blocking even when full (#499)
	done := make(chan struct{})
	go func() {
		service.NoteHistoryDelayPush(99999, 1)
		close(done)
	}()

	select {
	case <-done:
		// success
	case <-time.After(1 * time.Second):
		t.Fatal("NoteHistoryDelayPush blocked on full channel")
	}
}
