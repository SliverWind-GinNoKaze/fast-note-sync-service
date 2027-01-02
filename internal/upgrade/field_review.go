package upgrade

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/dao"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"go.uber.org/zap"
	"golang.org/x/mod/semver"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// This optional review is separate from the migrations required to run the
// server. Only record names, never paths, file contents or field values.
type fieldReview struct {
	UID             int64
	Kind            string
	MissingPathHash bool
	Extra           []string
}

var reviewModels = []struct {
	name  string
	model any
}{
	{"Note", &model.Note{}}, {"File", &model.File{}},
	{"Folder", &model.Folder{}}, {"Setting", &model.Setting{}},
}

var fieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func (m *MigrationManager) canReview() bool {
	cfg := m.config
	if m.userConfig != nil && m.userConfig.Type != "" {
		cfg = m.userConfig
	}
	return cfg != nil && (cfg.Type == "sqlite" || cfg.Type == "") &&
		(cfg.AutoMigrate == nil || *cfg.AutoMigrate) && cfg.TablePrefix == ""
}

func inspectFields(db *gorm.DB, resource any) (table string, missing bool, extra []string, err error) {
	stmt := &gorm.Statement{DB: db}
	if err = stmt.Parse(resource); err != nil {
		return
	}
	table = stmt.Schema.Table
	if db.Dialector.Name() != "sqlite" || !fieldName.MatchString(table) {
		return "", false, nil, errors.New("unsupported field review target")
	}
	var columns []struct {
		Name                string
		Notnull, Pk, Hidden int
		Default             *string `gorm:"column:dflt_value"`
	}
	err = db.Raw("SELECT * FROM pragma_table_xinfo(?)", table).Scan(&columns).Error
	if err != nil || len(columns) == 0 {
		return
	}
	missing = true
	for _, c := range columns {
		name := strings.ToLower(c.Name)
		if name == "path_hash" {
			missing = false
		}
		if stmt.Schema.FieldsByDBName[name] == nil && c.Notnull == 0 && c.Pk == 0 &&
			c.Hidden == 0 && c.Default == nil && fieldName.MatchString(c.Name) {
			extra = append(extra, c.Name)
		}
	}
	return
}

func (m *MigrationManager) inspectTenant(d *dao.Dao, uid int64) []fieldReview {
	var plans []fieldReview
	for _, r := range reviewModels {
		db := d.UpgradeResourceDB(uid, r.name)
		if db == nil {
			continue
		}
		_, missing, extra, err := inspectFields(db, r.model)
		if err != nil {
			m.logger.Warn("跳过可选整理检查，保留原数据", zap.Error(err))
		} else if missing || len(extra) > 0 {
			plans = append(plans, fieldReview{uid, r.name, missing, extra})
		}
	}
	return plans
}

func (m *MigrationManager) recordReview(version string, plans []fieldReview) {
	if len(plans) == 0 {
		return
	}
	payload, err := json.Marshal(plans)
	if err == nil {
		err = m.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&SchemaVersion{
			Version: "review/" + version, Description: string(payload), AppliedAt: time.Now(),
		}).Error
	}
	if err != nil {
		m.logger.Warn("无法记录可选整理项目，保留原数据", zap.Error(err))
		return
	}
	m.logger.Info("发现可选的整理项目。已保留现状，可正常同步。管理员可停服后运行 upgrade --review-fields 查看。")
}

