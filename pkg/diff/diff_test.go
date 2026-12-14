package diff

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
	"github.com/sergi/go-diff/diffmatchpatch"
)

// 验证删除操作在合并中被保留
func TestProperty4_DeleteOperationPreservation(t *testing.T) {
	parameters := gopter.DefaultTestParameters()
	parameters.MinSuccessfulTests = 100

	properties := gopter.NewProperties(parameters)

	// 场景1: 单方删除，另一方无修改（使用唯一标记避免误判）
	properties.Property("single side delete is preserved", prop.ForAll(
		func(id int) bool {
			// 使用唯一标记确保不会有歧义
			toDelete := fmt.Sprintf("__DELETE_ME_%d__", id)
			base := "prefix" + toDelete + "suffix"
			pc1 := "prefixsuffix" // PC1 删除了 toDelete
			pc2 := base           // PC2 无修改

			result, err := MergeTexts(base, pc1, pc2, true)
			if err != nil {
				return false
			}

			// 如果没有冲突，删除应该被保留
			if !result.HasConflict {
				return !strings.Contains(result.Content, toDelete)
			}
			return true // 有冲突也是可接受的
		},
		gen.IntRange(1, 1000),
	))

	// 场景2: 双方删除相同内容
	properties.Property("both sides delete same content", prop.ForAll(
		func(id int) bool {
			toDelete := fmt.Sprintf("__DELETE_ME_%d__", id)
			base := "prefix" + toDelete + "suffix"
			pc1 := "prefixsuffix" // PC1 删除
			pc2 := "prefixsuffix" // PC2 也删除

			result, err := MergeTexts(base, pc1, pc2, true)
			if err != nil {
				return false
			}

			// 双方都删除，结果应该不包含被删除内容
			if !result.HasConflict {
				return !strings.Contains(result.Content, toDelete)
			}
			return true
		},
		gen.IntRange(1, 1000),
	))

	properties.TestingRun(t)
}

// 验证删除-修改冲突被正确检测（基于行级别）
func TestProperty5_DeleteModifyConflictDetection(t *testing.T) {
	parameters := gopter.DefaultTestParameters()
	parameters.MinSuccessfulTests = 100

	properties := gopter.NewProperties(parameters)

	// 场景: 一方删除整行，另一方修改同一行
	properties.Property("delete-modify conflict is detected at line level", prop.ForAll(
		func(id int) bool {
			// 使用多行文本，确保行级别的删除-修改冲突
			lineToModify := fmt.Sprintf("Line_%d_content", id)
			base := "Line1\n" + lineToModify + "\nLine3"
			pc1 := "Line1\nLine3"                                     // PC1 删除中间行
			pc2 := "Line1\n" + lineToModify + "_modified" + "\nLine3" // PC2 修改中间行

			result, err := MergeTexts(base, pc1, pc2, true)
			if err != nil {
				return false
			}

			// 删除-修改冲突应该被检测到
			return result.HasConflict
		},
		gen.IntRange(1, 1000),
	))

	properties.TestingRun(t)
}

// 单元测试: 基本合并场景
func TestMergeTexts_BasicScenarios(t *testing.T) {
	tests := []struct {
		name            string
		base            string
		pc1             string
		pc2             string
		pc1First        bool
		wantConflict    bool
		wantContains    string
		wantNotContains string
	}{
		{
			name:         "no changes",
			base:         "Hello World",
			pc1:          "Hello World",
			pc2:          "Hello World",
			pc1First:     true,
			wantConflict: false,
			wantContains: "Hello World",
		},
		{
			name:         "pc1 only change",
			base:         "Hello",
			pc1:          "Hello World",
			pc2:          "Hello",
			pc1First:     true,
			wantConflict: false,
			wantContains: "World",
		},
		{
			name:         "pc2 only change",
			base:         "Hello",
			pc1:          "Hello",
			pc2:          "Hello Kiro",
			pc1First:     true,
			wantConflict: false,
			wantContains: "Kiro",
		},
		{
			name:         "both add different content",
			base:         "Hello",
			pc1:          "Hello World",
			pc2:          "Hello Kiro",
			pc1First:     true,
			wantConflict: true, // 单行文件，两端在末尾追加不同内容，视为冲突
		},
		{
			name:            "pc1 delete paragraph",
			base:            "Line1\nLine2\nLine3",
			pc1:             "Line1\nLine3",
			pc2:             "Line1\nLine2\nLine3",
			pc1First:        true,
			wantConflict:    false,
			wantNotContains: "Line2",
		},
		{
			name:         "delete-modify conflict",
			base:         "Line1\nLine2\nLine3",
			pc1:          "Line1\nLine3",                 // 删除 Line2
			pc2:          "Line1\nLine2 Modified\nLine3", // 修改 Line2
			pc1First:     true,
			wantConflict: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := MergeTexts(tt.base, tt.pc1, tt.pc2, tt.pc1First)
			if err != nil {
				t.Fatalf("MergeTexts() error = %v", err)
			}

			if result.HasConflict != tt.wantConflict {
				t.Errorf("HasConflict = %v, want %v (info: %s)", result.HasConflict, tt.wantConflict, result.ConflictInfo)
			}

			if !result.HasConflict {
				if tt.wantContains != "" && !strings.Contains(result.Content, tt.wantContains) {
					t.Errorf("Content should contain %q, got %q", tt.wantContains, result.Content)
				}
				if tt.wantNotContains != "" && strings.Contains(result.Content, tt.wantNotContains) {
					t.Errorf("Content should not contain %q, got %q", tt.wantNotContains, result.Content)
				}
			}
		})
	}
}

