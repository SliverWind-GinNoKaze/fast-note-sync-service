package dao

import (
	"context"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestLatestOriginsIsolatedByVaultAndKind(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	repo := NewSyncLogRepository(d)
	ctx := context.Background()
	for _, row := range []struct {
		vault  int64
		kind   domain.SyncLogType
		name   string
		status int
	}{
		{1, "note", "old", 1}, {1, "note", "Debian Linux", 1}, {1, "note", "failed", 2}, {2, "note", "private", 1}, {1, "file", "wrong resource", 1},
	} {
		require.NoError(t, repo.Create(ctx, &domain.SyncLog{UID: 1, VaultID: row.vault, Type: row.kind, Action: "modify", Path: "a.md", PathHash: "7", ClientName: row.name, Status: row.status}, 1))
	}
	reader := repo.(domain.SyncOriginReader)
	rows, err := reader.LatestOrigins(ctx, 1, 1, "note", []string{"7"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "Debian Linux", rows[0].ClientName)
	rows, err = reader.LatestOrigins(ctx, 1, 1, "note", []string{"8"})
	require.NoError(t, err)
	require.Empty(t, rows)
}
