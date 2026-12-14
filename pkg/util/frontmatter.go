// Package util provides common utility functions
// Package util 提供通用工具函数
package util

import (
	"bytes"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const frontmatterDelimiter = "---"

// locateFrontmatter locates the YAML frontmatter block strictly at the start of content.
// The opening delimiter must be "---\n" or "---\r\n", and the closing delimiter must be
// "---" alone on its own line (followed only by "\r\n", "\n", or EOF).
func locateFrontmatter(content string) (fmBlock, yamlRaw, body, lineEnding, closingNewline string, hasFM bool) {
	if content == "" {
		return "", "", content, "", "", false
	}

	var startOffset int
	if strings.HasPrefix(content, frontmatterDelimiter+"\r\n") {
		startOffset = len(frontmatterDelimiter) + 2
		lineEnding = "\r\n"
	} else if strings.HasPrefix(content, frontmatterDelimiter+"\n") {
		startOffset = len(frontmatterDelimiter) + 1
		lineEnding = "\n"
	} else {
		return "", "", content, "", "", false
	}

	pos := startOffset
	for pos <= len(content) {
		var lineEnd, nextPos int
		var nl string
		if nlIdx := strings.IndexByte(content[pos:], '\n'); nlIdx == -1 {
			lineEnd = len(content)
			nextPos = len(content)
			nl = ""
		} else {
			lineEnd = pos + nlIdx
			nextPos = lineEnd + 1
			nl = "\n"
		}

		line := content[pos:lineEnd]
		lineNoCR := line
		if strings.HasSuffix(line, "\r") {
			lineNoCR = line[:len(line)-1]
			if nl == "\n" {
				nl = "\r\n"
			}
		}

		if lineNoCR == frontmatterDelimiter {
			yamlRaw = content[startOffset:pos]
			fmBlock = content[:nextPos]
			body = content[nextPos:]
			return fmBlock, yamlRaw, body, lineEnding, nl, true
		}

		if nextPos >= len(content) {
			break
		}
		pos = nextPos
	}

	return "", "", content, "", "", false
}

// SplitFrontmatterRaw splits content into the raw frontmatter block (including delimiters
// and original line endings/comments/order) and the body without parsing or rewriting YAML.
// When hasFM is true, fmBlock + body == content.
// SplitFrontmatterRaw 仅做字节定位切分，保留原样 frontmatter 字节（含原始换行符、注释、键序）与正文。
func SplitFrontmatterRaw(content string) (fmBlock string, body string, hasFM bool) {
	fmBlock, _, body, _, _, hasFM = locateFrontmatter(content)
	if !hasFM {
		return "", content, false
	}
	return fmBlock, body, true
}

// ParseFrontmatter extracts YAML frontmatter from content
// Returns the parsed YAML as a map, the body (content after frontmatter), and whether frontmatter exists
// ParseFrontmatter 从内容中提取 YAML frontmatter
// 返回解析后的 YAML map、正文（frontmatter 之后的内容）以及是否存在 frontmatter
func ParseFrontmatter(content string) (yamlData map[string]interface{}, body string, hasFrontmatter bool) {
	_, yamlRaw, parsedBody, _, _, hasFM := locateFrontmatter(content)
	if !hasFM {
		return nil, content, false
	}

	yamlContent := strings.ReplaceAll(yamlRaw, "\r\n", "\n")

	// Parse YAML
	// 解析 YAML
	yamlData = make(map[string]interface{})
	if err := yaml.Unmarshal([]byte(yamlContent), &yamlData); err != nil {
		// If YAML parsing fails, return as if no frontmatter
		// 如果 YAML 解析失败，则当作没有 frontmatter 返回
		return nil, content, false
	}

	return yamlData, parsedBody, true
}

// MergeFrontmatter merges updates into existing frontmatter and removes specified keys
// MergeFrontmatter 将更新合并到现有的 frontmatter 中并移除指定的键
func MergeFrontmatter(existing, updates map[string]interface{}, removeKeys []string) map[string]interface{} {
	result := make(map[string]interface{})

	// Copy existing values
	// 复制现有值
	for k, v := range existing {
		result[k] = v
	}

	// Apply updates
	// 应用更新
	for k, v := range updates {
		result[k] = v
	}

	// Remove specified keys
	// 移除指定的键
	for _, key := range removeKeys {
		delete(result, key)
	}

	return result
}

func safeMarshalYAML(v interface{}) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
			err = fmt.Errorf("yaml marshal panic: %v", r)
		}
	}()
	return yaml.Marshal(v)
}

