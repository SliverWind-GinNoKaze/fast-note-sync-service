package diff

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// MergeResult merge result // 合并结果
type MergeResult struct {
	Content      string // Merged content // 合并后的内容
	HasConflict  bool   // Whether conflict exists // 是否存在冲突
	ConflictInfo string // Conflict details // 冲突详情
}

// diffCheckLinesThreshold is the base-text length above which DiffMain is called with
// checklines=true, enabling diff-match-patch's line-mode speedup for large texts.
// Below the threshold, checklines stays false (pure char-level diff), preserving prior
// behavior for the common small-note case exactly.
// diffCheckLinesThreshold 是 base 文本长度阈值，超过该长度调用 DiffMain 时传
// checklines=true，启用 diff-match-patch 针对大文本的行级预处理加速；阈值以下
// 保持 checklines=false（纯字符级 diff），对常见的小笔记场景行为完全不变。
const diffCheckLinesThreshold = 4096

// shouldCheckLines decides the checklines argument for DiffMain based on base text size
// shouldCheckLines 根据 base 文本大小决定 DiffMain 的 checklines 参数
func shouldCheckLines(base string) bool {
	return len(base) > diffCheckLinesThreshold
}

// patchUnescaper matches go-diff's unescaper for compatibility with diff-match-patch / JS encodeURI.
var patchUnescaper = strings.NewReplacer(
	"%21", "!", "%7E", "~", "%27", "'",
	"%28", "(", "%29", ")", "%3B", ";",
	"%2F", "/", "%3F", "?", "%3A", ":",
	"%40", "@", "%26", "&", "%3D", "=",
	"%2B", "+", "%24", "$", "%2C", ",", "%23", "#", "%2A", "*",
)

// PatchTextSafe computes a diff-match-patch compatible textual patch transforming text1 into text2
// without allocating O(N*M) intermediate full-document postpatchText copies or pinning large
// text1/text2 backing arrays in memory (Issue #499).
// PatchTextSafe 安全生成兼容 diff-match-patch 的补丁文本，避免 go-diff PatchMake 反复拼接整篇
// postpatchText 导致大笔记内存暴涨，并确保产出文本可被 dmp.PatchFromText / dmp.PatchApply 精确还原。
func PatchTextSafe(text1, text2 string) string {
	if text1 == text2 {
		return ""
	}
	dmp := diffmatchpatch.New()
	diffs := diffForPatchSafe(dmp, text1, text2)
	// History patches target an exact snapshot and can use longer anchors.
	return buildPatchTextFromDiffs(dmp, diffs, 12)
}

func commonPrefixBytesUTF8(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	// An append or truncation can end the common prefix at either string's EOF.
	for i > 0 && ((i < len(a) && !utf8.RuneStart(a[i])) || (i < len(b) && !utf8.RuneStart(b[i]))) {
		i--
	}
	return i
}

func commonSuffixBytesUTF8(a, b string) int {
	na, nb := len(a), len(b)
	maxLen := na
	if nb < maxLen {
		maxLen = nb
	}
	i := 0
	for i < maxLen && a[na-1-i] == b[nb-1-i] {
		i++
	}
	// For i > 0 the first shared byte is in bounds and identical in both strings.
	for i > 0 && !utf8.RuneStart(a[na-i]) {
		i--
	}
	return i
}

