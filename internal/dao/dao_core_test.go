package dao

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupCoreDaoTestEnv(t *testing.T) (*Dao, *gorm.DB, func()) {
	t.Helper()
	tempDir, err := os.MkdirTemp("", "fast-note-sync-dao-core-test-*")
	require.NoError(t, err)

	origWd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tempDir))
	require.NoError(t, os.MkdirAll(filepath.Join("storage", "database"), 0755))

	dbPath := filepath.Join("storage", "database", "db.sqlite3")
	mainDB, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	require.NoError(t, err)

	dbCfg := &config.DatabaseConfig{
		Type:             "sqlite",
		Path:             dbPath,
		EnableWriteQueue: util.Ptr(false),
	}
	bleveDisabled := false
	daoInst := New(mainDB, context.Background(),
		WithConfig(dbCfg),
		WithUserDatabaseConfig(dbCfg),
		WithLogger(zap.NewNop()),
		WithBleveManager(NewBleveManager(&bleveDisabled, nil, zap.NewNop())),
	)

	cleanup := func() {
		_ = daoInst.CloseAll()
		_ = os.Chdir(origWd)
		_ = os.RemoveAll(tempDir)
	}
	return daoInst, mainDB, cleanup
}

// TestModelAutoMigrate_UserOIDCIdentity verifies Issue #401 / PR #516:
// model.AutoMigrate(db, "UserOIDCIdentity") creates the user_oidc_identity table
// and OIDCIdentityRepository can persist and read bindings.
func TestModelAutoMigrate_UserOIDCIdentity(t *testing.T) {
	daoInst, mainDB, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	require.NoError(t, model.AutoMigrate(mainDB, "UserOIDCIdentity"))
	require.True(t, mainDB.Migrator().HasTable(model.TableNameUserOIDCIdentity))

	repo := NewOIDCIdentityRepository(daoInst)
	created, err := repo.Create(context.Background(), &domain.OIDCIdentity{
		UID:      42,
		Issuer:   "https://accounts.example.com",
		Subject:  "sub-12345",
		Email:    "oidc@example.com",
		Username: "oidcuser",
	})
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, int64(42), created.UID)

	got, err := repo.GetByIssuerSubject(context.Background(), "https://accounts.example.com", "sub-12345")
	require.NoError(t, err)
	assert.Equal(t, created.ID, got.ID)
	assert.Equal(t, "oidc@example.com", got.Email)
}

// TestDao_GetOrCreateDB_ConcurrentNoRace verifies atomic lastUsed prevents data races
// when multiple goroutines call GetOrCreateDB concurrently under RLock.
func TestDao_GetOrCreateDB_ConcurrentNoRace(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	const goroutines = 32
	const iters = 30
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				key := "user_1"
				if (id+i)%3 == 0 {
					key = "user_2"
				}
				db := daoInst.GetOrCreateDB(key)
				assert.NotNil(t, db)
			}
		}(g)
	}
	wg.Wait()
}

// TestDao_InitSchema_WaitsForInitCompletion verifies that concurrent callers
// to InitSchema all block until the single initialization callback completes.
func TestDao_InitSchema_WaitsForInitCompletion(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	var initCalls atomic.Int32
	var initCompleted atomic.Bool

	const callers = 24
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(callers)

	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			<-startCh
			err := daoInst.initSchema("once_test#vault", func() error {
				initCalls.Add(1)
				time.Sleep(40 * time.Millisecond)
				if err := model.AutoMigrate(daoInst.ResolveDB("user_vault_99"), "Vault"); err != nil {
					return err
				}
				initCompleted.Store(true)
				return nil
			})
			assert.NoError(t, err)
			assert.True(t, initCompleted.Load(), "caller must not return before init finishes")
		}()
	}

	close(startCh)
	wg.Wait()
	assert.Equal(t, int32(1), initCalls.Load(), "init callback must run exactly once")
}

// TestDao_CloseAll_ClosesUserAndMainDBs verifies CloseAll clears KeyDb and closes both
// tenant connections and the main DB connection.
func TestDao_CloseAll_ClosesUserAndMainDBs(t *testing.T) {
	daoInst, mainDB, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	db1 := daoInst.GetOrCreateDB("user_10")
	db2 := daoInst.GetOrCreateDB("user_20")
	require.NotNil(t, db1)
	require.NotNil(t, db2)

	sql1, err := db1.DB()
	require.NoError(t, err)
	sql2, err := db2.DB()
	require.NoError(t, err)
	sqlMain, err := mainDB.DB()
	require.NoError(t, err)

	require.NoError(t, daoInst.CloseAll())

	daoInst.mu.RLock()
	remaining := len(daoInst.KeyDb)
	daoInst.mu.RUnlock()
	assert.Equal(t, 0, remaining)

	assert.Error(t, sql1.Ping(), "tenant db1 should be closed")
	assert.Error(t, sql2.Ping(), "tenant db2 should be closed")
	assert.Error(t, sqlMain.Ping(), "main db should be closed")
}

