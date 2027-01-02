package dao

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	"github.com/haierkeys/fast-note-sync-service/internal/model"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestResourceHeadsSQLiteBatch(t *testing.T) {
	d, _, cleanup := setupCoreDaoTestEnv(t)
	defer cleanup()
	ctx := context.Background()
	for _, tc := range []struct {
		kind, key string
		table     any
		body      string
	}{
		{"note", "user_1", &model.Note{}, filepath.Join(d.GetNoteFolderPath(1, 1), "content.txt")},
		{"file", "user_file_1", &model.File{}, filepath.Join(d.GetFileFolderPath(1, 1), "file.dat")},
		{"setting", "user_setting_1", &model.Setting{}, filepath.Join(d.GetSettingFolderPath(1, 1), "content.txt")},
		{"folder", "user_folder_1", &model.Folder{}, ""},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			get := func(paths ...string) []domain.ResourceHead {
				t.Helper()
				heads, err := d.GetResourceHeads(ctx, 1, 7, tc.kind, paths)
				require.NoError(t, err)
				return heads
			}
			require.Equal(t, "absent", get("new", "other")[0].Revision)
			db := d.ResolveDB(tc.key)
			add := func(id, vault int, path, hashOf, action string) {
				t.Helper()
				row := map[string]any{"id": id, "vault_id": vault, "path": path, "path_hash": util.EncodeHash32(hashOf),
					"action": action, "ctime": 10, "mtime": 20, "updated_timestamp": 30}
				if tc.body != "" {
					row["size"], row["content_hash"] = 4, "sample"
				}
				require.NoError(t, db.Model(tc.table).Create(row).Error)
			}
			add(1, 7, "同步", "同步", "modify")
			add(2, 8, "同步", "同步", "delete")
			add(3, 7, "gone", "gone", "delete")
			add(4, 7, "other", "collision", "modify")
			add(5, 7, "collision", "collision", "delete")
			add(6, 7, "no-body", "no-body", "modify")
			add(7, 7, "duplicate", "duplicate", "delete")
			add(8, 7, "duplicate", "duplicate", "delete")
			if tc.body != "" {
				require.NoError(t, os.MkdirAll(filepath.Dir(tc.body), 0700))
				require.NoError(t, os.WriteFile(tc.body, []byte("data"), 0600))
			}
			paths := []string{"gone", "同步", "new", "同步", "other", "collision", "no-body", "duplicate"}
			var want []domain.ResourceHead
			for _, path := range paths {
				want = append(want, get(path)[0])
			}
			require.True(t, want[0].Deleted)
			require.True(t, want[1].Exists)
			require.Equal(t, "absent", want[2].Revision)
			for _, i := range []int{4, 5, 7} {
				require.Empty(t, want[i].Revision)
			}
			if tc.body != "" {
				require.Equal(t, "absent", want[6].Revision)
			}

			queries := 0
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:heads:"+tc.kind, func(*gorm.DB) { queries++ }))
			require.Equal(t, want, get(paths...))
			require.Equal(t, 1, queries)
			for len(paths) < 200 {
				paths = append(paths, fmt.Sprintf("absent-%d", len(paths)))
			}
			queries = 0
			got := get(paths...)
			require.Len(t, got, 200)
			require.Equal(t, want, got[:len(want)])
			require.Equal(t, 1, queries)
			// Exceed the bounded candidate set. A truncated batch must not hide a match.
			for id := 9; id < 15; id++ {
				add(id, 7, "duplicate", "duplicate", "delete")
			}
			require.Equal(t, []domain.ResourceHead{want[7], want[1]}, get("duplicate", "同步"))
		})
	}
}