// diffForPatchSafe computes diffs between text1 and text2 while avoiding full-document
// rune conversions and full-document DiffCleanupSemanticLossless on large texts.
func diffForPatchSafe(dmp *diffmatchpatch.DiffMatchPatch, text1, text2 string) []diffmatchpatch.Diff {
	prefixLen := commonPrefixBytesUTF8(text1, text2)
	prefix := text1[:prefixLen]
	rem1 := text1[prefixLen:]
	rem2 := text2[prefixLen:]

	suffixLen := commonSuffixBytesUTF8(rem1, rem2)
	suffix := rem1[len(rem1)-suffixLen:]
	mid1 := rem1[:len(rem1)-suffixLen]
	mid2 := rem2[:len(rem2)-suffixLen]

	var midDiffs []diffmatchpatch.Diff
	switch {
	case len(mid1) == 0 && len(mid2) == 0:
		// Identical
	case len(mid1) == 0:
		midDiffs = []diffmatchpatch.Diff{{Type: diffmatchpatch.DiffInsert, Text: mid2}}
	case len(mid2) == 0:
		midDiffs = []diffmatchpatch.Diff{{Type: diffmatchpatch.DiffDelete, Text: mid1}}
	case len(mid1) > diffCheckLinesThreshold || len(mid2) > diffCheckLinesThreshold:
		runes1, runes2, lineArray := dmp.DiffLinesToRunes(mid1, mid2)
		lineDiffs := dmp.DiffMainRunes(runes1, runes2, false)
		hydrated := dmp.DiffCharsToLines(lineDiffs, lineArray)

		// Refine small adjacent Delete+Insert hunks at char-level without running
		// full-document DiffCleanupSemanticLossless across megabyte equal chunks.
		const maxCharRefineBytes = 8192
		midDiffs = make([]diffmatchpatch.Diff, 0, len(hydrated))
		for i := 0; i < len(hydrated); i++ {
			cur := hydrated[i]
			if cur.Type == diffmatchpatch.DiffDelete && i+1 < len(hydrated) && hydrated[i+1].Type == diffmatchpatch.DiffInsert {
				next := hydrated[i+1]
				if len(cur.Text)+len(next.Text) <= maxCharRefineBytes {
					sub := dmp.DiffMain(cur.Text, next.Text, false)
					if len(sub) > 2 {
						sub = dmp.DiffCleanupSemantic(sub)
						sub = dmp.DiffCleanupEfficiency(sub)
					}
					midDiffs = append(midDiffs, sub...)
					i++
					continue
				}
			}
			midDiffs = append(midDiffs, cur)
		}
	default:
		midDiffs = dmp.DiffMain(mid1, mid2, false)
		if len(midDiffs) > 2 {
			midDiffs = dmp.DiffCleanupSemantic(midDiffs)
			midDiffs = dmp.DiffCleanupEfficiency(midDiffs)
		}
	}

	result := make([]diffmatchpatch.Diff, 0, len(midDiffs)+2)
	if len(prefix) > 0 {
		result = append(result, diffmatchpatch.Diff{Type: diffmatchpatch.DiffEqual, Text: prefix})
	}
	result = append(result, midDiffs...)
	if len(suffix) > 0 {
		result = append(result, diffmatchpatch.Diff{Type: diffmatchpatch.DiffEqual, Text: suffix})
	}
	return result
}

// MakePatchesSafe computes diff-match-patch Patches transforming text1 into text2 without
// O(N*M) postpatchText copies or retaining slices into the original text1/text2 buffers.
// MakePatchesSafe 安全构造 Patch 列表，避免大笔记内存钉死并完全兼容 dmp.PatchApply。
func MakePatchesSafe(text1, text2 string) []diffmatchpatch.Patch {
	if text1 == text2 {
		return []diffmatchpatch.Patch{}
	}
	patchText := PatchTextSafe(text1, text2)
	if patchText == "" {
		return []diffmatchpatch.Patch{}
	}
	dmp := diffmatchpatch.New()
	patches, err := dmp.PatchFromText(patchText)
	if err != nil {
		// Fallback to library implementation if parsing ever fails unexpectedly
		return dmp.PatchMake(text1, text2)
	}
	return patches
}

// makePatchesFromDiffsSafe builds Patches from a valid text1->text2 diff slice safely.
func makePatchesFromDiffsSafe(dmp *diffmatchpatch.DiffMatchPatch, diffs []diffmatchpatch.Diff) []diffmatchpatch.Patch {
	// Limit fuzzy merge anchors to avoid pulling in edits on nearby lines.
	patchText := buildPatchTextFromDiffs(dmp, diffs, dmp.PatchMargin)
	if patchText == "" {
		return []diffmatchpatch.Patch{}
	}
	patches, err := dmp.PatchFromText(patchText)
	if err != nil {
		return dmp.PatchMake(diffs)
	}
	return patches
}

