// Package service implements the business logic layer.
// Package service 实现业务逻辑层。
package service

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// TestExtractSharedNoteFileRefs verifies that all image/file refs in markdown content are extracted.
// TestExtractSharedNoteFileRefs 验证 markdown 内容中所有图片/文件引用都被正确提取。
func TestExtractSharedNoteFileRefs(t *testing.T) {
	content := `
![[assets/photo.png|240]]
![inline](../images/demo.jpg "title")
<img src="./img/html.png" alt="demo">
`
	refs := extractSharedNoteFileRefs(content)

	expected := map[string]struct{}{
		"assets/photo.png":   {},
		"../images/demo.jpg": {},
		"./img/html.png":     {},
	}

	assert.Len(t, refs, len(expected), "should extract exactly %d file refs", len(expected))

	for _, ref := range refs {
		_, ok := expected[ref]
		assert.True(t, ok, "unexpected ref extracted: %s", ref)
	}
}

// TestBuildSharePathCandidates verifies that relative image paths are resolved correctly.
// TestBuildSharePathCandidates 验证相对图片路径被正确解析为候选路径。
func TestBuildSharePathCandidates(t *testing.T) {
	candidates := buildSharePathCandidates("notes/daily/today.md", "../images/demo.png")
	expected := []string{"notes/images/demo.png"}

	assert.Equal(t, expected, candidates, "resolved path candidates should match")
}

// TestRewriteMarkdownImageLinks verifies that markdown image links are rewritten to share URLs.
// TestRewriteMarkdownImageLinks 验证 markdown 图片链接被重写为分享 URL。
func TestRewriteMarkdownImageLinks(t *testing.T) {
	content := `![demo](./images/demo.png "title")`
	fileRefs := map[string]*domain.File{
		"./images/demo.png": {ID: 42, Path: "images/demo.png"},
	}

	rewritten := rewriteMarkdownImageLinks(content, fileRefs, "share-token", "pwd")
	expected := `![demo](/api/share/file?id=42&password=pwd&share_token=share-token "title")`

	assert.Equal(t, expected, rewritten, "image links should be rewritten to share API URLs")
}

func TestExtractExcalidrawEmbeddedFileRefsSectionOnly(t *testing.T) {
	content := `# Excalidraw Data

## Text Elements

12345678: [[outside.png]]

## Embedded Files

87654321: [[assets/photo.png]]

## Drawing
`
	refs := extractSharedNoteFileRefs(content)

	assert.Contains(t, refs, "assets/photo.png")
	assert.NotContains(t, refs, "outside.png")
}

func TestRewriteExcalidrawEmbeddedFilesSectionOnly(t *testing.T) {
	content := `# Excalidraw Data

## Text Elements

12345678: [[outside.png]]

## Embedded Files

87654321: [[assets/photo.png]]

## Drawing
`
	fileRefs := map[string]*domain.File{
		"assets/photo.png": {ID: 7},
	}

	rewritten := rewriteExcalidrawEmbeddedFiles(content, fileRefs, "tok", "pwd")

	assert.Contains(t, rewritten, "87654321: /api/share/file?id=7&password=pwd&share_token=tok")
	assert.Contains(t, rewritten, "12345678: [[outside.png]]")
}

// TestBuildSharedFileAPIURL_EncodesSpecialPasswordChars verifies URL query encoding for passwords containing &, +, #, quotes.
func TestBuildSharedFileAPIURL_EncodesSpecialPasswordChars(t *testing.T) {
	rawPwd := `p&a+s#s"w'<>`
	got := buildSharedFileAPIURL(99, "tok+1&2", rawPwd)

	parsed, err := url.Parse(got)
	require.NoError(t, err)
	assert.Equal(t, "/api/share/file", parsed.Path)
	assert.Equal(t, "99", parsed.Query().Get("id"))
	assert.Equal(t, "tok+1&2", parsed.Query().Get("share_token"))
	assert.Equal(t, rawPwd, parsed.Query().Get("password"))
	assert.NotContains(t, got, `"`)
	assert.NotContains(t, got, `<`)
	assert.NotContains(t, got, `>`)
}

