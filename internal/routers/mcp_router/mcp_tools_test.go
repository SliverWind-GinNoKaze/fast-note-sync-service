package mcp_router

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	svcmocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func callMCPTool(t *testing.T, appContainer *app.App, ctx context.Context, toolName string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, appContainer)
	srv := NewMCPServer(appContainer, wss)

	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	require.NoError(t, err)

	resp := srv.HandleMessage(ctx, reqBytes)
	jsonResp, ok := resp.(mcp.JSONRPCResponse)
	require.True(t, ok, "expected JSONRPCResponse, got %T: %#v", resp, resp)

	rawResult, err := json.Marshal(jsonResp.Result)
	require.NoError(t, err)

	var callRes mcp.CallToolResult
	require.NoError(t, json.Unmarshal(rawResult, &callRes))
	return &callRes
}

func TestGetUIDFromContext_MissingReturnsZeroAndToolsRejectUnauthenticated(t *testing.T) {
	assert.Equal(t, int64(0), getUIDFromContext(context.Background()))
	assert.Equal(t, int64(0), getUIDFromContext(context.WithValue(context.Background(), "uid", int64(-1))))
	assert.Equal(t, int64(42), getUIDFromContext(context.WithValue(context.Background(), "uid", int64(42))))

	mockNoteSvc := new(svcmocks.MockNoteService)
	mockVaultSvc := new(svcmocks.MockVaultService)
	testApp := app.NewTestApp(&app.Services{
		NoteService:  mockNoteSvc,
		VaultService: mockVaultSvc,
	})

	// Missing uid in context must NOT default to UID 1
	ctx := context.WithValue(context.Background(), "scope", "p:mcp c:* f:*")
	res := callMCPTool(t, testApp, ctx, "note_list", map[string]any{"vault": "main"})
	assert.True(t, res.IsError)
	mockNoteSvc.AssertNotCalled(t, "List", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestGetDefaultVaultName_FiltersByAllowedVaults(t *testing.T) {
	mockVaultSvc := new(svcmocks.MockVaultService)
	mockVaultSvc.On("List", mock.Anything, int64(7)).Return([]*dto.VaultDTO{
		{ID: 1, Name: "Personal"},
		{ID: 2, Name: "Work"},
	}, nil)

	testApp := app.NewTestApp(&app.Services{VaultService: mockVaultSvc})

	ctx := context.WithValue(context.Background(), "uid", int64(7))
	ctx = context.WithValue(ctx, "vaults", "Work")
	assert.Equal(t, "Work", getDefaultVaultName(ctx, testApp))

	// Missing uid returns empty string without querying VaultService
	assert.Equal(t, "", getDefaultVaultName(context.Background(), testApp))
}

func TestMCPNoteList_PaginationAndTotalCount(t *testing.T) {
	mockNoteSvc := new(svcmocks.MockNoteService)
	mockNoteSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockNoteSvc)
	mockNoteSvc.On("List", mock.Anything, int64(5), mock.MatchedBy(func(r *dto.NoteListRequest) bool {
		return r.Vault == "main"
	}), mock.MatchedBy(func(p *pkgapp.Pager) bool {
		return p.Page == 2 && p.PageSize == 50
	})).Return([]*dto.NoteNoContentDTO{
		{ID: 101, Path: "notes/page2.md", Size: 120, Mtime: 1000},
	}, 125, nil)

	testApp := app.NewTestApp(&app.Services{NoteService: mockNoteSvc})
	testApp.Config().App.MaxPageSize = 200

	ctx := context.WithValue(context.Background(), "uid", int64(5))
	ctx = context.WithValue(ctx, "scope", "p:mcp c:* f:note_r")
	res := callMCPTool(t, testApp, ctx, "note_list", map[string]any{
		"vault":    "main",
		"page":     2,
		"pageSize": 50,
	})

	require.False(t, res.IsError)
	rawStruct, err := json.Marshal(res.StructuredContent)
	require.NoError(t, err)
	var out mcpNoteListOutput
	require.NoError(t, json.Unmarshal(rawStruct, &out))

	assert.Equal(t, "main", out.Vault)
	assert.Equal(t, 1, out.Count)
	assert.Equal(t, int64(125), out.TotalCount)
	assert.Equal(t, 2, out.Page)
	assert.Equal(t, 50, out.PageSize)
	assert.True(t, out.HasMore)
	require.NotEmpty(t, res.Content)
	textContent, ok := res.Content[0].(mcp.TextContent)
	require.True(t, ok)
	assert.Contains(t, textContent.Text, "items 51-51 of 125 total")
	assert.Contains(t, textContent.Text, "More results available: call again with page=3.")
	assert.Contains(t, textContent.Text, "total: 125")
	assert.Contains(t, textContent.Text, "page: 2")
	assert.Contains(t, textContent.Text, "hasMore: true")
	mockNoteSvc.AssertExpectations(t)
}

func TestMCPFileList_PaginationAndMaxPageSizeClamp(t *testing.T) {
	mockFileSvc := new(svcmocks.MockFileService)
	mockFileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFileSvc)
	mockFileSvc.On("List", mock.Anything, int64(5), mock.MatchedBy(func(r *dto.FileListRequest) bool {
		return r.Vault == "main"
	}), mock.MatchedBy(func(p *pkgapp.Pager) bool {
		// Requested pageSize=500 should be clamped to MaxPageSize=150
		return p.Page == 1 && p.PageSize == 150
	})).Return([]*dto.FileDTO{
		{ID: 1, Path: "img/a.png", Size: 4096},
	}, 150, nil)

	testApp := app.NewTestApp(&app.Services{FileService: mockFileSvc})
	testApp.Config().App.MaxPageSize = 150

	ctx := context.WithValue(context.Background(), "uid", int64(5))
	ctx = context.WithValue(ctx, "scope", "p:mcp c:* f:file_r")
	res := callMCPTool(t, testApp, ctx, "file_list", map[string]any{
		"vault":    "main",
		"page":     1,
		"pageSize": 500,
	})

	require.False(t, res.IsError)
	rawStruct, err := json.Marshal(res.StructuredContent)
	require.NoError(t, err)
	var out mcpFileListOutput
	require.NoError(t, json.Unmarshal(rawStruct, &out))

	assert.Equal(t, int64(150), out.TotalCount)
	assert.Equal(t, 1, out.Page)
	assert.Equal(t, 150, out.PageSize)
	assert.False(t, out.HasMore)
	require.NotEmpty(t, res.Content)
	fileText, ok := res.Content[0].(mcp.TextContent)
	require.True(t, ok)
	assert.Contains(t, fileText.Text, "items 1-1 of 150 total")
	assert.NotContains(t, fileText.Text, "More results available")
	mockFileSvc.AssertExpectations(t)
}