const contextBufCap = 32

type rollingContext struct {
	buf []byte
}

func (rc *rollingContext) appendString(s string) {
	if len(s) == 0 {
		return
	}
	if len(s) >= contextBufCap {
		start := len(s) - contextBufCap
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		rc.buf = append(rc.buf[:0], s[start:]...)
		return
	}
	rc.buf = append(rc.buf, s...)
	if len(rc.buf) > contextBufCap {
		trim := len(rc.buf) - contextBufCap
		for trim < len(rc.buf) && !utf8.RuneStart(rc.buf[trim]) {
			trim++
		}
		n := copy(rc.buf, rc.buf[trim:])
		rc.buf = rc.buf[:n]
	}
}

func (rc *rollingContext) tail(want int) string {
	if len(rc.buf) == 0 || want <= 0 {
		return ""
	}
	if want >= len(rc.buf) {
		return string(rc.buf)
	}
	start := len(rc.buf) - want
	for start > 0 && !utf8.RuneStart(rc.buf[start]) {
		start--
	}
	return string(rc.buf[start:])
}

func takeHeadUTF8Safe(s string, want int) string {
	if len(s) == 0 || want <= 0 {
		return ""
	}
	if want >= len(s) {
		return strings.Clone(s)
	}
	end := want
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end++
	}
	return strings.Clone(s[:end])
}

func writePatchHunk(sb *strings.Builder, start1, start2, length1, length2 int, prefix string, diffs []diffmatchpatch.Diff, suffix string) {
	if len(prefix) > 0 {
		start1 -= len(prefix)
		start2 -= len(prefix)
		length1 += len(prefix)
		length2 += len(prefix)
	}
	if len(suffix) > 0 {
		length1 += len(suffix)
		length2 += len(suffix)
	}

	sb.WriteString("@@ -")
	writePatchCoords(sb, start1, length1)
	sb.WriteString(" +")
	writePatchCoords(sb, start2, length2)
	sb.WriteString(" @@\n")

	if len(prefix) > 0 {
		writePatchDiffLine(sb, diffmatchpatch.DiffEqual, prefix)
	}
	for _, d := range diffs {
		writePatchDiffLine(sb, d.Type, d.Text)
	}
	if len(suffix) > 0 {
		writePatchDiffLine(sb, diffmatchpatch.DiffEqual, suffix)
	}
}

func writePatchCoords(sb *strings.Builder, start, length int) {
	switch length {
	case 0:
		sb.WriteString(strconv.Itoa(start))
		sb.WriteString(",0")
	case 1:
		sb.WriteString(strconv.Itoa(start + 1))
	default:
		sb.WriteString(strconv.Itoa(start + 1))
		sb.WriteByte(',')
		sb.WriteString(strconv.Itoa(length))
	}
}

func writePatchDiffLine(sb *strings.Builder, op diffmatchpatch.Operation, text string) {
	switch op {
	case diffmatchpatch.DiffInsert:
		sb.WriteByte('+')
	case diffmatchpatch.DiffDelete:
		sb.WriteByte('-')
	case diffmatchpatch.DiffEqual:
		sb.WriteByte(' ')
	}
	escaped := strings.ReplaceAll(url.QueryEscape(text), "+", " ")
	sb.WriteString(patchUnescaper.Replace(escaped))
	sb.WriteByte('\n')
}

