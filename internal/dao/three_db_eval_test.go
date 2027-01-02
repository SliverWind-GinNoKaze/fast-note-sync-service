package dao

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// The test account has privileges on one MySQL database. Scope even the
// identifiers quoted by GetResourceHeads' raw UNION queries to this tenant.
type evalMySQL struct {
	*mysql.Dialector
	prefix string
}

func (m evalMySQL) QuoteTo(w clause.Writer, name string) {
	switch name {
	case "setting", "note", "file", "folder":
		name = m.prefix + name
	}
	m.Dialector.QuoteTo(w, name)
}

func evalDAO(t testing.TB, dialect string, tenants int64) *Dao {
	t.Helper()
	cfg := &config.DatabaseConfig{Type: dialect, Path: filepath.Join(t.TempDir(), "eval.db")}
	d := New(nil, t.Context(), WithConfig(cfg))
	if dialect == "sqlite" {
		t.Cleanup(func() { require.NoError(t, d.CloseAll()) })
		return d
	}
	env := "FNS_TEST_PG_DSN"
	if dialect == "mysql" {
		env = "FNS_TEST_MYSQL_DSN"
	}
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip("set " + env + " to enable")
	}
	// Migrate the four scoped models explicitly, without lazy FTS setup.
	cfg.AutoMigrate = util.Ptr(false)
	for uid := int64(1); uid <= tenants; uid++ {
		ns := fmt.Sprintf("fns_eval_%d_%d", time.Now().UnixNano(), uid)
		var driver gorm.Dialector
		if dialect == "postgres" {
			c, err := pgx.ParseConfig(dsn)
			require.NoError(t, err)
			c.RuntimeParams["search_path"] = ns
			driver = postgres.New(postgres.Config{Conn: stdlib.OpenDB(*c)})
		} else {
			driver = evalMySQL{mysql.Open(dsn).(*mysql.Dialector), ns + "_"}
		}
		db, err := gorm.Open(driver, &gorm.Config{Logger: logger.Default.LogMode(logger.Error)})
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, pool.Close()) })
		if dialect == "mysql" {
			pool.SetMaxOpenConns(1) // Keep the statistics setting on the same session.
		} else {
			require.NoError(t, db.Exec("CREATE SCHEMA "+ns).Error)
			t.Cleanup(func() { require.NoError(t, db.Exec("DROP SCHEMA "+ns+" CASCADE").Error) })
		}
		for _, name := range []string{"Setting", "Note", "File", "Folder"} {
			scoped := db
			if dialect == "mysql" {
				table := ns + "_" + strings.ToLower(name)
				scoped = db.Table(table).Set("gorm:table_options", "ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci").Session(&gorm.Session{})
				t.Cleanup(func() { require.NoError(t, db.Exec("DROP TABLE IF EXISTS "+table).Error) })
			}
			d.KeyDb[d.getModelDBKey(uid, name)] = &dbEntry{db: scoped}
		}
	}
	return d
}