// ReviewFields is only called by the offline admin CLI. No persistent opt-in,
// startup prompt, remote trigger or inherited consent across versions.
func (m *MigrationManager) ReviewFields(ctx context.Context, in io.Reader, out io.Writer) error {
	version := "v" + strings.TrimPrefix(m.version, "v")
	if !m.canReview() || !semver.IsValid(version) ||
		version != "v"+strings.TrimPrefix(m.getReferenceVersion(), "v") {
		return errors.New("当前数据库或版本不支持整理，已保留原数据")
	}
	var record SchemaVersion
	if err := m.db.Where("version = ?", "review/"+version).Take(&record).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fmt.Fprintln(out, "本次升级没有需要确认的项目。")
			return nil
		}
		return err
	}
	if record.Description == "done" {
		fmt.Fprintln(out, "本次升级已确认过，无需重复处理。")
		return nil
	}
	var plans []fieldReview
	if err := json.Unmarshal([]byte(record.Description), &plans); err != nil {
		return err
	}
	fmt.Fprintln(out, "如果换回旧版服务器，部分功能可能无法正常使用，需要从备份恢复。")
	fmt.Fprintln(out, "整理会影响以下账号的所有设备。不会删除笔记、附件或文件夹。")
	for _, plan := range plans {
		label := map[string]string{"Note": "笔记", "File": "附件", "Folder": "文件夹", "Setting": "配置"}[plan.Kind]
		if label == "" || plan.UID <= 0 {
			return errors.New("无法核对整理范围")
		}
		if plan.MissingPathHash {
			fmt.Fprintf(out, "账号 %d · %s  补上缺失的文件定位信息\n", plan.UID, label)
		}
		for _, name := range plan.Extra {
			if !fieldName.MatchString(name) {
				return errors.New("无法核对整理项目")
			}
			fmt.Fprintf(out, "账号 %d · %s  仅在整列都没有数据时移除旧项目 %s\n", plan.UID, label, name)
		}
	}
	fmt.Fprintln(out, "整理前会先备份相关数据库。请先停止服务并确认有足够的磁盘空间。")
	fmt.Fprintln(out, "不确定时请直接回车，保留现状仍可同步。确认整理请输入 YES 并回车。")
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil {
		fmt.Fprintln(out, "未收到确认，已保留现状。")
		return nil
	}
	if strings.TrimSpace(answer) == "YES" {
		d := dao.New(m.db, ctx, dao.WithConfig(m.config), dao.WithUserDatabaseConfig(m.userConfig), dao.WithLogger(m.logger))
		defer func() { d.Db = nil; _ = d.CloseAll() }()
		for _, plan := range plans {
			for _, r := range reviewModels {
				if plan.Kind != r.name {
					continue
				}
				db := d.UpgradeResourceDB(plan.UID, r.name)
				if db == nil {
					return errors.New("无法打开待整理的数据库")
				}
				if err := plan.apply(db.WithContext(ctx), r.model, out); err != nil {
					return fmt.Errorf("账号 %d 的 %s 整理未完成，已完成的项目有独立备份: %w", plan.UID, r.name, err)
				}
			}
		}
		fmt.Fprintln(out, "检查完成，已保留所有有数据的旧项目。")
	} else {
		fmt.Fprintln(out, "已保留现状。")
	}
	return m.db.Model(&record).Update("description", "done").Error
}

func (plan fieldReview) apply(db *gorm.DB, resource any, out io.Writer) error {
	table, missing, _, err := inspectFields(db, resource)
	if err != nil {
		return err
	}
	if missing || !db.Migrator().HasTable(resource) {
		return errors.New("数据库结构已变化，请重新核对")
	}
	dir, err := os.MkdirTemp("config", fmt.Sprintf("backup-%d-%s-", plan.UID, table))
	if err != nil {
		return err
	}
	backup := filepath.Join(dir, table+".sqlite3")
	if err := db.Exec("VACUUM INTO ?", backup).Error; err != nil {
		return err
	}
	fmt.Fprintln(out, "备份已保存到", backup)
	return db.Transaction(func(tx *gorm.DB) error {
		_, missing, extra, err := inspectFields(tx, resource)
		if err != nil {
			return err
		}
		if missing {
			return errors.New("文件定位信息已发生变化")
		}
		if plan.MissingPathHash {
			if err := fillPathHashes(tx, table); err != nil {
				return err
			}
		}
		for _, name := range extra {
			for _, approved := range plan.Extra {
				if name != approved {
					continue
				}
				// Never rebuild a table with an ORM or discard a non-NULL value.
				// Native SQLite rejects dependent indexes, constraints and views.
				var used bool
				if err := tx.Raw(fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM "%s" WHERE "%s" IS NOT NULL)`, table, name)).Scan(&used).Error; err != nil {
					return err
				}
				if used {
					continue
				}
				if err := tx.Exec(fmt.Sprintf(`ALTER TABLE "%s" DROP COLUMN "%s"`, table, name)).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func fillPathHashes(tx *gorm.DB, table string) error {
	var last int64
	for {
		var rows []struct {
			ID   int64
			Path string
		}
		q := tx.Table(table).Select("id, path").Where("id > ? AND (path_hash IS NULL OR path_hash = '')", last)
		if err := q.Order("id").Limit(256).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			last = row.ID
			if row.Path == "" || util.NormalizePath(row.Path) != row.Path {
				continue
			}
			if err := tx.Table(table).Where("id = ? AND path = ? AND (path_hash IS NULL OR path_hash = '')", row.ID, row.Path).
				UpdateColumn("path_hash", util.EncodeHash32(row.Path)).Error; err != nil {
				return err
			}
		}
	}
}
