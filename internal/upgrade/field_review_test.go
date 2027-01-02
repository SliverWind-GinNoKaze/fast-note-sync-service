package upgrade

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

func fieldReviewFixture(t *testing.T) (*MigrationManager, *gorm.DB) {
	t.Helper()
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("config", 0700))
	require.NoError(t, os.WriteFile("config/lastVersion", []byte("3.10.302"), 0600))
	open := func(name string) *gorm.DB {
		db, err := gorm.Open(sqlite.Open(name), &gorm.Config{})
		require.NoError(t, err)
		sql, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = sql.Close() })
		return db
	}
	db := open("db.sqlite3")
	require.NoError(t, model.AutoMigrate(db, "User"))
	require.NoError(t, db.Create(&model.User{UID: 1, Username: "test", Email: "test@example.com"}).Error)
	notes := open("db_user_1.sqlite3")
	require.NoError(t, notes.Exec(`CREATE TABLE note (id integer primary key, vault_id integer NOT NULL, path text, content text, unused text, previous text)`).Error)
	require.NoError(t, notes.Exec(`INSERT INTO note (id,vault_id,path,content,previous) VALUES (1,3,'a.md','preserve','keep')`).Error)
	cfg := &config.DatabaseConfig{Type: "sqlite", Path: "db.sqlite3", EnableWriteQueue: util.Ptr(false)}
	mgr := NewMigrationManager(db, zap.NewNop(), "4.0.0", cfg, cfg)
	require.NoError(t, mgr.Run(context.Background()))
	return mgr, notes
}

func TestReviewFieldsConsent(t *testing.T) {
	for _, answer := range []string{"\n", "YES", "YES\n"} {
		t.Run(answer, func(t *testing.T) {
			m, db := fieldReviewFixture(t)
			ctx := context.Background()
			require.True(t, db.Migrator().HasColumn(&model.Note{}, "unused"))
			require.NoError(t, m.Run(ctx))
			var out bytes.Buffer
			require.NoError(t, m.ReviewFields(ctx, strings.NewReader(answer), &out))
			require.Contains(t, out.String(), "如果换回旧版")
			require.NotContains(t, out.String(), "a.md")
			require.NotContains(t, out.String(), "preserve")
			approved := answer == "YES\n"
			require.Equal(t, !approved, db.Migrator().HasColumn(&model.Note{}, "unused"))
			var row struct{ PathHash, Previous, Content string }
			require.NoError(t, db.Raw("SELECT path_hash,previous,content FROM note").Scan(&row).Error)
			require.Equal(t, "keep", row.Previous)
			require.Equal(t, "preserve", row.Content)
			files, err := filepath.Glob("config/backup-*/*.sqlite3")
			require.NoError(t, err)
			if approved {
				require.Equal(t, util.EncodeHash32("a.md"), row.PathHash)
				require.Len(t, files, 1)
				backup, err := gorm.Open(sqlite.Open(files[0]), &gorm.Config{})
				require.NoError(t, err)
				require.True(t, backup.Migrator().HasColumn(&model.Note{}, "unused"))
				sql, _ := backup.DB()
				_ = sql.Close()
			} else {
				require.Empty(t, row.PathHash)
				require.Empty(t, files)
			}
			if answer != "YES" {
				out.Reset()
				require.NoError(t, m.ReviewFields(ctx, strings.NewReader("YES\n"), &out))
				require.Contains(t, out.String(), "无需重复")
				require.Equal(t, !approved, db.Migrator().HasColumn(&model.Note{}, "unused"))
			}
		})
	}
}

func TestReviewFieldsOnlyApprovedAndStillEmpty(t *testing.T) {
	m, db := fieldReviewFixture(t)
	require.NoError(t, db.Exec("ALTER TABLE note ADD COLUMN newer TEXT").Error)
	require.NoError(t, db.Exec("UPDATE note SET path_hash='existing', unused='now used'").Error)
	require.NoError(t, m.ReviewFields(t.Context(), strings.NewReader("YES\n"), &bytes.Buffer{}))
	var existing string
	require.NoError(t, db.Raw("SELECT path_hash FROM note").Scan(&existing).Error)
	require.Equal(t, "existing", existing)
	for _, c := range []string{"newer", "unused", "previous"} {
		require.True(t, db.Migrator().HasColumn(&model.Note{}, c))
	}
}

func TestReviewFieldsNeverDropOnBackupFailureOrDowngrade(t *testing.T) {
	m, db := fieldReviewFixture(t)
	m.version = "3.10.302"
	require.Error(t, m.ReviewFields(t.Context(), strings.NewReader("YES\n"), &bytes.Buffer{}))
	m.version = "4.0.0"
	require.NoError(t, os.Rename("config", "moved"))
	require.Error(t, (fieldReview{UID: 1, Kind: "Note", Extra: []string{"unused"}}).apply(db, &model.Note{}, &bytes.Buffer{}))
	require.True(t, db.Migrator().HasColumn(&model.Note{}, "unused"))
}

func TestReviewFieldsRollsBackWholeTableOnDependency(t *testing.T) {
	m, db := fieldReviewFixture(t)
	require.NoError(t, db.Exec("CREATE INDEX custom_dependency ON note(unused)").Error)
	require.Error(t, m.ReviewFields(t.Context(), strings.NewReader("YES\n"), &bytes.Buffer{}))
	var row struct{ PathHash, Content string }
	require.NoError(t, db.Raw("SELECT path_hash,content FROM note").Scan(&row).Error)
	require.Empty(t, row.PathHash)
	require.Equal(t, "preserve", row.Content)
	require.True(t, db.Migrator().HasColumn(&model.Note{}, "unused"))
}

func TestReviewFieldsNormalSchemaAndNewInstall(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sql, _ := db.DB()
	defer sql.Close()
	for _, r := range reviewModels {
		for _, create := range []bool{false, true} {
			if create {
				require.NoError(t, db.AutoMigrate(r.model))
			}
			_, missing, extra, err := inspectFields(db, r.model)
			require.NoError(t, err)
			require.False(t, missing)
			require.Empty(t, extra)
		}
	}
}