// buildPatchTextFromDiffs converts a valid diff slice into standard diff-match-patch text
// in a single linear pass using O(1) context memory and cloned diff strings.
func buildPatchTextFromDiffs(dmp *diffmatchpatch.DiffMatchPatch, diffs []diffmatchpatch.Diff, maxContext int) string {
	if len(diffs) == 0 {
		return ""
	}

	margin := dmp.PatchMargin
	if margin <= 0 {
		margin = 4
	}
	maxContext = max(margin, maxContext)
	maxBits := dmp.MatchMaxBits
	if maxBits <= 0 {
		maxBits = 32
	}

	var sb strings.Builder
	var prevCtx rollingContext
	prevCtx.buf = make([]byte, 0, contextBufCap*2)

	var hunkDiffs []diffmatchpatch.Diff
	var hunkStart1, hunkStart2, hunkLen1, hunkLen2 int
	var hunkPrefixBuf string

	charCount1 := 0
	charCount2 := 0

	flushHunk := func(suffixSource string) {
		if len(hunkDiffs) == 0 {
			return
		}
		pad := max(margin, min(maxContext, (maxBits-hunkLen1)/2))
		prefix := hunkPrefixBuf
		if len(prefix) > pad {
			start := len(prefix) - pad
			for start > 0 && !utf8.RuneStart(prefix[start]) {
				start--
			}
			prefix = prefix[start:]
		}
		suffix := takeHeadUTF8Safe(suffixSource, pad)
		writePatchHunk(&sb, hunkStart1, hunkStart2, hunkLen1, hunkLen2, prefix, hunkDiffs, suffix)
		hunkDiffs = hunkDiffs[:0]
		hunkLen1 = 0
		hunkLen2 = 0
		hunkPrefixBuf = ""
		// Rolling context coordinate update matching go-diff's patchMake2
		charCount1 = charCount2
	}

	for i, aDiff := range diffs {
		if len(hunkDiffs) == 0 && aDiff.Type != diffmatchpatch.DiffEqual {
			hunkStart1 = charCount1
			hunkStart2 = charCount2
			hunkPrefixBuf = prevCtx.tail(maxContext)
		}

		switch aDiff.Type {
		case diffmatchpatch.DiffInsert:
			cloned := strings.Clone(aDiff.Text)
			hunkDiffs = append(hunkDiffs, diffmatchpatch.Diff{Type: diffmatchpatch.DiffInsert, Text: cloned})
			hunkLen2 += len(cloned)
			prevCtx.appendString(cloned)
		case diffmatchpatch.DiffDelete:
			cloned := strings.Clone(aDiff.Text)
			hunkDiffs = append(hunkDiffs, diffmatchpatch.Diff{Type: diffmatchpatch.DiffDelete, Text: cloned})
			hunkLen1 += len(cloned)
		case diffmatchpatch.DiffEqual:
			if len(aDiff.Text) < 2*margin && len(hunkDiffs) != 0 && i != len(diffs)-1 {
				cloned := strings.Clone(aDiff.Text)
				hunkDiffs = append(hunkDiffs, diffmatchpatch.Diff{Type: diffmatchpatch.DiffEqual, Text: cloned})
				hunkLen1 += len(cloned)
				hunkLen2 += len(cloned)
			} else if len(hunkDiffs) != 0 {
				flushHunk(aDiff.Text)
			}
			prevCtx.appendString(aDiff.Text)
		}

		if aDiff.Type != diffmatchpatch.DiffInsert {
			charCount1 += len(aDiff.Text)
		}
		if aDiff.Type != diffmatchpatch.DiffDelete {
			charCount2 += len(aDiff.Text)
		}
	}

	if len(hunkDiffs) != 0 {
		flushHunk("")
	}

	return sb.String()
}

// textRange represents a region in text // textRange 表示文本中的一个区域
type textRange struct {
	Start int
	End   int
}

// insertInfo details of insert operation // 插入操作的详细信息
type insertInfo struct {
	Position int    // Insert position // 插入位置
	Content  string // Insert content // 插入内容
}