// TestRewriteMarkdownImageLinks_NonMediaAttachmentRendersAnchor verifies Issue #501 & XSS escaping:
// non-image/video/audio markdown embeds render as escaped <a> links instead of broken <img>.
func TestRewriteMarkdownImageLinks_NonMediaAttachmentRendersAnchor(t *testing.T) {
	content := `![Report <script>](attachments/my%20report.pdf) and ![](attachments/my%20archive.zip)`
	fileRefs := map[string]*domain.File{
		"attachments/my%20report.pdf":  {ID: 7, Path: "attachments/my report.pdf"},
		"attachments/my%20archive.zip": {ID: 8, Path: "attachments/my archive.zip"},
	}

	rewritten := rewriteMarkdownImageLinks(content, fileRefs, "tok", `a&b"c`)
	assert.NotContains(t, rewritten, `<script>`)
	assert.Contains(t, rewritten, `&lt;script&gt;`)
	assert.Contains(t, rewritten, `<a href="/api/share/file?id=7&amp;password=a%26b%22c&amp;share_token=tok" target="_blank">📎 Report &lt;script&gt;</a>`)
	assert.Contains(t, rewritten, `<a href="/api/share/file?id=8&amp;password=a%26b%22c&amp;share_token=tok" target="_blank">📎 attachments/my archive.zip</a>`)
}

// TestResolveSharedFileReference_PercentEncodedSubdirFallback verifies Issue #501:
// percent-encoded filenames (e.g. %20) are decoded before falling back to GetByPathLike.
func TestResolveSharedFileReference_PercentEncodedSubdirFallback(t *testing.T) {
	fileRepo := new(domainmocks.MockFileRepository)
	fileRepo.On("GetByPath", mock.Anything, "notes/my doc.pdf", int64(1), int64(10)).Return(nil, gorm.ErrRecordNotFound)
	want := &domain.File{ID: 55, VaultID: 1, Path: "attachments/sub/my doc.pdf", Action: domain.FileActionCreate}
	fileRepo.On("GetByPathLike", mock.Anything, "my doc.pdf", int64(1), int64(10)).Return(want, nil)

	s := &shareService{fileRepo: fileRepo, logger: zap.NewNop()}
	got, err := s.resolveSharedFileReference(context.Background(), 10, 1, "notes/readme.md", "my%20doc.pdf")

	require.NoError(t, err)
	assert.Same(t, want, got)
	fileRepo.AssertExpectations(t)
}

