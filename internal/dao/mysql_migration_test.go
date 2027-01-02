package dao

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Never run migration tests against application table names, even in a test DB.
func newMySQLMigrationTable(t *testing.T, db *gorm.DB, key string) *gorm.DB {
	t.Helper()
	name := fmt.Sprintf("fns_migration_%d", time.Now().UnixNano())
	table := db.Table(name).Set("gorm:table_options", "ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci").Session(&gorm.Session{})
	require.NoError(t, model.AutoMigrate(table, key))
	t.Cleanup(func() { require.NoError(t, db.Exec("DROP TABLE "+name).Error) })
	return table
}

func TestMySQLTextMigration(t *testing.T) {
	db := openHeadEngine(t, "mysql")
	for _, tc := range []struct{ key, column string }{
		{"BackupConfig", "storage_ids"}, {"BackupHistory", "password"},
		{"GitSyncConfig", "config_sync_rules"}, {"GitSyncHistory", "message"},
		{"SyncLog", "message"}, {"UserShare", "res"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			table := newMySQLMigrationTable(t, db, tc.key)
			value := strings.Repeat("长🌟", 1500)
			require.NoError(t, table.Create(map[string]any{"id": 1, tc.column: value}).Error)
			if tc.key == "SyncLog" {
				require.NoError(t, table.Create(&model.SyncLog{ID: 2}).Error)
				var count int64
				require.NoError(t, table.Where("id = 2 AND message = ''").Count(&count).Error)
				require.EqualValues(t, 1, count)
			}
			require.NoError(t, model.AutoMigrate(table, tc.key))
			var saved string
			require.NoError(t, table.Select(tc.column).Where("id = 1").Row().Scan(&saved))
			require.Equal(t, value, saved)
		})
	}
}

func TestMySQLOIDCIdentityMigration(t *testing.T) {
	db := openHeadEngine(t, "mysql")
	table := newMySQLMigrationTable(t, db, "UserOIDCIdentity")
	prefix := strings.Repeat("🌟", 511)
	pairs := [][2]string{
		{prefix + "A", prefix + "B"}, {prefix + "a", prefix + "B"}, {prefix + "A", prefix + "b"},
		{"a:b", "c"}, {"a", "b:c"},
	}
	for i, pair := range pairs {
		require.NoError(t, table.Create(&model.UserOIDCIdentity{UID: int64(i + 1), Issuer: pair[0], Subject: pair[1]}).Error)
	}
	require.NoError(t, model.AutoMigrate(table, "UserOIDCIdentity"))
	for i, pair := range pairs {
		var identity model.UserOIDCIdentity
		require.NoError(t, table.Where("issuer = ? AND subject = ?", pair[0], pair[1]).First(&identity).Error)
		require.EqualValues(t, i+1, identity.UID)
		dup := &model.UserOIDCIdentity{UID: 100, Issuer: pair[0], Subject: pair[1]}
		require.ErrorContains(t, table.Create(dup).Error, "1062")
	}

	// Concurrent first logins must never create two bindings for one subject.
	start := make(chan struct{})
	results := make(chan error, 2)
	for uid := int64(7); uid <= 8; uid++ {
		go func() {
			<-start
			results <- table.Create(&model.UserOIDCIdentity{UID: uid, Issuer: "example", Subject: "same"}).Error
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorContains(t, second, "1062")
}

// A pre-existing native key can be valid because its columns are narrower.
// Rebuilding it with two 512-character columns would fail (or change equality).
func TestMySQLOIDCLegacyKeyMigration(t *testing.T) {
	db := openHeadEngine(t, "mysql")
	name := fmt.Sprintf("fns_oidc_legacy_%d", time.Now().UnixNano())
	require.NoError(t, db.Exec("CREATE TABLE "+name+` (
		id bigint AUTO_INCREMENT PRIMARY KEY, uid bigint NOT NULL,
		issuer varchar(191) NOT NULL, subject varchar(191) NOT NULL,
		UNIQUE KEY idx_user_oidc_identity_issuer_subject (issuer, subject)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`).Error)
	t.Cleanup(func() { require.NoError(t, db.Exec("DROP TABLE "+name).Error) })
	table := db.Table(name).Session(&gorm.Session{})
	require.NoError(t, table.Create(map[string]any{"uid": 7, "issuer": "Provider", "subject": "Account"}).Error)
	for range 2 {
		require.NoError(t, model.AutoMigrate(table, "UserOIDCIdentity"))
	}
	var identity model.UserOIDCIdentity
	require.NoError(t, table.Where("issuer = ? AND subject = ?", "provider", "account").First(&identity).Error)
	require.EqualValues(t, 7, identity.UID)
	require.Equal(t, "Account", identity.Subject)
	require.ErrorContains(t, table.Create(&model.UserOIDCIdentity{UID: 8, Issuer: "provider", Subject: "account"}).Error, "1062")
}