func formatFrontmatterBlock(yamlBytes []byte, body, lineEnding string) string {
	var sb strings.Builder
	sb.WriteString(frontmatterDelimiter)
	sb.WriteString(lineEnding)
	sb.Write(yamlBytes)
	if len(yamlBytes) > 0 && !bytes.HasSuffix(yamlBytes, []byte("\n")) {
		sb.WriteString(lineEnding)
	}
	sb.WriteString(frontmatterDelimiter)
	sb.WriteString(lineEnding)
	sb.WriteString(body)
	return sb.String()
}

// ReconstructContentWithError rebuilds content with frontmatter and returns an error if YAML marshaling fails.
// ReconstructContentWithError 使用 frontmatter 重新构建内容，在 YAML 序列化失败时返回明确错误而非丢失 frontmatter。
func ReconstructContentWithError(yamlData map[string]interface{}, body string) (string, error) {
	if len(yamlData) == 0 {
		return body, nil
	}

	yamlBytes, err := safeMarshalYAML(yamlData)
	if err != nil {
		return "", err
	}

	return formatFrontmatterBlock(yamlBytes, body, "\n"), nil
}

// ReconstructContent rebuilds content with frontmatter.
// If full YAML marshaling fails due to an unmarshalable value, it preserves all marshalable keys
// and stringifies unmarshalable values instead of silently dropping the entire frontmatter block.
// ReconstructContent 使用 frontmatter 重新构建内容。
// 若 yaml.Marshal 失败，降级保留所有可序列化字段并将异常值转为字符串，绝不静默丢失整块 frontmatter。
func ReconstructContent(yamlData map[string]interface{}, body string) string {
	if len(yamlData) == 0 {
		return body
	}

	reconstructed, err := ReconstructContentWithError(yamlData, body)
	if err == nil {
		return reconstructed
	}

	// Fallback: sanitize only values that fail YAML marshaling so valid frontmatter keys are never lost.
	sanitized := make(map[string]interface{}, len(yamlData))
	for k, v := range yamlData {
		if _, merr := safeMarshalYAML(map[string]interface{}{k: v}); merr == nil {
			sanitized[k] = v
		} else {
			sanitized[k] = fmt.Sprintf("%v", v)
		}
	}

	yamlBytes, err := safeMarshalYAML(sanitized)
	if err != nil {
		return body
	}
	return formatFrontmatterBlock(yamlBytes, body, "\n")
}