// MergeTexts three-way text merge
// MergeTexts 三方合并文本
// Retain delete operations after refactoring, detect delete-modify conflict
// 重构后保留删除操作，检测删除-修改冲突
func MergeTexts(base, pc1, pc2 string, pc1First bool) (MergeResult, error) {
	// Fast path: Solve the issue where dmp PatchApply fails due to double application when both sides execute the same modification.
	// 快速路径：解决当两端执行完全相同修改时，dmp PatchApply 因为二次应用导致失败的问题。
	if pc1 == pc2 {
		return MergeResult{
			Content:     pc1,
			HasConflict: false,
		}, nil
	}

	// Fast path: If one side has no modification, return the other side directly
	// 快速路径：如果一端没有修改，直接返回另一端
	if pc1 == base {
		return MergeResult{
			Content:     pc2,
			HasConflict: false,
		}, nil
	}
	if pc2 == base {
		return MergeResult{
			Content:     pc1,
			HasConflict: false,
		}, nil
	}

	dmp := diffmatchpatch.New()

	// Calculate diff of PC1 relative to base (keep delete operations)
	// 计算 PC1 相对于 base 的 diff（保留删除操作）
	pc1Diffs := dmp.DiffMain(base, pc1, shouldCheckLines(base))
	pc1Patches := makePatchesFromDiffsSafe(dmp, pc1Diffs)

	// Calculate diff of PC2 relative to base (keep delete operations)
	// 计算 PC2 相对于 base 的 diff（保留删除操作）
	pc2Diffs := dmp.DiffMain(base, pc2, shouldCheckLines(base))
	pc2Patches := makePatchesFromDiffsSafe(dmp, pc2Diffs)

	// Detect conflicts
	// 检测冲突
	if hasConflict(pc1Diffs, pc2Diffs) {
		return MergeResult{
			HasConflict:  true,
			ConflictInfo: "conflict detected",
		}, nil
	}

	// 根据 pc1First 参数决定应用顺序
	var step1Result string
	var step1Success []bool
	var step2Success []bool
	var merged string

	if pc1First {
		// Apply PC1 first, then PC2
		// 先应用 PC1，再应用 PC2
		step1Result, step1Success = dmp.PatchApply(pc1Patches, base)
		merged, step2Success = dmp.PatchApply(pc2Patches, step1Result)
	} else {
		// Apply PC2 first, then PC1
		// 先应用 PC2，再应用 PC1
		step1Result, step1Success = dmp.PatchApply(pc2Patches, base)
		merged, step2Success = dmp.PatchApply(pc1Patches, step1Result)
	}

	// Check if patch application succeeded
	// 检查补丁应用是否成功
	for _, s := range step1Success {
		if !s {
			return MergeResult{
				HasConflict:  true,
				ConflictInfo: "patch apply failed in step 1",
			}, nil
		}
	}
	for _, s := range step2Success {
		if !s {
			return MergeResult{
				HasConflict:  true,
				ConflictInfo: "patch apply failed in step 2",
			}, nil
		}
	}

	return MergeResult{
		Content:     merged,
		HasConflict: false,
	}, nil
}

