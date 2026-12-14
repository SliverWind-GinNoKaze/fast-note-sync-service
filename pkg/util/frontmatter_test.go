package util

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingYAMLMarshaler struct{}

func (failingYAMLMarshaler) MarshalYAML() (interface{}, error) {
	return nil, errors.New("intentional marshal failure")
}

func TestParseFrontmatter(t *testing.T) {
	tests := []struct {
		name               string
		content            string
		wantYaml           map[string]interface{}
		wantBody           string
		wantHasFrontmatter bool
	}{
		{
			name:               "Standard LF",
			content:            "---\ntags: [work]\n---\nHello",
			wantYaml:           map[string]interface{}{"tags": []interface{}{"work"}},
			wantBody:           "Hello",
			wantHasFrontmatter: true,
		},
		{
			name:               "Standard CRLF",
			content:            "---\r\ntags: [work]\r\n---\r\nHello",
			wantYaml:           map[string]interface{}{"tags": []interface{}{"work"}},
			wantBody:           "Hello",
			wantHasFrontmatter: true,
		},
		{
			name:               "Mixed Line Endings",
			content:            "---\r\ntags: [work]\n---\r\nHello",
			wantYaml:           map[string]interface{}{"tags": []interface{}{"work"}},
			wantBody:           "Hello",
			wantHasFrontmatter: true,
		},
		{
			name:               "No Frontmatter",
			content:            "Hello World",
			wantYaml:           nil,
			wantBody:           "Hello World",
			wantHasFrontmatter: false,
		},
		{
			name:               "Empty content",
			content:            "",
			wantYaml:           nil,
			wantBody:           "",
			wantHasFrontmatter: false,
		},
		{
			name:               "Closing delimiter must be on its own line (ignore ---foo and ----)",
			content:            "---\ntitle: test\ndesc: |\n  ---foo\n  ----\n---\nBody with ---foo",
			wantYaml:           map[string]interface{}{"title": "test", "desc": "---foo\n----\n"},
			wantBody:           "Body with ---foo",
			wantHasFrontmatter: true,
		},
		{
			name:               "Unclosed frontmatter when only ---foo exists",
			content:            "---\ntitle: test\n---foo\nBody",
			wantYaml:           nil,
			wantBody:           "---\ntitle: test\n---foo\nBody",
			wantHasFrontmatter: false,
		},
		{
			name:               "Closing delimiter at EOF",
			content:            "---\ntitle: eof\n---",
			wantYaml:           map[string]interface{}{"title": "eof"},
			wantBody:           "",
			wantHasFrontmatter: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotYaml, gotBody, gotHasFrontmatter := ParseFrontmatter(tt.content)
			if gotHasFrontmatter != tt.wantHasFrontmatter {
				t.Errorf("ParseFrontmatter() gotHasFrontmatter = %v, want %v", gotHasFrontmatter, tt.wantHasFrontmatter)
			}
			if !reflect.DeepEqual(gotYaml, tt.wantYaml) {
				t.Errorf("ParseFrontmatter() gotYaml = %#v, want %#v", gotYaml, tt.wantYaml)
			}
			if gotBody != tt.wantBody {
				t.Errorf("ParseFrontmatter() gotBody = %q, want %q", gotBody, tt.wantBody)
			}
		})
	}
}

func TestSplitFrontmatterRaw(t *testing.T) {
	raw := "---\r\n# top comment\r\nz_key: \"value\" # inline\r\na_key: [one, two]\r\n---\r\nBody line 1\r\n---foo\r\n"
	fmBlock, body, hasFM := SplitFrontmatterRaw(raw)
	require.True(t, hasFM)
	assert.Equal(t, "---\r\n# top comment\r\nz_key: \"value\" # inline\r\na_key: [one, two]\r\n---\r\n", fmBlock)
	assert.Equal(t, "Body line 1\r\n---foo\r\n", body)
	assert.Equal(t, raw, fmBlock+body)

	// Without frontmatter
	noFM := "Just a body\n---\nnot frontmatter"
	fmBlock, body, hasFM = SplitFrontmatterRaw(noFM)
	assert.False(t, hasFM)
	assert.Empty(t, fmBlock)
	assert.Equal(t, noFM, body)

	// ---foo and ---- inside frontmatter must not truncate
	tricky := "---\nnote: |\n  ---foo\n  ----\n---\nReal body"
	fmBlock, body, hasFM = SplitFrontmatterRaw(tricky)
	require.True(t, hasFM)
	assert.Equal(t, "---\nnote: |\n  ---foo\n  ----\n---\n", fmBlock)
	assert.Equal(t, "Real body", body)
	assert.Equal(t, tricky, fmBlock+body)
}

func TestReconstructContent_DoesNotDropFrontmatterOnMarshalError(t *testing.T) {
	data := map[string]interface{}{
		"title": "Keep Me",
		"bad":   failingYAMLMarshaler{},
	}

	_, err := ReconstructContentWithError(data, "Body text")
	assert.Error(t, err)

	reconstructed := ReconstructContent(data, "Body text")
	assert.Contains(t, reconstructed, "title: Keep Me")
	assert.Contains(t, reconstructed, "Body text")
	assert.True(t, strings.HasPrefix(reconstructed, "---\n"))
}

