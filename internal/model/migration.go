package model

import (
	"reflect"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// migrateTable keeps dialect-specific DDL out of generated models and CRUD.
// Do not edit cached GORM fields: other tenants can use the same schema.
func migrateTable(db *gorm.DB, table schema.Tabler) error {
	if db.Name() != "mysql" {
		return db.AutoMigrate(table)
	}

	t := reflect.TypeOf(table).Elem()
	fields := make([]reflect.StructField, t.NumField())
	changed := false
	for i := range fields {
		f := t.Field(i)
		// MySQL rejects a literal default on TEXT. These columns are
		// nullable; the application still writes empty strings as before.
		if strings.Contains(f.Tag.Get("gorm"), "type:TEXT;default:''") {
			f.Tag = reflect.StructTag(strings.Replace(string(f.Tag), "type:TEXT;default:''", "type:TEXT", 1))
			changed = true
		}
		fields[i] = f
	}
	if _, ok := table.(*UserOIDCIdentity); ok {
		m := db.Migrator()
		if m.HasTable(table) && !m.HasColumn(table, "identity_key") {
			// Native keys may rely on a narrower column or another collation.
			// Keep both column definitions and still check the unique index.
			for i, f := range fields {
				if f.Name == "Issuer" || f.Name == "Subject" {
					fields[i].Tag = reflect.StructTag("gorm:" + strconv.Quote(f.Tag.Get("gorm")+";-:migration"))
				}
			}
		} else {
			fields = mysqlIdentityFields(fields)
		}
		changed = true
	}
	if !changed {
		return db.AutoMigrate(table)
	}
	if db.Statement.Table == "" {
		db = db.Table(table.TableName())
	}
	return db.AutoMigrate(reflect.New(reflect.StructOf(fields)).Interface())
}

// Two 512-character utf8mb4 columns exceed InnoDB's 3072-byte index limit.
// Prefixes accelerate lookup only. Enforce uniqueness on the complete pair
// with a database-generated key, including for concurrent and non-Go writers.
// HEX separates the two domains unambiguously. RTRIM mirrors utf8mb4_bin's
// PAD SPACE comparison. Authentication still compares both original columns.
func mysqlIdentityFields(fields []reflect.StructField) []reflect.StructField {
	for i := range fields {
		switch fields[i].Name {
		case "Issuer":
			fields[i].Tag = `gorm:"column:issuer;type:varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;not null;index:idx_user_oidc_lookup,priority:1,length:191"`
		case "Subject":
			fields[i].Tag = `gorm:"column:subject;type:varchar(512) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;not null;index:idx_user_oidc_lookup,priority:2,length:191"`
		}
	}
	return append(fields, reflect.StructField{
		Name: "IdentityKey",
		Type: reflect.TypeOf([]byte{}),
		Tag:  `gorm:"column:identity_key;type:binary(32) GENERATED ALWAYS AS (UNHEX(SHA2(CONCAT(HEX(RTRIM(issuer)),0x3a,HEX(RTRIM(subject))),256))) VIRTUAL;->;uniqueIndex:idx_user_oidc_identity_issuer_subject"`,
	})
}