// 测试 extractDeleteRanges
func TestExtractDeleteRanges(t *testing.T) {
	tests := []struct {
		name     string
		base     string
		modified string
		wantLen  int
	}{
		{
			name:     "no delete",
			base:     "Hello",
			modified: "Hello World",
			wantLen:  0,
		},
		{
			name:     "single delete",
			base:     "Hello World",
			modified: "Hello",
			wantLen:  1,
		},
		{
			name:     "multiple deletes",
			base:     "A B C D",
			modified: "A D",
			wantLen:  1, // "B C " 是连续删除
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dmp := newDMP()
			diffs := dmp.DiffMain(tt.base, tt.modified, false)
			ranges := extractDeleteRanges(diffs)

			if len(ranges) != tt.wantLen {
				t.Errorf("extractDeleteRanges() got %d ranges, want %d", len(ranges), tt.wantLen)
			}
		})
	}
}

// 测试 rangesOverlap
func TestRangesOverlap(t *testing.T) {
	tests := []struct {
		name string
		r1   textRange
		r2   textRange
		want bool
	}{
		{
			name: "no overlap - r1 before r2",
			r1:   textRange{0, 5},
			r2:   textRange{10, 15},
			want: false,
		},
		{
			name: "no overlap - r2 before r1",
			r1:   textRange{10, 15},
			r2:   textRange{0, 5},
			want: false,
		},
		{
			name: "overlap - partial",
			r1:   textRange{0, 10},
			r2:   textRange{5, 15},
			want: true,
		},
		{
			name: "overlap - r1 contains r2",
			r1:   textRange{0, 20},
			r2:   textRange{5, 15},
			want: true,
		},
		{
			name: "adjacent - no overlap",
			r1:   textRange{0, 5},
			r2:   textRange{5, 10},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rangesOverlap(tt.r1, tt.r2)
			if got != tt.want {
				t.Errorf("rangesOverlap(%v, %v) = %v, want %v", tt.r1, tt.r2, got, tt.want)
			}
		})
	}
}

// 辅助函数
func newDMP() *diffmatchpatch.DiffMatchPatch {
	return diffmatchpatch.New()
}

// Regression test: multiple non-contiguous edits on the same line where the last edit matches
// previously caused later lineChange entries to overwrite earlier ones, missing the conflict.
func TestMergeTexts_SameLineMultipleEditsConflict(t *testing.T) {
	tests := []struct {
		name         string
		base         string
		pc1          string
		pc2          string
		wantConflict bool
	}{
		{
			name:         "two edits on same line - first differs, second identical",
			base:         "alpha middle unchanged text omega",
			pc1:          "ALPHA middle unchanged text OMEGA",
			pc2:          "beta middle unchanged text OMEGA",
			wantConflict: true,
		},
		{
			name:         "same replacement text at different positions on same line",
			base:         "token middle unchanged text token",
			pc1:          "REPLACED middle unchanged text token",
			pc2:          "token middle unchanged text REPLACED",
			wantConflict: true,
		},
		{
			name:         "one side makes two edits on same line, other side makes only second edit",
			base:         "alpha middle unchanged text omega",
			pc1:          "ALPHA middle unchanged text OMEGA",
			pc2:          "alpha middle unchanged text OMEGA",
			wantConflict: true,
		},
		{
			name:         "two edits on same line identical on both sides plus separate line edit",
			base:         "alpha middle omega\nline2\nline3",
			pc1:          "ALPHA middle OMEGA\nline2-pc1\nline3",
			pc2:          "ALPHA middle OMEGA\nline2\nline3-pc2",
			wantConflict: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := MergeTexts(tt.base, tt.pc1, tt.pc2, true)
			if err != nil {
				t.Fatalf("MergeTexts() unexpected error = %v", err)
			}
			if res.HasConflict != tt.wantConflict {
				t.Errorf("HasConflict = %v, want %v (info=%q, content=%q)", res.HasConflict, tt.wantConflict, res.ConflictInfo, res.Content)
			}
		})
	}
}