// TestGetSharedNote_XSSProtectionAndDeletedBlock verifies:
// 1. Deleted notes are blocked with ErrorNoteNotFound.
// 2. Wiki attachment embeds escape both apiURL and rawPath against XSS.
func TestGetSharedNote_XSSProtectionAndDeletedBlock(t *testing.T) {
	tm := pkgapp.NewTokenManager(pkgapp.TokenConfig{ShareTokenKey: "share-secret"})

	t.Run("BlocksDeletedNote", func(t *testing.T) {
		shareRepo := new(domainmocks.MockUserShareRepository)
		noteRepo := new(domainmocks.MockNoteRepository)
		fileRepo := new(domainmocks.MockFileRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)

		svc := NewShareService(shareRepo, tm, noteRepo, fileRepo, vaultRepo, zap.NewNop(), &ServiceConfig{})
		defer func() { _ = svc.Shutdown(context.Background()) }()

		share := &domain.UserShare{
			ID:        1,
			UID:       10,
			ResType:   "note",
			ResID:     100,
			Resources: map[string][]string{"note": {"100"}},
			Status:    domain.UserShareStatusActive,
		}
		noteRepo.On("GetByID", mock.Anything, int64(100), int64(10)).Return(&domain.Note{
			ID:      100,
			VaultID: 1,
			Path:    "deleted.md",
			Action:  domain.NoteActionDelete,
		}, nil)

		ctx := WithVerifiedShare(context.Background(), share)
		dto, err := svc.GetSharedNote(ctx, "unused", 100, "")
		assert.Nil(t, dto)
		assert.ErrorIs(t, err, code.ErrorNoteNotFound)
		noteRepo.AssertExpectations(t)
	})

	t.Run("EscapesWikiHTMLAttributesAndText", func(t *testing.T) {
		shareRepo := new(domainmocks.MockUserShareRepository)
		noteRepo := new(domainmocks.MockNoteRepository)
		fileRepo := new(domainmocks.MockFileRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)

		svc := NewShareService(shareRepo, tm, noteRepo, fileRepo, vaultRepo, zap.NewNop(), &ServiceConfig{})
		defer func() { _ = svc.Shutdown(context.Background()) }()

		evilImg := `pic" onerror="alert(1).png`
		evilPDF := `doc<script>alert(1)</script>.pdf`
		share := &domain.UserShare{
			ID:        2,
			UID:       10,
			ResType:   "note",
			ResID:     101,
			Resources: map[string][]string{"note": {"101"}, "file": {"201", "202"}},
			Status:    domain.UserShareStatusActive,
		}
		noteRepo.On("GetByID", mock.Anything, int64(101), int64(10)).Return(&domain.Note{
			ID:      101,
			VaultID: 1,
			Path:    "xss.md",
			Content: "![[" + evilImg + "]] ![[ " + evilPDF + " ]]",
			Action:  domain.NoteActionCreate,
		}, nil)
		fileRepo.On("GetByPath", mock.Anything, evilImg, int64(1), int64(10)).Return(&domain.File{
			ID: 201, VaultID: 1, Path: evilImg, Action: domain.FileActionCreate,
		}, nil)
		fileRepo.On("GetByPath", mock.Anything, evilPDF, int64(1), int64(10)).Return(&domain.File{
			ID: 202, VaultID: 1, Path: evilPDF, Action: domain.FileActionCreate,
		}, nil)

		ctx := WithVerifiedShare(context.Background(), share)
		res, err := svc.GetSharedNote(ctx, "tok", 101, `pwd"&<x>`)
		require.NoError(t, err)
		assert.NotContains(t, res.Content, `onerror="alert(1)`)
		assert.NotContains(t, res.Content, `<script>`)
		assert.Contains(t, res.Content, `alt="pic&#34; onerror=&#34;alert(1).png"`)
		assert.Contains(t, res.Content, `📎 doc&lt;script&gt;alert(1)&lt;/script&gt;.pdf</a>`)
		assert.Contains(t, res.Content, `&amp;password=pwd%22%26%3Cx%3E`)
	})
}

// TestShareGenerate_PermanentAndCustomExpiryToken verifies Issue #434:
// expireAt == 0 produces a permanent token (ExpiresAt.IsZero()) and custom expireAt encodes that exact deadline.
func TestShareGenerate_PermanentAndCustomExpiryToken(t *testing.T) {
	tm := pkgapp.NewTokenManager(pkgapp.TokenConfig{
		ShareTokenKey: "share-secret",
		ShareExpiry:   30 * 24 * time.Hour,
	})

	t.Run("PermanentShareTokenHasZeroExpiry", func(t *testing.T) {
		shareRepo := new(domainmocks.MockUserShareRepository)
		noteRepo := new(domainmocks.MockNoteRepository)
		fileRepo := new(domainmocks.MockFileRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)

		vaultRepo.On("GetByName", mock.Anything, "Notes", int64(1)).Return(&domain.Vault{ID: 1, Name: "Notes"}, nil)
		noteRepo.On("GetByPathHash", mock.Anything, "ph1", int64(1), int64(1)).Return(&domain.Note{
			ID: 10, VaultID: 1, Path: "hello.md", Content: "hi", Action: domain.NoteActionCreate,
		}, nil)
		shareRepo.On("GetByRes", mock.Anything, int64(1), "note", int64(10)).Return(nil, gorm.ErrRecordNotFound)
		shareRepo.On("Create", mock.Anything, int64(1), mock.AnythingOfType("*domain.UserShare")).
			Run(func(args mock.Arguments) {
				args.Get(2).(*domain.UserShare).ID = 77
			}).Return(nil)

		svc := NewShareService(shareRepo, tm, noteRepo, fileRepo, vaultRepo, zap.NewNop(), &ServiceConfig{})
		defer func() { _ = svc.Shutdown(context.Background()) }()

		res, err := svc.ShareGenerate(context.Background(), 1, "Notes", "hello.md", "ph1", "", 0)
		require.NoError(t, err)
		assert.True(t, res.ExpiresAt.IsZero())

		parsed, err := tm.ShareParse(res.Token)
		require.NoError(t, err)
		assert.Equal(t, int64(77), parsed.SID)
		assert.True(t, parsed.ExpiresAt.IsZero(), "permanent share token must have zero ExpiresAt instead of 30-day default")
	})

	t.Run("CustomLongExpiry90Days", func(t *testing.T) {
		shareRepo := new(domainmocks.MockUserShareRepository)
		noteRepo := new(domainmocks.MockNoteRepository)
		fileRepo := new(domainmocks.MockFileRepository)
		vaultRepo := new(domainmocks.MockVaultRepository)

		targetUnix := time.Now().Add(90 * 24 * time.Hour).Unix()
		vaultRepo.On("GetByName", mock.Anything, "Notes", int64(1)).Return(&domain.Vault{ID: 1, Name: "Notes"}, nil)
		noteRepo.On("GetByPathHash", mock.Anything, "ph2", int64(1), int64(1)).Return(&domain.Note{
			ID: 11, VaultID: 1, Path: "long.md", Content: "hi", Action: domain.NoteActionCreate,
		}, nil)
		shareRepo.On("GetByRes", mock.Anything, int64(1), "note", int64(11)).Return(nil, gorm.ErrRecordNotFound)
		shareRepo.On("Create", mock.Anything, int64(1), mock.AnythingOfType("*domain.UserShare")).
			Run(func(args mock.Arguments) {
				args.Get(2).(*domain.UserShare).ID = 78
			}).Return(nil)

		svc := NewShareService(shareRepo, tm, noteRepo, fileRepo, vaultRepo, zap.NewNop(), &ServiceConfig{})
		defer func() { _ = svc.Shutdown(context.Background()) }()

		res, err := svc.ShareGenerate(context.Background(), 1, "Notes", "long.md", "ph2", "", targetUnix)
		require.NoError(t, err)
		parsed, err := tm.ShareParse(res.Token)
		require.NoError(t, err)
		assert.Equal(t, targetUnix, parsed.ExpiresAt.Unix())
	})
}