// MergeTextsIgnoreConflictIgnoreDelete merges text, ignores conflicts and deletions, retains all text of PC1 and PC2 based on base
// MergeTextsIgnoreConflictIgnoreDelete 合并文本，忽略冲突和删除, 保留PC1 PC2基于base的全部文本
// PC1 is clientContent, PC2 is serverContent
// PC1 为 clientContent, PC2 为 serverContent
func MergeTextsIgnoreConflictIgnoreDelete(base, pc1, pc2 string, pc1First bool) (merged string, err error) {
	dmp := diffmatchpatch.New()

	// Calculate diff of PC1 relative to base and filter delete operations
	// 计算 PC1 相对于 base 的 diff,并过滤删除操作
	pc1Diffs := dmp.DiffMain(base, pc1, shouldCheckLines(base))
	pc1DiffsNoDelete := make([]diffmatchpatch.Diff, 0)
	for _, diff := range pc1Diffs {
		if diff.Type != diffmatchpatch.DiffDelete {
			pc1DiffsNoDelete = append(pc1DiffsNoDelete, diff)
		}
	}
	pc1Patches := dmp.PatchMake(base, pc1DiffsNoDelete)

	// Calculate diff of PC2 relative to base and filter delete operations
	// 计算 PC2 相对于 base 的 diff,并过滤删除操作
	pc2Diffs := dmp.DiffMain(base, pc2, shouldCheckLines(base))
	pc2DiffsNoDelete := make([]diffmatchpatch.Diff, 0)
	for _, diff := range pc2Diffs {
		if diff.Type != diffmatchpatch.DiffDelete {
			pc2DiffsNoDelete = append(pc2DiffsNoDelete, diff)
		}
	}
	pc2Patches := dmp.PatchMake(base, pc2DiffsNoDelete)

	// 根据 pc1First 参数决定应用顺序
	var step1Result string
	var step1Success []bool
	var step2Success []bool

	if pc1First {
		// Apply PC1 first, then PC2
		// 先应用 PC1,再应用 PC2
		step1Result, step1Success = dmp.PatchApply(pc1Patches, base)
		merged, step2Success = dmp.PatchApply(pc2Patches, step1Result)
	} else {
		// Apply PC2 first, then PC1
		// 先应用 PC2,再应用 PC1
		step1Result, step1Success = dmp.PatchApply(pc2Patches, base)
		merged, step2Success = dmp.PatchApply(pc1Patches, step1Result)
	}

	// Check if all patches were successfully applied
	// 检查是否所有补丁都成功应用
	for _, s := range step1Success {
		if !s {
			return merged, errors.New("failed to apply patches from first step")
		}
	}
	for _, s := range step2Success {
		if !s {
			return merged, errors.New("failed to apply patches from second step")
		}
	}

	return merged, nil
}

// hasConflict detects merge conflicts
// hasConflict 检测合并冲突
// Line-based conflict detection strategy, more consistent with text editing semantics
// 采用基于行的冲突检测策略，更符合文本编辑的语义
//
// Conflict scenarios:
// 1. Both modified the same line (modify-modify conflict)
// 2. One deleted a line, the other modified the same line (delete-modify conflict)
// 3. Both added different content starting from an empty file (empty file conflict)
// 4. Both appended different content at the end of the same line (append conflict)
//
// 冲突情况：
// 1. 两方都修改了同一行（修改-修改冲突）
// 2. 一方删除某行，另一方修改同一行（删除-修改冲突）
// 3. 两方从空文件开始各自添加不同内容（空文件冲突）
// 4. 两方在同一行末尾追加不同内容（追加冲突）
//
// Non-conflict scenarios:
// - Both add new lines at the end of the file (can merge)
// - Both delete the same line (consistent results)
// - Both modification results are the same (consistent results)
//
// 非冲突情况：
// - 两方在文件末尾各自添加新行（可以合并）
// - 两方删除相同行（结果一致）
// - 两方修改结果相同（结果一致）
func hasConflict(pc1Diffs, pc2Diffs []diffmatchpatch.Diff) bool {
	// Extract line-level changes
	// 提取行级别的变更
	pc1Changes := extractLineChangesFromDiffs(pc1Diffs)
	pc2Changes := extractLineChangesFromDiffs(pc2Diffs)

	// Special case: Both just add new lines at the end, not a conflict
	// 特殊情况：两方都只是在末尾添加新行，不是冲突
	pc1OnlyAppend := isOnlyAppendAtEnd(pc1Changes)
	pc2OnlyAppend := isOnlyAppendAtEnd(pc2Changes)
	if pc1OnlyAppend && pc2OnlyAppend {
		return false
	}

	// Check if there are line-level conflicts
	// 检查是否有行级别的冲突
	for lineNum, changes1 := range pc1Changes {
		if changes2, exists := pc2Changes[lineNum]; exists {
			// Both sides operated on the same line
			// 两方都操作了同一行

			// If both are only inserting new lines at the end (starting with newline), not a conflict
			// 如果两方都是在末尾添加新行（以换行符开头），不是冲突
			if isAllNewLineAppendsAtEnd(changes1) && isAllNewLineAppendsAtEnd(changes2) {
				continue
			}

			// If both sides made the exact same sequence of changes on this line, not a conflict
			// 如果两方在该行上的全部变更序列完全一致，不是冲突
			if lineChangesEqual(changes1, changes2) {
				continue
			}

			// Other scenarios are conflicts
			// 其他情况都是冲突
			return true
		}
	}

	return false
}

