package mcp_router

import (
	"context"
	"fmt"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/app"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/mark3labs/mcp-go/mcp"
	mcpsrv "github.com/mark3labs/mcp-go/server"
)

func getUIDFromContext(ctx context.Context) int64 {
	if val := ctx.Value("uid"); val != nil {
		if uid, ok := val.(int64); ok && uid > 0 {
			return uid
		}
	}
	return 0
}

func requireAuthenticatedUID(ctx context.Context) (int64, error) {
	uid := getUIDFromContext(ctx)
	if uid <= 0 {
		return 0, fmt.Errorf("unauthorized: missing authenticated user context")
	}
	return uid, nil
}

func getClientInfoFromContext(ctx context.Context) (string, string, string) {
	var cType, cName, cVer string
	if val := ctx.Value("client_type"); val != nil {
		cType, _ = val.(string)
	}
	if val := ctx.Value("client_name"); val != nil {
		cName, _ = val.(string)
	}
	if val := ctx.Value("client_version"); val != nil {
		cVer, _ = val.(string)
	}
	return cType, cName, cVer
}

func getDefaultVaultName(ctx context.Context, appContainer *app.App) string {
	// 1. From context (Header X-Default-Vault-Name)
	if val := ctx.Value("default_vault_name"); val != nil {
		if name, ok := val.(string); ok && name != "" {
			return name
		}
	}

	uid := getUIDFromContext(ctx)
	if uid <= 0 {
		return ""
	}

	allowedVaults, _ := ctx.Value("vaults").(string)

	// 2. From user's vault list, filtered by token's vaults allowlist when restricted
	vaults, err := appContainer.VaultService.List(ctx, uid)
	if err == nil && len(vaults) > 0 {
		if allowedVaults != "" {
			for _, v := range vaults {
				if util.VerifyVaultAccess(allowedVaults, v.Name) {
					return v.Name
				}
			}
		} else {
			return vaults[0].Name
		}
	}

	if allowedVaults != "" {
		for _, part := range strings.Split(allowedVaults, ",") {
			if name := strings.TrimSpace(part); name != "" {
				return name
			}
		}
	}

	return "Default"
}

func getArgs(req mcp.CallToolRequest) map[string]interface{} {
	if req.Params.Arguments != nil {
		if args, ok := req.Params.Arguments.(map[string]interface{}); ok {
			return args
		}
	}
	return make(map[string]interface{})
}

func checkPermission(ctx context.Context, function string) error {
	return checkPermissionAny(ctx, function)
}

func checkPermissionAny(ctx context.Context, functions ...string) error {
	scope, _ := ctx.Value("scope").(string)
	cType, _, _ := getClientInfoFromContext(ctx)
	for _, fn := range functions {
		if pkgapp.VerifyPermissions(scope, "mcp", cType, fn) {
			return nil
		}
	}
	return fmt.Errorf("permission denied: %s", strings.Join(functions, " or "))
}

// resolveMCPPageParams extracts optional 1-based page (default 1) and pageSize (default 100, capped by MaxPageSize).
func resolveMCPPageParams(args map[string]interface{}, cfg *app.AppConfig) (int, int) {
	page := int(getInt64Arg(args, "page"))
	if page <= 0 {
		page = 1
	}

	maxPageSize := pkgapp.DefaultPaginationConfig.MaxPageSize
	if cfg != nil && cfg.App.MaxPageSize > 0 {
		maxPageSize = cfg.App.MaxPageSize
	}
	if maxPageSize <= 0 {
		maxPageSize = 100
	}

	pageSize := int(getInt64Arg(args, "pageSize"))
	if pageSize <= 0 {
		pageSize = 100
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	return page, pageSize
}

// mcpListSummary builds the human/LLM-friendly header line for note_list and file_list,
// showing item range ("items X-Y of Z total") and pagination guidance when more pages exist (PR #510).
func mcpListSummary(kind string, page, pageSize, returned int, total int64, hasMore bool) string {
	if returned == 0 {
		return fmt.Sprintf("Found 0 %s on page %d (total: %d, page: %d, pageSize: %d, hasMore: %t).\n", kind, page, total, page, pageSize, hasMore)
	}
	first := int64(page-1)*int64(pageSize) + 1
	last := first + int64(returned) - 1
	s := fmt.Sprintf("Found %d %s (items %d-%d of %d total; total: %d, page: %d, pageSize: %d, hasMore: %t):\n", returned, kind, first, last, total, total, page, pageSize, hasMore)
	if hasMore {
		s += fmt.Sprintf("More results available: call again with page=%d.\n", page+1)
	}
	return s
}

// checkVaultAccess verifies whether the target vault is permitted by the token's vault allowlist.
// If the token has no vault restriction (vaults == ""), all vaults are allowed.
// checkVaultAccess 验证目标笔记库是否在 token 的允许列表中。
// 如果 token 没有配置 vault 限制（vaults 为空），则允许访问所有库。
func checkVaultAccess(ctx context.Context, vault string) error {
	allowedVaults, _ := ctx.Value("vaults").(string)
	if allowedVaults == "" {
		return nil
	}
	if !util.VerifyVaultAccess(allowedVaults, vault) {
		return fmt.Errorf("vault access restricted: %s", vault)
	}
	return nil
}

func NewMCPServer(appContainer *app.App, wss *pkgapp.WebsocketServer) *mcpsrv.MCPServer {
	// Create MCP server
	srv := mcpsrv.NewMCPServer(
		"fast-note-sync-service",
		appContainer.Version().Version,
	)

	// Note Tools
	registerNoteTools(srv, appContainer, wss)

	// File Tools
	registerFileTools(srv, appContainer, wss)

	// Folder Tools
	registerFolderTools(srv, appContainer, wss)

	// Vault Tools
	registerVaultTools(srv, appContainer)

	return srv
}