// TestDao_EnsureSchemaAndDB_ValidatesIdentifiersAndFallbackConfig verifies Issue #408:
// ensurePostgresSchema / ensureMysqlDatabase use the resolved config (not d.userConfig)
// and strictly validate schema/db names against ^[a-zA-Z0-9_]+$.
func TestDao_EnsureSchemaAndDB_ValidatesIdentifiersAndFallbackConfig(t *testing.T) {
	// Main DB is postgres, userConfig is nil (fallback mode)
	pgCfg := &config.DatabaseConfig{Type: "postgres", Host: "127.0.0.1", Port: 1}
	dPG := New(nil, context.Background(), WithConfig(pgCfg), WithLogger(zap.NewNop()))

	resolvedPG := dPG.resolveConfig("user_vault_1")
	assert.Equal(t, "postgres", resolvedPG.Type)

	err := dPG.ensurePostgresSchema(resolvedPG, "user_1; DROP TABLE users;--")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid postgres schema name")

	err = dPG.ensurePostgresSchema(resolvedPG, "bad-name")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid postgres schema name")

	// Main DB is mysql, userConfig is nil (fallback mode)
	mysqlCfg := &config.DatabaseConfig{Type: "mysql", Host: "127.0.0.1", Port: 1}
	dMySQL := New(nil, context.Background(), WithConfig(mysqlCfg), WithLogger(zap.NewNop()))

	resolvedMySQL := dMySQL.resolveConfig("user_vault_1")
	assert.Equal(t, "mysql", resolvedMySQL.Type)

	err = dMySQL.ensureMysqlDatabase(resolvedMySQL, "user_1; DROP DATABASE x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid mysql database name")

	err = dMySQL.ensureMysqlDatabase(resolvedMySQL, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid mysql database name")
}

// TestDao_SaveContentToFile_AtomicWrite verifies SaveContentToFile writes atomically
// without leaving temp files behind and handles overwrites safely.
func TestDao_SaveContentToFile_AtomicWrite(t *testing.T) {
	daoInst, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()

	folder := daoInst.GetNoteFolderPath(1, 100)
	require.NoError(t, daoInst.SaveContentToFile(folder, "content.txt", "version-1"))

	got, exists, err := daoInst.LoadContentFromFile(folder, "content.txt")
	require.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, "version-1", got)

	require.NoError(t, daoInst.SaveContentToFile(folder, "content.txt", "version-2-updated"))
	got, exists, err = daoInst.LoadContentFromFile(folder, "content.txt")
	require.NoError(t, err)
	assert.True(t, exists)
	assert.Equal(t, "version-2-updated", got)

	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary files should remain after atomic SaveContentToFile")
	assert.Equal(t, "content.txt", entries[0].Name())
}

func TestDeferredStatsDoNotOpenUserDBAfterCancellation(t *testing.T) {
	t.Chdir(t.TempDir())
	lifetime, cancel := context.WithCancel(t.Context())
	d := New(nil, lifetime)
	cancel()
	_, err := NewNoteRepository(d).CountSizeSum(context.Background(), 9, 83)
	require.ErrorIs(t, err, context.Canceled)
	_, err = NewFileRepository(d).CountSizeSum(context.Background(), 9, 83)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, d.KeyDb)
}

// Simulate a failed DDL statement without closing the shared connection.
// Both the generated repository and the raw heads query must report the
// migration failure. Removing the obstacle must suffice to retry in-process.
func TestDao_SchemaFailureIsLocalAndRetryable(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	db := d.ResolveDB("user_setting_71")
	require.NoError(t, db.Exec("CREATE VIEW setting AS SELECT 3 AS id").Error)
	repo := NewSettingRepository(d)
	ctx := context.Background()
	_, err := repo.GetByID(ctx, 3, 71)
	require.ErrorContains(t, err, "initialize Setting (user_setting_71)")
	_, err = d.GetResourceHeads(ctx, 71, 7, "setting", []string{"test.json"})
	require.ErrorContains(t, err, "initialize Setting (user_setting_71)")
	require.NoError(t, db.Error)
	heads, err := d.GetResourceHeads(ctx, 72, 7, "setting", []string{"test.json"})
	require.NoError(t, err)
	require.Equal(t, "absent", heads[0].Revision)
	require.NoError(t, db.Exec("DROP VIEW setting").Error)
	heads, err = d.GetResourceHeads(ctx, 71, 7, "setting", []string{"test.json"})
	require.NoError(t, err)
	require.Equal(t, "absent", heads[0].Revision)
	_, err = repo.GetByID(ctx, 3, 71)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}