// lineChangeType line change type // 行变更类型
type lineChangeType int

const (
	lineModified lineChangeType = iota // Line modified // 行被修改
	lineDeleted                        // Line deleted // 行被删除
	lineInserted                       // New line inserted // 新插入的行
)

// lineChange represents a single change to a line // lineChange 表示对某一行的单次变更
type lineChange struct {
	changeType lineChangeType
	col        int    // Byte offset within the line in base text // 在原文该行中的列偏移
	oldContent string // Deleted text segment (if deleted or modified) // 删除的原文片段
	newContent string // Inserted/replacement text (if modified or inserted) // 修改/插入后的内容
	isAtEnd    bool   // Whether it is an operation at the end of the file // 是否是在文件末尾的操作
}

func lineChangesEqual(a, b []lineChange) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].changeType != b[i].changeType ||
			a[i].col != b[i].col ||
			a[i].oldContent != b[i].oldContent ||
			a[i].newContent != b[i].newContent {
			return false
		}
	}
	return true
}

func isAllNewLineAppendsAtEnd(changes []lineChange) bool {
	if len(changes) == 0 {
		return false
	}
	for _, c := range changes {
		if c.changeType != lineInserted || !c.isAtEnd || len(c.newContent) == 0 || c.newContent[0] != '\n' {
			return false
		}
	}
	return true
}

// extractLineChangesFromDiffs extracts all line-level changes from diffs without overwriting
// multiple non-contiguous edits on the same line.
// extractLineChangesFromDiffs 从 diff 中提取每行的全部变更序列，避免同行多处编辑后者覆盖前者导致冲突漏检。
func extractLineChangesFromDiffs(diffs []diffmatchpatch.Diff) map[int][]lineChange {
	changes := make(map[int][]lineChange)
	lineNum := 0
	col := 0
	totalLines := 0

	// First calculate total lines of original text
	// 首先计算原文总行数
	for _, d := range diffs {
		if d.Type == diffmatchpatch.DiffEqual || d.Type == diffmatchpatch.DiffDelete {
			totalLines += strings.Count(d.Text, "\n")
		}
	}

	// Traverse diff, record all changes for each line
	// 遍历 diff，记录每行的全部变更
	for i, d := range diffs {
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			if lastNL := strings.LastIndexByte(d.Text, '\n'); lastNL >= 0 {
				lineNum += strings.Count(d.Text, "\n")
				col = len(d.Text) - lastNL - 1
			} else {
				col += len(d.Text)
			}

		case diffmatchpatch.DiffDelete:
			// Check if immediately followed by insert (represents modification)
			// 检查是否紧跟插入（表示修改）
			isModify := i+1 < len(diffs) && diffs[i+1].Type == diffmatchpatch.DiffInsert
			var newContent string
			if isModify {
				newContent = diffs[i+1].Text
			}

			parts := strings.Split(d.Text, "\n")
			for idx, part := range parts {
				hasNewline := idx < len(parts)-1
				if !hasNewline && part == "" {
					// Deleted text ended with '\n'; do not mark the following line.
					continue
				}

				oldSeg := part
				if hasNewline {
					oldSeg += "\n"
				}

				changeType := lineDeleted
				if isModify {
					changeType = lineModified
				}

				changes[lineNum] = append(changes[lineNum], lineChange{
					changeType: changeType,
					col:        col,
					oldContent: oldSeg,
					newContent: newContent,
					isAtEnd:    lineNum >= totalLines-1,
				})

				if hasNewline {
					lineNum++
					col = 0
				} else {
					col += len(part)
				}
			}

		case diffmatchpatch.DiffInsert:
			// Pure insertion (no preceding delete)
			// 纯插入（前面不是删除）
			if i == 0 || diffs[i-1].Type != diffmatchpatch.DiffDelete {
				changes[lineNum] = append(changes[lineNum], lineChange{
					changeType: lineInserted,
					col:        col,
					newContent: d.Text,
					isAtEnd:    lineNum >= totalLines,
				})
			}
		}
	}

	return changes
}

