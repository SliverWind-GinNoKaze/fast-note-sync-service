package dao

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type headTestTable string

func (name headTestTable) TableName() string { return string(name) }

// Use dedicated test databases. The fixture creates and drops only its own
// uniquely named table. No application tables, tenant migrations or files.
func openHeadEngine(t testing.TB, dialect string) *gorm.DB {
	t.Helper()
	var driver gorm.Dialector
	switch dialect {
	case "sqlite":
		driver = sqlite.Open(":memory:")
	case "mysql":
		dsn := os.Getenv("FNS_TEST_MYSQL")
		if dsn == "" {
			t.Skip("set FNS_TEST_MYSQL to a scratch database DSN")
		}
		driver = mysql.Open(dsn)
	case "postgres":
		dsn := os.Getenv("FNS_TEST_POSTGRES")
		if dsn == "" {
			t.Skip("set FNS_TEST_POSTGRES to a scratch database DSN")
		}
		driver = postgres.Open(dsn)
	}
	db, err := gorm.Open(driver, &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	return db
}

func openHeadTestDB(t testing.TB, dialect string) (*gorm.DB, headTestTable) {
	t.Helper()
	db := openHeadEngine(t, dialect)
	name := fmt.Sprintf("fns_heads_%d", time.Now().UnixNano())
	collate := ""
	if dialect == "mysql" {
		collate = " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
	}
	require.NoError(t, db.Exec("CREATE TABLE "+name+" (id bigint primary key, vault_id bigint, path varchar(512)"+collate+", path_hash varchar(64), action varchar(32), updated_timestamp bigint, mtime bigint, ctime bigint, size bigint, content_hash varchar(64))").Error)
	t.Cleanup(func() { require.NoError(t, db.Exec("DROP TABLE "+name).Error) })
	for _, col := range []string{"path", "path_hash"} {
		require.NoError(t, db.Exec("CREATE INDEX "+name+"_"+col+" ON "+name+"(vault_id,"+col+")").Error)
	}
	return db, headTestTable(name)
}

func testHeads(paths []string) []domain.ResourceHead {
	heads := make([]domain.ResourceHead, len(paths))
	for i, p := range paths {
		heads[i] = domain.ResourceHead{Path: p, PathHash: util.EncodeHash32(p), Revision: "absent"}
	}
	return heads
}

// The compact comparison fixture below cannot detect invalid production DDL.
// Exercise the real models, including every composite folder index.
func TestResourceHeadsMySQLModels(t *testing.T) {
	db := openHeadEngine(t, "mysql")
	for _, tc := range []struct {
		kind  string
		model any
	}{
		{"note", &model.Note{}}, {"file", &model.File{}}, {"setting", &model.Setting{}}, {"folder", &model.Folder{}},
		{"link", &model.NoteLink{}}, {"token", &model.NoteFTSToken{}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			name := fmt.Sprintf("fns_model_%d", time.Now().UnixNano())
			require.NoError(t, db.Table(name).Set("gorm:table_options", "ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci").Migrator().CreateTable(tc.model))
			t.Cleanup(func() { require.NoError(t, db.Exec("DROP TABLE "+name).Error) })
			if tc.kind == "link" || tc.kind == "token" {
				return
			}

			prefix := strings.Repeat("长", 800)
			paths := []string{prefix + "A", prefix + "B", prefix + "C", prefix + "a"}
			for i, path := range paths[:2] {
				require.NoError(t, db.Table(name).Create(map[string]any{"id": i + 1, "vault_id": 7, "path": path, "path_hash": util.EncodeHash32(path), "action": "delete"}).Error)
			}
			// A second migration must preserve existing rows and full path lengths.
			require.NoError(t, db.Table(name).AutoMigrate(tc.model))
			heads := testHeads(paths)
			rows, err := lookupHeadRows(db, headTestTable(name), 7, tc.kind, heads)
			require.NoError(t, err)
			for i, path := range paths[:2] {
				require.NotNil(t, rows[i])
				require.Equal(t, path, rows[i].Path)
			}
			require.Nil(t, rows[2])
			require.Equal(t, "absent", heads[2].Revision)
			require.Nil(t, rows[3])
			require.Empty(t, heads[3].Revision, "a case-insensitive match with a different hash is ambiguous")
		})
	}
}