func TestThreeDBEval(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			d := evalDAO(t, dialect, 2)
			for _, name := range []string{"Setting", "Note", "File", "Folder"} {
				t.Run(name, func(t *testing.T) {
					kind := strings.ToLower(name)
					// Exercise literal array syntax, a hash-only collision, and
					// a repeated input in the last slot of a full wire batch.
					const special = `路径/{"a,b",NULL,'?'}`
					require.Equal(t, util.EncodeHash32("Aa"), util.EncodeHash32("BB"))
					for _, uid := range []int64{1, 2} {
						db := d.UpgradeResourceDB(uid, name)
						require.NotNil(t, db)
						require.NoError(t, model.AutoMigrate(db, name))
						for i, p := range []string{"同步", "gone", "同步", "dup", "dup", special, "Aa"} {
							vault, action := 7, "delete"
							if i == 0 {
								action = "modify"
							}
							if i == 2 {
								vault = 8
							}
							row := map[string]any{"id": i + 1, "vault_id": vault, "path": p, "path_hash": util.EncodeHash32(p), "action": action, "updated_timestamp": uid * 10}
							require.NoError(t, db.Table(kind).Create(row).Error)
						}
						switch kind {
						case "setting":
							require.NoError(t, d.SaveContentToFile(d.GetSettingFolderPath(uid, 1), "content.txt", kind))
						case "note":
							require.NoError(t, d.SaveContentToFile(d.GetNoteFolderPath(uid, 1), "content.txt", kind))
						case "file":
							require.NoError(t, d.SaveContentToFile(d.GetFileFolderPath(uid, 1), "file.dat", kind))
						}
						require.NoError(t, model.AutoMigrate(db, name))
					}
					for _, uid := range []int64{1, 2} {
						paths := []string{"同步", "gone", "missing", "dup", special, "BB", "Aa"}
						for len(paths) < domain.MaxResourceHeadsBatch-1 {
							paths = append(paths, fmt.Sprintf("empty-%d", len(paths)))
						}
						paths = append(paths, "同步")
						heads, err := d.GetResourceHeads(t.Context(), uid, 7, kind, paths)
						require.NoError(t, err)
						body := kind
						if kind == "folder" {
							body = ""
						}
						rev, err := domain.ReadNoteRevision(uid*10, 0, strings.NewReader(body))
						require.NoError(t, err)
						want := testHeads(paths)
						want[0].Exists, want[0].Revision, want[0].LastTime = true, rev, uid*10
						for _, i := range []int{1, 4, 6} {
							want[i].Deleted, want[i].Revision, want[i].LastTime = true, domain.TombstoneRevision(uid*10), uid*10
						}
						want[3].Revision, want[5].Revision = "", ""
						want[len(want)-1] = want[0]
						require.Equal(t, want, heads)
						for i, p := range paths[:7] {
							one, err := d.GetResourceHeads(t.Context(), uid, 7, kind, []string{p})
							require.NoError(t, err)
							require.Equal(t, want[i:i+1], one)
						}
					}
				})
			}
		})
	}
}

// Measure allocated table and index bytes separately, before any timed writes.
func evalSpace(b *testing.B, db *gorm.DB) (data, index int64) {
	b.Helper()
	var q string
	switch db.Name() {
	case "sqlite":
		q = `SELECT sum(pgsize) FILTER (WHERE name='setting'), sum(pgsize) FILTER (WHERE name LIKE 'idx_setting_%') FROM dbstat`
	case "postgres":
		q = "SELECT pg_relation_size('setting'), pg_indexes_size('setting')"
	case "mysql":
		require.NoError(b, db.Exec("SET SESSION information_schema_stats_expiry=0").Error)
		require.NoError(b, db.Exec("ANALYZE TABLE "+db.Statement.Table).Error)
		q = "SELECT data_length,index_length FROM information_schema.tables WHERE table_schema=database() AND table_name=?"
		require.NoError(b, db.Raw(q, db.Statement.Table).Row().Scan(&data, &index))
		return
	}
	require.NoError(b, db.Raw(q).Row().Scan(&data, &index))
	return
}

func evalSetting(i int) model.Setting {
	p := fmt.Sprintf("plugins/%05d/settings.json", i)
	return model.Setting{VaultID: 7, Path: p, PathHash: util.EncodeHash32(p), Action: "modify", UpdatedTimestamp: 30}
}

// Replay actual SQL and bound parameters, including the single-key OR and
// the batch UNION. Do not force a plan or interpolate the values as literals.
func evalPlans(b *testing.B, d *Dao, uid int64, db *gorm.DB) {
	b.Helper()
	require.NoError(b, db.Exec("ANALYZE setting, note").Error)
	var label string
	require.NoError(b, db.Callback().Query().After("gorm:query").Register("eval:plan", func(tx *gorm.DB) {
		stmt := tx.Statement
		rows, err := db.ConnPool.QueryContext(b.Context(), "EXPLAIN (ANALYZE, BUFFERS) "+stmt.SQL.String(), stmt.Vars...)
		require.NoError(b, err)
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var line string
			require.NoError(b, rows.Scan(&line))
			fmt.Fprintln(&plan, line)
		}
		require.NoError(b, rows.Err())
		b.Logf("%s\n%s", label, plan.String())
	}))
	defer db.Callback().Query().Remove("eval:plan")
	for _, kind := range []string{"setting", "note"} {
		for _, n := range []int{1, 32, domain.MaxResourceHeadsBatch} {
			paths := make([]string, n)
			for i := range paths {
				paths[i] = evalSetting(i * 47).Path
			}
			label = fmt.Sprintf("%s heads[%d]", kind, n)
			heads, err := d.GetResourceHeads(b.Context(), uid, 7, kind, paths)
			require.NoError(b, err)
			for _, h := range heads {
				require.EqualValues(b, 30, h.LastTime)
			}
		}
	}
	s := evalSetting(9876)
	label = "setting path"
	var hit model.Setting
	require.NoError(b, db.Where("vault_id = ? AND path = ?", s.VaultID, s.Path).First(&hit).Error)
	require.NoError(b, d.SaveContentToFile(d.GetSettingFolderPath(uid, hit.ID), "content.txt", "data"))
	label = "setting path_hash"
	got, err := NewSettingRepository(d).GetByPathHash(b.Context(), s.PathHash, s.VaultID, uid)
	require.NoError(b, err)
	require.Equal(b, hit.ID, got.ID)
}