func TestMCPListSummary_ZeroReturnedPage(t *testing.T) {
	s := mcpListSummary("notes", 3, 100, 0, 120, false)
	assert.Contains(t, s, "Found 0 notes on page 3")
	assert.Contains(t, s, "total: 120")
	assert.NotContains(t, s, "More results available")
}

func TestMCPFileRead_EnforcesSizeCap(t *testing.T) {
	mockFileSvc := new(svcmocks.MockFileService)
	mockFileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(mockFileSvc)

	oversized := bytes.NewReader(make([]byte, maxMCPFileReadBytes+10))
	mockFileSvc.On("GetContent", mock.Anything, int64(5), mock.Anything).
		Return(io.NopCloser(oversized), "application/octet-stream", int64(1), "etag", nil)

	testApp := app.NewTestApp(&app.Services{FileService: mockFileSvc})
	ctx := context.WithValue(context.Background(), "uid", int64(5))
	ctx = context.WithValue(ctx, "scope", "p:mcp c:* f:file_r")

	res := callMCPTool(t, testApp, ctx, "file_read", map[string]any{
		"vault": "main",
		"path":  "huge.bin",
	})

	assert.True(t, res.IsError)
	require.NotEmpty(t, res.Content)
	textContent, ok := res.Content[0].(mcp.TextContent)
	require.True(t, ok)
	assert.Contains(t, textContent.Text, "exceeds maximum MCP read size limit")
}

func TestMCPVaultTools_AcceptVaultROrNoteR(t *testing.T) {
	mockVaultSvc := new(svcmocks.MockVaultService)
	mockVaultSvc.On("List", mock.Anything, int64(5)).Return([]*dto.VaultDTO{{ID: 1, Name: "main"}}, nil)
	mockVaultSvc.On("Get", mock.Anything, int64(5), int64(1)).Return(&dto.VaultDTO{ID: 1, Name: "main"}, nil)

	testApp := app.NewTestApp(&app.Services{VaultService: mockVaultSvc})

	for _, scope := range []string{"p:mcp c:* f:vault_r", "p:mcp c:* f:note_r"} {
		ctx := context.WithValue(context.Background(), "uid", int64(5))
		ctx = context.WithValue(ctx, "scope", scope)

		listRes := callMCPTool(t, testApp, ctx, "vault_list", map[string]any{})
		assert.False(t, listRes.IsError, "vault_list should allow scope %s", scope)

		getRes := callMCPTool(t, testApp, ctx, "vault_get", map[string]any{"id": 1})
		assert.False(t, getRes.IsError, "vault_get should allow scope %s", scope)
	}

	// file_r must be rejected
	ctxDenied := context.WithValue(context.Background(), "uid", int64(5))
	ctxDenied = context.WithValue(ctxDenied, "scope", "p:mcp c:* f:file_r")
	deniedList := callMCPTool(t, testApp, ctxDenied, "vault_list", map[string]any{})
	assert.True(t, deniedList.IsError)
	deniedGet := callMCPTool(t, testApp, ctxDenied, "vault_get", map[string]any{"id": 1})
	assert.True(t, deniedGet.IsError)
}