// TestListShares_FilteredByAllowedVaults verifies Issue #458: ListShares filters by ctx vaults allowlist.
func TestListShares_FilteredByAllowedVaults(t *testing.T) {
	tm := pkgapp.NewTokenManager(pkgapp.TokenConfig{ShareTokenKey: "share-secret"})
	shareRepo := new(domainmocks.MockUserShareRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)

	shares := []*domain.UserShare{
		{ID: 1, UID: 1, ResType: "note", ResID: 10, Resources: map[string][]string{"note": {"10"}}, Status: 1},
		{ID: 2, UID: 1, ResType: "note", ResID: 20, Resources: map[string][]string{"note": {"20"}}, Status: 1},
		{ID: 3, UID: 1, ResType: "file", ResID: 30, Resources: map[string][]string{"file": {"30"}}, Status: 1},
	}
	shareRepo.On("ListByUID", mock.Anything, int64(1), "created_at", "desc", 0, 0).Return(shares, nil)
	noteRepo.On("ListByIDsMeta", mock.Anything, []int64{10, 20}, int64(1)).Return([]*domain.Note{
		{ID: 10, VaultID: 1, Path: "a.md", Action: domain.NoteActionCreate},
		{ID: 20, VaultID: 2, Path: "b.md", Action: domain.NoteActionCreate},
	}, nil)
	fileRepo.On("ListByIDs", mock.Anything, []int64{30}, int64(1)).Return([]*domain.File{
		{ID: 30, VaultID: 1, Path: "img.png", Action: domain.FileActionCreate},
	}, nil)
	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(1)).Return(&domain.Vault{ID: 1, Name: "Vault-A"}, nil)
	vaultRepo.On("GetByID", mock.Anything, int64(2), int64(1)).Return(&domain.Vault{ID: 2, Name: "Vault-B"}, nil)

	svc := NewShareService(shareRepo, tm, noteRepo, fileRepo, vaultRepo, zap.NewNop(), &ServiceConfig{})
	defer func() { _ = svc.Shutdown(context.Background()) }()

	ctx := WithAllowedVaults(context.Background(), "Vault-A")
	items, total, err := svc.ListShares(ctx, 1, "created_at", "desc", &pkgapp.Pager{Page: 1, PageSize: 10})
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	require.Len(t, items, 2)
	assert.Equal(t, int64(1), items[0].ID)
	assert.Equal(t, "Vault-A", items[0].VaultName)
	assert.Equal(t, int64(3), items[1].ID)
	assert.Equal(t, "Vault-A", items[1].VaultName)
	// Verify permanent share URLs in ListShares use ShareGenerateWithExpiry
	assert.True(t, strings.HasPrefix(items[0].URL, "/share/10/"))
}