func evalOldIndexes(b *testing.B, db *gorm.DB) {
	b.Helper()
	m := db.Migrator()
	for _, col := range []string{"path", "path_hash"} {
		require.NoError(b, m.DropIndex(&model.Setting{}, "idx_setting_vault_"+col))
		key := col
		if db.Name() == "mysql" {
			key += "(191)"
		}
		require.NoError(b, db.Exec("CREATE INDEX idx_setting_id_"+col+" ON "+db.Statement.Quote("setting")+" (id,"+key+")").Error)
	}
}

func evalSeed(b *testing.B, db, note *gorm.DB) {
	b.Helper()
	evalOldIndexes(b, db)
	settings := make([]model.Setting, 10000)
	notes := make([]model.Note, len(settings))
	for i := range settings {
		s := evalSetting(i)
		settings[i] = s
		notes[i] = model.Note{VaultID: 7, Path: s.Path, PathHash: s.PathHash, Action: s.Action, UpdatedTimestamp: s.UpdatedTimestamp}
	}
	require.NoError(b, db.CreateInBatches(settings, 100).Error)
	require.NoError(b, note.CreateInBatches(notes, 100).Error)
}

func BenchmarkThreeDBEval(b *testing.B) {
	b.Chdir(b.TempDir())
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		b.Run(dialect, func(b *testing.B) {
			// Each mode starts from separately seeded, identical tables. Include
			// commits, but exclude fixture generation, statistics and EXPLAIN.
			totals := map[string]float64{}
			for b.Loop() {
				d := evalDAO(b, dialect, 3)
				for i, mode := range []string{"old", "added", "vault"} {
					id := int64(i + 1)
					db, note := d.UpgradeResourceDB(id, "Setting"), d.UpgradeResourceDB(id, "Note")
					require.NoError(b, model.AutoMigrate(db, "Setting"))
					require.NoError(b, model.AutoMigrate(note, "Note"))
					evalSeed(b, db, note)
					data, index := evalSpace(b, db)
					if mode != "old" {
						for _, col := range []string{"path", "path_hash"} {
							start := time.Now()
							err := db.Migrator().CreateIndex(&model.Setting{}, "idx_setting_vault_"+col)
							if mode == "added" {
								totals[col+"-ms"] += float64(time.Since(start)) / 1e6
							}
							require.NoError(b, err)
						}
						data2, index2 := evalSpace(b, db)
						if mode == "added" {
							totals["data-B"] += float64(data2 - data)
							totals["index-B"] += float64(index2 - index)
							b.Logf("setting data/index bytes %d/%d -> %d/%d", data, index, data2, index2)
						} else {
							for _, col := range []string{"path", "path_hash"} {
								require.NoError(b, db.Migrator().DropIndex(&model.Setting{}, "idx_setting_id_"+col))
							}
							_, index3 := evalSpace(b, db)
							totals["saved-B"] += float64(index2 - index3)
						}
					}
					if dialect == "postgres" {
						b.Log(mode)
						evalPlans(b, d, id, db)
					}
					for _, sample := range []struct{ size, count int }{{1, 200}, {100, 20}} {
						size, count := sample.size, sample.count
						rows := make([]model.Setting, size*count)
						for i := range rows {
							rows[i] = evalSetting(10000*size + i)
						}
						start := time.Now()
						for chunk := range slices.Chunk(rows, size) {
							var value any = &chunk
							if size == 1 {
								value = &chunk[0]
							}
							if err := db.Create(value).Error; err != nil {
								b.Fatal(err)
							}
						}
						totals[fmt.Sprintf("%s-%d-us", mode, size)] += float64(time.Since(start)) / 1e3 / float64(count)
					}
				}
			}
			b.ReportMetric(0, "ns/op")
			for unit, value := range totals {
				b.ReportMetric(value/float64(b.N), unit)
			}
		})
	}
}

