package service_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/haierkeys/fast-note-sync-service/internal/service"
	servicemocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestNoteLinkService_GetBacklinks_UTF8SafeContextAndSkipsDeletedNotes(t *testing.T) {
	ctx := context.Background()
	linkRepo := new(domainmocks.MockNoteLinkRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	vaultSvc := new(servicemocks.MockVaultService)

	vaultSvc.On("MustGetID", mock.Anything, int64(1), "v1").Return(int64(10), nil)

	// Path "notes/target.md" generates variations ["target", "notes/target"]
	hashes := []string{
		util.EncodeHash32("target"),
		util.EncodeHash32("notes/target"),
	}
	linkRepo.On("GetBacklinksByHashes", mock.Anything, hashes, int64(10), int64(1)).Return([]*domain.NoteLink{
		{ID: 1, SourceNoteID: 101, TargetPath: "target", LinkText: "别名", VaultID: 10},
		{ID: 2, SourceNoteID: 102, TargetPath: "target", LinkText: "已删", VaultID: 10},
	}, nil)

	// Source 101: active note with >25 Chinese & 4-byte Emoji runes before and after the link (#448)
	prefix := strings.Repeat("汉字🚀", 15) // 30 runes (>25), multi-byte UTF-8
	suffix := strings.Repeat("🎉测试", 15) // 30 runes (>25), multi-byte UTF-8
	activeContent := prefix + "[[target|别名]]" + suffix

	noteRepo.On("GetByID", mock.Anything, int64(101), int64(1)).Return(&domain.Note{
		ID:      101,
		Action:  domain.NoteActionModify,
		Path:    "active.md",
		Content: activeContent,
	}, nil)
	// Source 102: soft-deleted note must be skipped
	noteRepo.On("GetByID", mock.Anything, int64(102), int64(1)).Return(&domain.Note{
		ID:      102,
		Action:  domain.NoteActionDelete,
		Path:    "deleted.md",
		Content: "old [[target]] link",
	}, nil)

	svc := service.NewNoteLinkService(linkRepo, noteRepo, vaultSvc)
	items, err := svc.GetBacklinks(ctx, 1, &dto.NoteLinkQueryRequest{
		Vault: "v1",
		Path:  "notes\\target.md",
	})
	require.NoError(t, err)
	require.Len(t, items, 1, "deleted source note must be skipped")
	assert.Equal(t, "active.md", items[0].Path)
	assert.True(t, utf8.ValidString(items[0].Context), "extracted context must be valid UTF-8 (#448)")
	assert.Contains(t, items[0].Context, "[[target|别名]]")
	assert.True(t, strings.HasPrefix(items[0].Context, "..."))
	assert.True(t, strings.HasSuffix(items[0].Context, "..."))

	linkRepo.AssertExpectations(t)
	noteRepo.AssertExpectations(t)
}