// PatchFrontmatterPreserving updates and deletes frontmatter keys in-place using gopkg.in/yaml.v3 AST,
// preserving key order, comments, quote/flow styles, and original CRLF/LF line endings.
// Returns changed=false and the original content untouched when no effective changes occur.
// PatchFrontmatterPreserving 基于 yaml.Node AST 原位更新/删除 frontmatter，保序、保注释、保引号/流式数组风格与原始换行符；
// 无实际变更时返回 changed=false 与原始 content。
func PatchFrontmatterPreserving(content string, updates map[string]interface{}, deletes []string) (newContent string, changed bool, err error) {
	deleteSet := make(map[string]bool, len(deletes))
	for _, k := range deletes {
		deleteSet[k] = true
	}

	effectiveUpdates := make(map[string]interface{}, len(updates))
	for k, v := range updates {
		if !deleteSet[k] {
			effectiveUpdates[k] = v
		}
	}

	_, yamlRaw, body, lineEnding, closingNewline, hasFM := locateFrontmatter(content)

	if !hasFM {
		if len(effectiveUpdates) == 0 {
			return content, false, nil
		}

		targetLE := "\n"
		if strings.Contains(content, "\r\n") {
			targetLE = "\r\n"
		}

		mapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		keys := sortedKeys(effectiveUpdates)
		for _, k := range keys {
			valNode, encErr := encodeValueNode(effectiveUpdates[k])
			if encErr != nil {
				return content, false, encErr
			}
			mapping.Content = append(mapping.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
				valNode,
			)
		}

		encoded, encErr := encodeYAMLNode(&yaml.Node{
			Kind:    yaml.DocumentNode,
			Content: []*yaml.Node{mapping},
		}, 2)
		if encErr != nil {
			return content, false, encErr
		}
		if targetLE == "\r\n" {
			encoded = strings.ReplaceAll(encoded, "\n", "\r\n")
		}

		var sb strings.Builder
		sb.WriteString(frontmatterDelimiter)
		sb.WriteString(targetLE)
		sb.WriteString(encoded)
		sb.WriteString(frontmatterDelimiter)
		sb.WriteString(targetLE)
		sb.WriteString(content)
		return sb.String(), true, nil
	}

	yamlLF := strings.ReplaceAll(yamlRaw, "\r\n", "\n")

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(yamlLF), &doc); err != nil {
		return content, false, err
	}

	if len(doc.Content) == 0 {
		if len(effectiveUpdates) == 0 {
			return content, false, nil
		}
		doc = yaml.Node{
			Kind: yaml.DocumentNode,
			Content: []*yaml.Node{
				{Kind: yaml.MappingNode, Tag: "!!map"},
			},
		}
	}

	mapping := doc.Content[0]
	if mapping.Kind != yaml.MappingNode {
		return content, false, fmt.Errorf("frontmatter root is not a YAML mapping")
	}

	didChange := false
	handled := make(map[string]bool, len(effectiveUpdates))
	newNodes := make([]*yaml.Node, 0, len(mapping.Content)+len(effectiveUpdates)*2)

	for i := 0; i+1 < len(mapping.Content); i += 2 {
		kNode := mapping.Content[i]
		vNode := mapping.Content[i+1]
		key := kNode.Value

		if deleteSet[key] {
			didChange = true
			continue
		}

		if newVal, ok := effectiveUpdates[key]; ok {
			handled[key] = true
			var existingVal interface{}
			_ = vNode.Decode(&existingVal)
			if !yamlValuesEqual(existingVal, newVal) {
				newVNode, encErr := encodeValueNode(newVal)
				if encErr != nil {
					return content, false, encErr
				}
				preserveNodeStyleAndComments(vNode, newVNode)
				vNode = newVNode
				didChange = true
			}
		}

		newNodes = append(newNodes, kNode, vNode)
	}

	// Append newly added keys in sorted order for deterministic output
	var addedKeys []string
	for k := range effectiveUpdates {
		if !handled[k] {
			addedKeys = append(addedKeys, k)
		}
	}
	sort.Strings(addedKeys)

	for _, k := range addedKeys {
		valNode, encErr := encodeValueNode(effectiveUpdates[k])
		if encErr != nil {
			return content, false, encErr
		}
		newNodes = append(newNodes,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k},
			valNode,
		)
		didChange = true
	}

	if !didChange {
		return content, false, nil
	}

	mapping.Content = newNodes
	if len(mapping.Content) == 0 {
		return body, true, nil
	}

	indent := detectYAMLIndent(yamlLF)
	encoded, encErr := encodeYAMLNode(&doc, indent)
	if encErr != nil {
		return content, false, encErr
	}
	if lineEnding == "\r\n" {
		encoded = strings.ReplaceAll(encoded, "\n", "\r\n")
	}

	closeNL := closingNewline
	if closeNL == "" && body != "" {
		closeNL = lineEnding
	}

	var sb strings.Builder
	sb.WriteString(frontmatterDelimiter)
	sb.WriteString(lineEnding)
	sb.WriteString(encoded)
	sb.WriteString(frontmatterDelimiter)
	sb.WriteString(closeNL)
	sb.WriteString(body)
	return sb.String(), true, nil
}

func sortedKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func encodeValueNode(v interface{}) (node *yaml.Node, err error) {
	defer func() {
		if r := recover(); r != nil {
			node = nil
			err = fmt.Errorf("yaml encode panic: %v", r)
		}
	}()
	n := &yaml.Node{}
	if err := n.Encode(v); err != nil {
		return nil, err
	}
	return n, nil
}