func TestResourceHeadsNativeCollation(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db, table := openHeadTestDB(t, dialect)
			paths := []string{"Café.md", "CAFE.md", "Café.md", "gone", "新建", "x'1", "missing", "duplicate", "wrong-hash", "collision"}
			for id, p := range []string{"Café.md", "gone", "新建", "x'1", "duplicate", "duplicate", "wrong-hash", "Café.md"} {
				key, action, vault := p, "modify", 7
				if p == "wrong-hash" {
					key = "collision"
				}
				if p == "gone" {
					action = "delete"
				}
				if id == 7 {
					vault = 8
				}
				require.NoError(t, db.Exec("INSERT INTO "+table.TableName()+" VALUES (?,?,?,?,?,30,20,10,4,'hash')", id+1, vault, p, util.EncodeHash32(key), action).Error)
			}
			for len(paths) < domain.MaxResourceHeadsBatch {
				paths = append(paths, fmt.Sprintf("other-%d", len(paths)))
			}
			queries := 0
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register("count:heads", func(*gorm.DB) { queries++ }))
			for _, kind := range []string{"note", "file", "setting", "folder"} {
				heads := testHeads(paths)
				queries = 0
				rows, err := lookupHeadRows(db, table, 7, kind, heads)
				require.NoError(t, err)
				require.Equal(t, 1, queries)
				require.Equal(t, "delete", rows[3].Action)
				require.Equal(t, rows[0], rows[2])
				require.NotNil(t, rows[0])
				require.Nil(t, rows[1])
				if dialect == "mysql" {
					require.Empty(t, heads[1].Revision)
				} else {
					require.Equal(t, "absent", heads[1].Revision)
				}
				for _, idx := range []int{7, 8, 9} {
					require.Empty(t, heads[idx].Revision)
				}
				for i, p := range paths {
					one := testHeads([]string{p})
					want, err := lookupHeadRows(db, table, 7, kind, one)
					require.NoError(t, err)
					require.Equal(t, one[0], heads[i], p)
					require.Equal(t, want[0], rows[i], p)
				}
			}
			// Too many rows for one input: never infer absence from a partial batch.
			for id := 10; id < 16; id++ {
				require.NoError(t, db.Exec("INSERT INTO "+table.TableName()+" VALUES (?,7,'duplicate',?,'delete',30,20,10,4,'hash')", id, util.EncodeHash32("duplicate")).Error)
			}
			heads := testHeads([]string{"duplicate", "新建"})
			queries = 0
			rows, err := lookupHeadRows(db, table, 7, "note", heads)
			require.NoError(t, err)
			require.Equal(t, 3, queries)
			require.Empty(t, heads[0].Revision)
			require.Nil(t, rows[0])
			require.NotNil(t, rows[1])
			require.Equal(t, "新建", rows[1].Path)
		})
	}
}

func BenchmarkHeadRows(b *testing.B) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		b.Run(dialect, func(b *testing.B) {
			db, table := openHeadTestDB(b, dialect)
			for start := 0; start < 4000; start += 100 {
				rows := make([]map[string]any, 100)
				for i := range rows {
					path := fmt.Sprintf("notes/%d.md", start+i)
					rows[i] = map[string]any{"id": start + i + 1, "vault_id": 7, "path": path, "path_hash": util.EncodeHash32(path), "action": "modify"}
				}
				require.NoError(b, db.Table(table.TableName()).Create(&rows).Error)
			}
			analyze := "ANALYZE "
			if dialect == "mysql" {
				analyze += "TABLE "
			}
			require.NoError(b, db.Exec(analyze+table.TableName()).Error)
			for _, n := range []int{1, 32, 100, domain.MaxResourceHeadsBatch} {
				paths := make([]string, n)
				for i := range paths {
					paths[i] = fmt.Sprintf("notes/%d.md", (i*83)%5000)
				}
				for _, mode := range []string{"single", "batch"} {
					if n == 1 && mode == "batch" {
						continue
					}
					b.Run(fmt.Sprintf("%d/%s", n, mode), func(b *testing.B) {
						heads := testHeads(paths)
						for b.Loop() {
							if mode == "single" {
								for i := range heads {
									if _, err := lookupHeadRows(db, table, 7, "note", heads[i:i+1]); err != nil {
										b.Fatal(err)
									}
								}
							} else if _, err := lookupHeadRows(db, table, 7, "note", heads); err != nil {
								b.Fatal(err)
							}
						}
					})
				}
			}
		})
	}
}

func TestSettingLookupIndexes(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := openHeadEngine(t, dialect)
			name := fmt.Sprintf("fns_setting_%d", time.Now().UnixNano())
			require.NoError(t, db.Table(name).Migrator().CreateTable(&model.Setting{}))
			t.Cleanup(func() { require.NoError(t, db.Exec("DROP TABLE "+name).Error) })
			for _, field := range []string{"path", "path_hash"} {
				require.True(t, db.Table(name).Migrator().HasIndex(&model.Setting{}, "idx_setting_vault_"+field))
			}
			for _, vault := range []int64{7, 8} {
				require.NoError(t, db.Table(name).Create(&model.Setting{VaultID: vault, Path: "x.json", PathHash: util.EncodeHash32("x.json")}).Error)
			}
			for _, paths := range [][]string{{"x.json"}, {"x.json", "other.json"}} {
				rows, err := lookupHeadRows(db, headTestTable(name), 7, "setting", testHeads(paths))
				require.NoError(t, err)
				require.NotNil(t, rows[0])
				require.Equal(t, "x.json", rows[0].Path)
			}
		})
	}
}