// Measure complete DAO calls (including socket round trips and revision reads)
// against identical data. Split requests are a comparison only: a mirror read
// must see one database snapshot, including duplicate keys in separate slots.
func BenchmarkPostgresHeadBatch(b *testing.B) {
	b.Chdir(b.TempDir())
	d := evalDAO(b, "postgres", 1)
	db := d.UpgradeResourceDB(1, "Setting")
	require.NoError(b, model.AutoMigrate(db, "Setting"))
	rows := make([]model.Setting, 10000)
	for i := range rows {
		rows[i] = evalSetting(i)
	}
	require.NoError(b, db.CreateInBatches(rows, 100).Error)
	paths := make([]string, domain.MaxResourceHeadsBatch)
	for i := range paths {
		r := rows[i*47]
		paths[i] = r.Path
		require.NoError(b, d.SaveContentToFile(d.GetSettingFolderPath(1, r.ID), "content.txt", strings.Repeat("a", 1024)))
	}
	for _, indexes := range []string{"vault", "old"} {
		if indexes == "old" {
			evalOldIndexes(b, db)
		}
		require.NoError(b, db.Exec("ANALYZE setting").Error)
		for _, test := range []struct{ n, chunk int }{{32, 32}, {100, 100}, {200, 200}, {200, 32}} {
			n, chunk := test.n, test.chunk
			b.Run(fmt.Sprintf("%s/%dx%d", indexes, n, chunk), func(b *testing.B) {
				for b.Loop() {
					for part := range slices.Chunk(paths[:n], chunk) {
						result, err := d.GetResourceHeads(b.Context(), 1, 7, "setting", part)
						if err != nil || len(result) != len(part) {
							b.Fatalf("lookup failed: %v", err)
						}
						for i, h := range result {
							if !h.Exists || h.Path != part[i] {
								b.Fatalf("unexpected head: %v", h)
							}
						}
					}
				}
				if n == domain.MaxResourceHeadsBatch && chunk == n {
					evalPreparedPlan(b, db)
				}
			})
		}
	}
}

// EXPLAIN with bound values can differ from the plan reused by pgx.
func evalPreparedPlan(b *testing.B, db *gorm.DB) {
	b.Helper()
	pool, err := db.DB()
	require.NoError(b, err)
	conn, err := pool.Conn(b.Context())
	require.NoError(b, err)
	defer conn.Close()
	var query string
	var generic, custom, version int
	err = conn.QueryRowContext(b.Context(), `SELECT statement, generic_plans, custom_plans,
        current_setting('server_version_num')::int FROM pg_prepared_statements
        WHERE statement LIKE 'WITH q%' ORDER BY prepare_time DESC LIMIT 1`).Scan(&query, &generic, &custom, &version)
	if err == sql.ErrNoRows {
		b.Log("no prepared batch on this connection")
		return
	}
	require.NoError(b, err)
	b.Logf("prepared batch: %d custom, %d generic", custom, generic)
	if version < 160000 || generic == 0 {
		return
	}
	// GENERIC_PLAN needs the original $n placeholders without bind processing.
	require.NoError(b, conn.Raw(func(raw any) error {
		c := raw.(*stdlib.Conn).Conn().PgConn()
		result, err := c.Exec(b.Context(), "EXPLAIN (GENERIC_PLAN, COSTS OFF) "+query).ReadAll()
		if err != nil {
			return err
		}
		for _, row := range result[0].Rows {
			b.Log(string(row[0]))
		}
		return nil
	}))
}
