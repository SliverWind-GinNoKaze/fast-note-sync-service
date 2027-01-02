package main

// gorm gen configure
import (
	"go/format"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/internal/query"
	"gorm.io/gen"
)

// manualModels lists handwritten models not present in gorm/gen's query.Query
// so regenerating model.go never drops their AutoMigrate cases.
var manualModels = []string{
	"SettingHistory",
	"UserOIDCIdentity",
}

func main() {
	g := gen.NewGenerator(gen.Config{
		// 默认会在 OutPath 目录生成CRUD代码，并且同目录下生成 model 包
		// 所以OutPath最终package不能设置为model，在有数据库表同步的情况下会产生冲突
		// 若一定要使用可以通过ModelPkgPath单独指定model package的名称
		OutPath: "./internal/query",
		/* ModelPkgPath: "dal/model"*/
		// gen.WithoutContext：禁用WithContext模式
		// gen.WithDefaultQuery：生成一个全局Query对象Q
		// gen.WithQueryInterface：生成Query接口
		Mode:             gen.WithQueryInterface,
		WithUnitTest:     false,
		FieldWithTypeTag: false,
	})
	source, err := format.Source([]byte(autoMigrateSource()))
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(g.OutPath[0:len(g.OutPath)-6]+"/model/model.go", source, os.ModePerm); err != nil {
		panic(err)
	}
}

func autoMigrateSource() string {
	v := reflect.ValueOf(query.Query{})
	goContent := `
package model

import (
	"gorm.io/gorm"
)

func AutoMigrate(db *gorm.DB, key string) error {
	if db == nil {
		return nil
	}
	switch key {
`
	goContentFunc := `
	case "{NAME}":
		return migrateTable(db, &{NAME}{})
`

	if v.Kind() == reflect.Struct {
		t := v.Type()
		seen := make(map[string]struct{})
		names := make([]string, 0, v.NumField()+len(manualModels))
		for i := 0; i < v.NumField(); i++ {
			field := t.Field(i)
			if field.Name == "db" {
				continue
			}
			if _, ok := seen[field.Name]; !ok {
				seen[field.Name] = struct{}{}
				names = append(names, field.Name)
			}
		}
		for _, name := range manualModels {
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			goContent += strings.ReplaceAll(goContentFunc, "{NAME}", name)
		}
		goContent += "\t}\n\treturn nil\n}"
	}
	return goContent
}