// isOnlyAppendAtEnd checks if changes are only adding new lines at the end of file
// Note: Appending content at the end of an existing line is not considered "adding new lines at the end"
// isOnlyAppendAtEnd 检查变更是否只是在文件末尾添加新行
// 注意：在现有行末尾追加内容不算"末尾添加新行"
func isOnlyAppendAtEnd(changes map[int][]lineChange) bool {
	if len(changes) == 0 {
		return false
	}
	for _, lineChanges := range changes {
		if !isAllNewLineAppendsAtEnd(lineChanges) {
			return false
		}
	}
	return true
}

// extractInsertInfos extracts position and content of pure insertion operations from diff list
// Pure insertion refers to insertion without preceding delete operation (not part of replacement)
// Note: This function is retained for other purposes but no longer used for conflict detection
// extractInsertInfos 从 diff 列表中提取纯插入操作的位置和内容
// 纯插入是指前面没有删除操作的插入（不是替换的一部分）
// 注意：此函数保留用于其他用途，但不再用于冲突检测
func extractInsertInfos(diffs []diffmatchpatch.Diff) []insertInfo {
	var infos []insertInfo
	pos := 0

	for i, d := range diffs {
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			pos += len(d.Text)
		case diffmatchpatch.DiffDelete:
			pos += len(d.Text)
		case diffmatchpatch.DiffInsert:
			// Only when previous is not delete, it is a pure insertion
			// 只有前一个不是删除时，才是纯插入
			if i == 0 || diffs[i-1].Type != diffmatchpatch.DiffDelete {
				infos = append(infos, insertInfo{
					Position: pos,
					Content:  d.Text,
				})
			}
		}
	}

	return infos
}

// extractDeleteRanges extracts position range of delete operations from diff list
// Note: This function is preserved for other purposes
// extractDeleteRanges 从 diff 列表中提取删除操作的位置范围
// 注意：此函数保留用于其他用途
func extractDeleteRanges(diffs []diffmatchpatch.Diff) []textRange {
	var ranges []textRange
	pos := 0

	for _, d := range diffs {
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			pos += len(d.Text)
		case diffmatchpatch.DiffDelete:
			ranges = append(ranges, textRange{
				Start: pos,
				End:   pos + len(d.Text),
			})
			pos += len(d.Text)
		case diffmatchpatch.DiffInsert:
			// Insert operation does not change position in original text
			// 插入操作不改变在原文中的位置
		}
	}

	return ranges
}

// extractModifyRanges extracts position range of modification operations from diff list
// Modification is defined as: delete immediately followed by insertion
// Note: This function is preserved for other purposes
// extractModifyRanges 从 diff 列表中提取修改操作的位置范围
// 修改被定义为：删除后紧跟插入
// 注意：此函数保留用于其他用途
func extractModifyRanges(diffs []diffmatchpatch.Diff) []textRange {
	var ranges []textRange
	pos := 0

	for i, d := range diffs {
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			pos += len(d.Text)
		case diffmatchpatch.DiffDelete:
			// Check if followed by insertion (represents modification)
			// 检查是否紧跟插入（表示修改）
			if i+1 < len(diffs) && diffs[i+1].Type == diffmatchpatch.DiffInsert {
				ranges = append(ranges, textRange{
					Start: pos,
					End:   pos + len(d.Text),
				})
			}
			pos += len(d.Text)
		case diffmatchpatch.DiffInsert:
			// 插入操作不改变在原文中的位置
		}
	}

	return ranges
}

// rangesOverlap checks if two ranges overlap
// rangesOverlap 检查两个范围是否重叠
func rangesOverlap(r1, r2 textRange) bool {
	return r1.Start < r2.End && r2.Start < r1.End
}