func encodeYAMLNode(doc *yaml.Node, indent int) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)
	if err := enc.Encode(doc); err != nil {
		_ = enc.Close()
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	out := buf.String()
	// Strip optional leading document separator if yaml.v3 emitted one
	out = strings.TrimPrefix(out, "---\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}

func detectYAMLIndent(yamlLF string) int {
	for _, line := range strings.Split(yamlLF, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		spaces := len(line) - len(trimmed)
		if spaces >= 2 && spaces <= 8 {
			return spaces
		}
	}
	return 2
}

func preserveNodeStyleAndComments(oldNode, newNode *yaml.Node) {
	if oldNode == nil || newNode == nil {
		return
	}

	newNode.HeadComment = oldNode.HeadComment
	newNode.LineComment = oldNode.LineComment
	newNode.FootComment = oldNode.FootComment

	switch {
	case oldNode.Kind == yaml.ScalarNode && newNode.Kind == yaml.ScalarNode:
		if oldNode.Tag == "!!str" && newNode.Tag == "!!str" {
			switch oldNode.Style {
			case yaml.DoubleQuotedStyle:
				newNode.Style = yaml.DoubleQuotedStyle
			case yaml.SingleQuotedStyle:
				if !strings.ContainsAny(newNode.Value, "\n\r") {
					newNode.Style = yaml.SingleQuotedStyle
				}
			case yaml.LiteralStyle, yaml.FoldedStyle:
				if strings.Contains(newNode.Value, "\n") {
					newNode.Style = oldNode.Style
				}
			}
		}
	case oldNode.Kind == yaml.SequenceNode && newNode.Kind == yaml.SequenceNode:
		if oldNode.Style&yaml.FlowStyle != 0 {
			newNode.Style |= yaml.FlowStyle
		}
		// If existing sequence elements share a quote style, preserve it for string items
		var commonQuoteStyle yaml.Style
		hasStringItem := false
		consistent := true
		for _, item := range oldNode.Content {
			if item.Kind == yaml.ScalarNode && item.Tag == "!!str" {
				if !hasStringItem {
					commonQuoteStyle = item.Style
					hasStringItem = true
				} else if item.Style != commonQuoteStyle {
					consistent = false
					break
				}
			}
		}
		if hasStringItem && consistent && (commonQuoteStyle == yaml.DoubleQuotedStyle || commonQuoteStyle == yaml.SingleQuotedStyle) {
			for _, item := range newNode.Content {
				if item.Kind == yaml.ScalarNode && item.Tag == "!!str" {
					item.Style = commonQuoteStyle
				}
			}
		}
	case oldNode.Kind == yaml.MappingNode && newNode.Kind == yaml.MappingNode:
		if oldNode.Style&yaml.FlowStyle != 0 {
			newNode.Style |= yaml.FlowStyle
		}
	}
}

func yamlValuesEqual(a, b interface{}) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}

	// Time comparison
	if ta, ok := a.(time.Time); ok {
		if tb, ok := b.(time.Time); ok {
			return ta.Equal(tb)
		}
		return false
	}

	// Numeric comparison (e.g. YAML int vs JSON float64)
	if fa, ok := toFloat64(a); ok {
		if fb, ok := toFloat64(b); ok {
			if math.IsNaN(fa) && math.IsNaN(fb) {
				return true
			}
			return fa == fb
		}
		return false
	}

	va := reflect.ValueOf(a)
	vb := reflect.ValueOf(b)

	// Slice/Array comparison
	if (va.Kind() == reflect.Slice || va.Kind() == reflect.Array) &&
		(vb.Kind() == reflect.Slice || vb.Kind() == reflect.Array) {
		if va.Len() != vb.Len() {
			return false
		}
		for i := 0; i < va.Len(); i++ {
			if !yamlValuesEqual(va.Index(i).Interface(), vb.Index(i).Interface()) {
				return false
			}
		}
		return true
	}

	// Map comparison
	if va.Kind() == reflect.Map && vb.Kind() == reflect.Map {
		if va.Len() != vb.Len() {
			return false
		}
		ma := normalizeStringMap(va)
		mb := normalizeStringMap(vb)
		if ma == nil || mb == nil || len(ma) != len(mb) {
			return reflect.DeepEqual(a, b)
		}
		for k, valA := range ma {
			valB, exists := mb[k]
			if !exists || !yamlValuesEqual(valA, valB) {
				return false
			}
		}
		return true
	}

	return reflect.DeepEqual(a, b)
}

func toFloat64(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

func normalizeStringMap(v reflect.Value) map[string]interface{} {
	out := make(map[string]interface{}, v.Len())
	iter := v.MapRange()
	for iter.Next() {
		k, ok := iter.Key().Interface().(string)
		if !ok {
			return nil
		}
		out[k] = iter.Value().Interface()
	}
	return out
}