func TestPatchFrontmatterPreserving(t *testing.T) {
	t.Run("preserves key order, comments, quote style, and flow array", func(t *testing.T) {
		orig := strings.Join([]string{
			"---",
			"# header comment",
			`z_title: "Original Title" # inline title comment`,
			`a_tags: ["work", "go"]`,
			`m_status: 'draft'`,
			"---",
			"",
			"Body paragraph",
		}, "\n")

		updated, changed, err := PatchFrontmatterPreserving(orig, map[string]interface{}{
			"z_title": "Updated Title",
			"a_tags":  []string{"work", "go", "sync"},
		}, nil)
		require.NoError(t, err)
		require.True(t, changed)

		// Header and inline comments preserved
		assert.Contains(t, updated, "# header comment")
		assert.Contains(t, updated, "# inline title comment")

		// Double quotes and single quotes preserved
		assert.Contains(t, updated, `z_title: "Updated Title"`)
		assert.Contains(t, updated, `m_status: 'draft'`)

		// Flow style array and element quotes preserved
		assert.Contains(t, updated, `a_tags: ["work", "go", "sync"]`)

		// Key order preserved: z_title before a_tags before m_status
		idxZ := strings.Index(updated, "z_title:")
		idxA := strings.Index(updated, "a_tags:")
		idxM := strings.Index(updated, "m_status:")
		assert.True(t, idxZ < idxA && idxA < idxM, "expected key order z < a < m in:\n%s", updated)

		// Body untouched
		assert.True(t, strings.HasSuffix(updated, "\n---\n\nBody paragraph"))
	})

	t.Run("preserves CRLF line endings", func(t *testing.T) {
		orig := "---\r\nz_key: \"old\"\r\na_key: [1, 2]\r\n---\r\nLine 1\r\nLine 2\r\n"
		updated, changed, err := PatchFrontmatterPreserving(orig, map[string]interface{}{
			"z_key": "new",
		}, nil)
		require.NoError(t, err)
		require.True(t, changed)

		// Every newline must be CRLF
		withoutCRLF := strings.ReplaceAll(updated, "\r\n", "")
		assert.NotContains(t, withoutCRLF, "\n", "unexpected bare LF in CRLF document: %q", updated)
		assert.Contains(t, updated, "z_key: \"new\"\r\n")
		assert.True(t, strings.HasSuffix(updated, "---\r\nLine 1\r\nLine 2\r\n"))
	})

	t.Run("no-op returns changed=false and exact original content", func(t *testing.T) {
		orig := "---\r\n# keep me\r\nz_title: \"Same\"\r\ncount: 42\r\ntags: [a, b]\r\n---\r\nBody"
		updated, changed, err := PatchFrontmatterPreserving(orig, map[string]interface{}{
			"z_title": "Same",
			"count":   float64(42), // JSON float64 equivalent to YAML int
			"tags":    []interface{}{"a", "b"},
		}, []string{"non_existent_key"})
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, orig, updated)
	})

	t.Run("add, update, and delete keys", func(t *testing.T) {
		orig := "---\nkeep: 1\nremove_me: bye\nmodify: old\n---\nBody"
		updated, changed, err := PatchFrontmatterPreserving(orig, map[string]interface{}{
			"modify": "new",
			"added":  true,
		}, []string{"remove_me"})
		require.NoError(t, err)
		require.True(t, changed)

		assert.NotContains(t, updated, "remove_me")
		assert.Contains(t, updated, "keep: 1")
		assert.Contains(t, updated, "modify: new")
		assert.Contains(t, updated, "added: true")
		assert.True(t, strings.HasSuffix(updated, "---\nBody"))
	})

	t.Run("adds frontmatter to document without frontmatter", func(t *testing.T) {
		orig := "# Heading\n\nBody text\n---foo\n"
		updated, changed, err := PatchFrontmatterPreserving(orig, map[string]interface{}{
			"title": "New Note",
			"tags":  []string{"inbox"},
		}, nil)
		require.NoError(t, err)
		require.True(t, changed)
		assert.True(t, strings.HasPrefix(updated, "---\n"))
		assert.True(t, strings.HasSuffix(updated, "---\n"+orig))

		parsed, body, hasFM := ParseFrontmatter(updated)
		require.True(t, hasFM)
		assert.Equal(t, "New Note", parsed["title"])
		assert.Equal(t, orig, body)
	})

	t.Run("no frontmatter with only deletes is a no-op", func(t *testing.T) {
		orig := "# Plain body"
		updated, changed, err := PatchFrontmatterPreserving(orig, nil, []string{"title"})
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, orig, updated)
	})

	t.Run("deleting all keys removes frontmatter cleanly", func(t *testing.T) {
		orig := "---\nonly_key: 1\n---\nBody"
		updated, changed, err := PatchFrontmatterPreserving(orig, nil, []string{"only_key"})
		require.NoError(t, err)
		require.True(t, changed)
		assert.Equal(t, "Body", updated)
	})

	t.Run("multiline content with ---foo inside YAML and body is not truncated", func(t *testing.T) {
		orig := "---\nsummary: |\n  line1\n  ---foo\n  ----\nstatus: draft\n---\nBody line\n---foo\nMore body"
		updated, changed, err := PatchFrontmatterPreserving(orig, map[string]interface{}{
			"status": "published",
		}, nil)
		require.NoError(t, err)
		require.True(t, changed)
		assert.Contains(t, updated, "status: published")
		assert.Contains(t, updated, "---foo")
		assert.True(t, strings.HasSuffix(updated, "---\nBody line\n---foo\nMore body"))
	})
}