// TestGetSharedNoteAndFile_ReuseVerifiedShareFromContext verifies:
// 1. Pre-verified share in ctx skips duplicate VerifyShare (no DB GetByID, no 100ms sleep, no double RecordView).
// 2. Embedded attachment fetches via VerifyShare do not increment the parent note share's view count.
func TestGetSharedNoteAndFile_ReuseVerifiedShareFromContext(t *testing.T) {
	tm := pkgapp.NewTokenManager(pkgapp.TokenConfig{ShareTokenKey: "share-secret"})
	shareRepo := new(domainmocks.MockUserShareRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)

	rawSvc := NewShareService(shareRepo, tm, noteRepo, fileRepo, vaultRepo, zap.NewNop(), &ServiceConfig{})
	svc := rawSvc.(*shareService)

	share := &domain.UserShare{
		ID:        50,
		UID:       9,
		ResType:   "note",
		ResID:     500,
		Resources: map[string][]string{"note": {"500"}, "file": {"600"}},
		Status:    domain.UserShareStatusActive,
	}
	tok, err := tm.(pkgapp.TokenManagerWithExpiry).ShareGenerateWithExpiry(50, 9, share.Resources, time.Time{})
	require.NoError(t, err)

	// 1. Primary note view via VerifyShare increments view count by 1
	shareRepo.On("GetByID", mock.Anything, int64(9), int64(50)).Return(share, nil).Twice()
	shareRepo.On("UpdateViewStats", mock.Anything, int64(9), int64(50), int64(1), mock.Anything).Return(nil).Once()
	entity, err := svc.VerifyShare(context.Background(), tok, "500", "note", "")
	require.NoError(t, err)

	// 2. Embedded attachment verification does NOT increment view count
	_, err = svc.VerifyShare(context.Background(), tok, "600", "file", "")
	require.NoError(t, err)

	svc.bufferMu.Lock()
	viewsAfterVerify := svc.statsBuffer[50].viewCount
	svc.bufferMu.Unlock()
	assert.Equal(t, int64(1), viewsAfterVerify, "only primary note view should increment viewCount, not embedded file")

	// 3. Subsequent GetSharedNote and GetSharedFileInfo with verified entity in ctx skip VerifyShare completely
	noteRepo.On("GetByID", mock.Anything, int64(500), int64(9)).Return(&domain.Note{
		ID: 500, VaultID: 1, Path: "doc.md", Content: "hello", Action: domain.NoteActionCreate,
	}, nil)
	fileRepo.On("GetByID", mock.Anything, int64(600), int64(9)).Return(&domain.File{
		ID: 600, VaultID: 1, Path: "pic.png", SavePath: "/tmp/pic.png", ContentHash: "h600", Action: domain.FileActionCreate,
	}, nil)

	start := time.Now()
	ctxWithEntity := WithVerifiedShareEntity(context.Background(), entity)
	noteDTO, err := svc.GetSharedNote(ctxWithEntity, tok, 500, "")
	require.NoError(t, err)
	assert.Equal(t, "doc.md", noteDTO.Path)

	savePath, _, _, _, _, err := svc.GetSharedFileInfo(ctxWithEntity, tok, 600, "")
	require.NoError(t, err)
	assert.Equal(t, "/tmp/pic.png", savePath)
	assert.Less(t, time.Since(start), 80*time.Millisecond, "reusing verified share from ctx must skip 100ms VerifyShare sleep")

	svc.bufferMu.Lock()
	viewsAfterReuse := svc.statsBuffer[50].viewCount
	svc.bufferMu.Unlock()
	assert.Equal(t, int64(1), viewsAfterReuse, "reusing verified share must not double-count views")

	// Flush view stats and verify UpdateViewStats was called once with increment=1
	require.NoError(t, svc.Shutdown(context.Background()))

	shareRepo.AssertExpectations(t)
	noteRepo.AssertExpectations(t)
	fileRepo.AssertExpectations(t)
}