func TestMergeTexts_ShortSeparatingLine(t *testing.T) {
	for _, tc := range []struct{ base, pc1, pc2, want string }{
		{"0123456789\na\nxy", "0123456789\na\nXY", "XXXXXXXXXX\na\nxy", "XXXXXXXXXX\na\nXY"},
		{"0123456789\na\nx", "0123456789\na\nX", "XXXXXXXXXX\na\nx", "XXXXXXXXXX\na\nX"},
	} {
		for _, pc1First := range []bool{true, false} {
			got, err := MergeTexts(tc.base, tc.pc1, tc.pc2, pc1First)
			if err != nil || got.HasConflict || got.Content != tc.want {
				t.Errorf("pc1First=%v: got %+v, err=%v, want %q without conflict", pc1First, got, err, tc.want)
			}
		}
	}
}

func TestPatchTextSafe_BoundaryRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"append ASCII", "hello", "hello world"},
		{"append UTF-8", "中文", "中文笔记📝"},
		{"truncate", "中文笔记📝", "中文"},
		{"prepend", "world", "hello world"},
		{"remove prefix", "你好🌙", "🌙"},
		{"empty source", "", "你好"},
		{"empty destination", "hello", ""},
		{"shared rune prefix", "a😀b", "a😁b"},
		{"shared rune suffix", "字一b", "字亀b"},
		{"escaped characters", "100% + C++\r\n", "50% + C++\r\n%2B+\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dmp := newDMP()
			patches, err := dmp.PatchFromText(PatchTextSafe(tc.from, tc.to))
			if err != nil {
				t.Fatal(err)
			}
			got, results := dmp.PatchApply(patches, tc.from)
			for i, ok := range results {
				if !ok {
					t.Errorf("patch %d failed to apply", i)
				}
			}
			if got != tc.to {
				t.Errorf("got %q, want %q", got, tc.to)
			}
		})
	}
}

func TestPatchTextSafeAndMakePatchesSafe_LargeNoteRoundTripAndMemory(t *testing.T) {
	// Build a ~1.5MB note with ~20,000 lines including UTF-8, %, +, punctuation
	const numLines = 20000
	var b1, b2 strings.Builder
	b1.Grow(1600 * 1024)
	b2.Grow(1600 * 1024)

	for i := 0; i < numLines; i++ {
		line := fmt.Sprintf("Line %05d: 中文笔记内容 100%% + C++ padding text to reach ~75 bytes per line!\n", i)
		b1.WriteString(line)
		switch {
		case i%100 == 10:
			// Modify line (200 scattered modifications)
			b2.WriteString(fmt.Sprintf("Line %05d: MODIFIED 中文内容 50%% + Go updated text for patch round-trip!\n", i))
		case i%100 == 50:
			// Delete line (200 scattered deletions)
		case i%100 == 75:
			// Keep line and insert an extra line (200 scattered insertions)
			b2.WriteString(line)
			b2.WriteString(fmt.Sprintf("Inserted after %05d: 新插入行 + 100%% ok\n", i))
		default:
			b2.WriteString(line)
		}
	}

	text1 := b1.String()
	text2 := b2.String()
	if len(text1) < 1500*1024 {
		t.Fatalf("expected text1 >= 1.5MB, got %d bytes", len(text1))
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	patchText := PatchTextSafe(text1, text2)

	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	if patchText == "" {
		t.Fatal("expected non-empty patchText")
	}
	if !utf8.ValidString(patchText) {
		t.Fatal("patchText must be valid UTF-8")
	}

	// Verify PatchFromText + PatchApply reproduces text2 exactly
	dmp := diffmatchpatch.New()
	patches, err := dmp.PatchFromText(patchText)
	if err != nil {
		t.Fatalf("PatchFromText failed: %v", err)
	}
	if len(patches) == 0 {
		t.Fatal("expected non-empty parsed patches")
	}

	applied, results := dmp.PatchApply(patches, text1)
	for i, ok := range results {
		if !ok {
			t.Fatalf("patch %d failed to apply", i)
		}
	}
	if applied != text2 {
		t.Fatalf("applied text mismatch: got len %d, want len %d", len(applied), len(text2))
	}

	// Verify MakePatchesSafe also round-trips cleanly
	safePatches := MakePatchesSafe(text1, text2)
	applied2, results2 := dmp.PatchApply(safePatches, text1)
	for i, ok := range results2 {
		if !ok {
			t.Fatalf("MakePatchesSafe patch %d failed to apply", i)
		}
	}
	if applied2 != text2 {
		t.Fatalf("MakePatchesSafe applied text mismatch: got len %d, want len %d", len(applied2), len(text2))
	}

	// Old go-diff PatchMake on 600 hunks of 1.5MB allocated ~900MB+ of postpatchText copies.
	// Safe builder should allocate far less (generous ceiling of 150MB to accommodate -race overhead).
	allocDelta := after.TotalAlloc - before.TotalAlloc
	const maxAllowedAlloc = 150 * 1024 * 1024
	if allocDelta > maxAllowedAlloc {
		t.Errorf("PatchTextSafe allocated too much memory: %d MB (limit %d MB)", allocDelta/(1024*1024), maxAllowedAlloc/(1024*1024))
	}
}
