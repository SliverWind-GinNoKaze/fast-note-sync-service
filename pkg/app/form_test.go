package app

import (
	"bytes"
	"crypto/tls"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRequestParam verifies the correctness of RequestParam extraction across query parameters, post forms, and JSON bodies.
// TestRequestParam 验证 RequestParam 从查询参数、表单及 JSON Body 中提取参数的正确性。
func TestRequestParam(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("Query parameter", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/test?vault=myvault&id=123", nil)

		assert.Equal(t, "myvault", RequestParam(c, "vault"))
		assert.Equal(t, "123", RequestParam(c, "id"))
		assert.Equal(t, "", RequestParam(c, "nonexistent"))
	})

	t.Run("PostForm parameter", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body := "vault=formvault&status=true"
		c.Request = httptest.NewRequest("POST", "/api/test", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		assert.Equal(t, "formvault", RequestParam(c, "vault"))
		assert.Equal(t, "true", RequestParam(c, "status"))
	})

	t.Run("JSON Body parameter with stream restoration", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		jsonBody := `{"vault":"jsonvault","id":456,"active":true}`
		c.Request = httptest.NewRequest("POST", "/api/test", bytes.NewBufferString(jsonBody))
		c.Request.Header.Set("Content-Type", "application/json")

		// 1. Verify parameter extraction
		assert.Equal(t, "jsonvault", RequestParam(c, "vault"))
		assert.Equal(t, "456", RequestParam(c, "id"))
		assert.Equal(t, "true", RequestParam(c, "active"))

		// 2. Verify that c.Request.Body is fully restored and can be read again downstream
		// 验证 c.Request.Body 已完全复原，下游仍可二次读取
		readBytes, err := io.ReadAll(c.Request.Body)
		assert.NoError(t, err)
		assert.JSONEq(t, jsonBody, string(readBytes))
	})

	t.Run("Empty and invalid content", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/test", nil)
		assert.Equal(t, "", RequestParam(c, "vault"))

		c.Request = httptest.NewRequest("POST", "/api/test", bytes.NewBufferString("invalid json"))
		c.Request.Header.Set("Content-Type", "application/json")
		assert.Equal(t, "", RequestParam(c, "vault"))
	})

	t.Run("Case-insensitive JSON key matching and conflict protection (#458)", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/test", bytes.NewBufferString(`{"Vault":"secret-vault"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		assert.Equal(t, "secret-vault", RequestParam(c, "vault"))

		// Identical values across case variants are allowed
		w2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(w2)
		c2.Request = httptest.NewRequest("POST", "/api/test", bytes.NewBufferString(`{"vault":"same","Vault":"same"}`))
		c2.Request.Header.Set("Content-Type", "application/json")
		assert.Equal(t, "same", RequestParam(c2, "vault"))

		// Conflicting values across case variants return non-empty sentinel to fail closed
		w3 := httptest.NewRecorder()
		c3, _ := gin.CreateTestContext(w3)
		c3.Request = httptest.NewRequest("POST", "/api/test", bytes.NewBufferString(`{"vault":"allowed","Vault":"secret"}`))
		c3.Request.Header.Set("Content-Type", "application/json")
		got := RequestParam(c3, "vault")
		assert.NotEmpty(t, got)
		assert.NotEqual(t, "allowed", got)
		assert.Equal(t, paramConflictSentinel, got)
	})

	t.Run("Oversized JSON body restores full stream without truncation", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		largePayload := `{"vault":"big","content":"` + strings.Repeat("a", maxRequestParamBodyBytes+128) + `"}`
		c.Request = httptest.NewRequest("POST", "/api/test", bytes.NewBufferString(largePayload))
		c.Request.Header.Set("Content-Type", "application/json")

		assert.Equal(t, paramConflictSentinel, RequestParam(c, "vault"))
		restored, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.Equal(t, len(largePayload), len(restored))
	})
}

func TestRequestParamConflictingSources(t *testing.T) {
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	require.NoError(t, writer.WriteField("vault", "other"))
	require.NoError(t, writer.Close())
	for _, tc := range []struct {
		name, method, query, contentType, body, want string
	}{
		{"query and JSON", "POST", "vault=ok", "application/json", `{"Vault":"other"}`, paramConflictSentinel},
		{"query and form", "PUT", "vault=ok", "application/x-www-form-urlencoded", "vault=other", paramConflictSentinel},
		{"query and multipart", "POST", "vault=ok", writer.FormDataContentType(), form.String(), paramConflictSentinel},
		{"repeated query", "GET", "vault=ok&vault=other", "", "", paramConflictSentinel},
		{"repeated form", "PATCH", "", "application/x-www-form-urlencoded", "vault=ok&vault=other", paramConflictSentinel},
		{"repeated JSON", "POST", "", "application/json", `{"vault":"other","vault":"ok"}`, paramConflictSentinel},
		{"matching sources", "POST", "vault=ok", "application/json", `{"vault":"ok"}`, "ok"},
		{"empty query", "DELETE", "vault=", "application/json", `{"vault":"other"}`, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(tc.method, "/?"+tc.query, strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", tc.contentType)
			require.Equal(t, tc.want, RequestParam(c, "vault"))
			if tc.contentType == "application/json" {
				body, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				require.Equal(t, tc.body, string(body))
			} else if tc.body != "" {
				require.NotEmpty(t, c.PostForm("vault"))
			}
		})
	}
}

type sampleBindParams struct {
	Vault   string `json:"vault" form:"vault" binding:"required"`
	Content string `json:"content" form:"content"`
}

type chunkedReader struct {
	r io.Reader
}

func (c *chunkedReader) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *chunkedReader) Close() error               { return nil }

func TestBindAndValid_RejectsUnsupportedContentTypeBody(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("text/plain with JSON body is rejected (PR #496)", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/note", strings.NewReader(`{"vault":"v1","content":"hello"}`))
		c.Request.Header.Set("Content-Type", "text/plain")

		var params sampleBindParams
		valid, errs := BindAndValid(c, &params)
		assert.False(t, valid)
		require.NotEmpty(t, errs)
		assert.Equal(t, "Content-Type", errs[0].Key)
	})

	t.Run("missing Content-Type with non-empty chunked body is rejected", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		req := httptest.NewRequest("POST", "/api/note", nil)
		req.Body = &chunkedReader{r: strings.NewReader(`{"vault":"v1","content":"hello"}`)}
		req.ContentLength = -1
		c.Request = req

		var params sampleBindParams
		valid, errs := BindAndValid(c, &params)
		assert.False(t, valid)
		require.NotEmpty(t, errs)
		assert.Equal(t, "Content-Type", errs[0].Key)
	})

	t.Run("GET with query params and empty body succeeds", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/note?vault=v1", nil)

		var params sampleBindParams
		valid, errs := BindAndValid(c, &params)
		assert.True(t, valid)
		assert.Empty(t, errs)
		assert.Equal(t, "v1", params.Vault)
	})

	t.Run("malformed JSON returns explicit error", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/note", strings.NewReader(`{"vault":`))
		c.Request.Header.Set("Content-Type", "application/json")

		var params sampleBindParams
		valid, errs := BindAndValid(c, &params)
		assert.False(t, valid)
		require.NotEmpty(t, errs)
		assert.NotEmpty(t, errs.ErrorsToString())
	})

	t.Run("missing translator in context does not panic", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/api/note", strings.NewReader(`{"content":"missing-vault"}`))
		c.Request.Header.Set("Content-Type", "application/json")

		var params sampleBindParams
		assert.NotPanics(t, func() {
			valid, errs := BindAndValid(c, &params)
			assert.False(t, valid)
			require.NotEmpty(t, errs)
			assert.Equal(t, "Vault", errs[0].Key)
		})
	})
}

func TestGetAccessHost(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("ignores untrusted X-Forwarded-Proto header", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/test", nil)
		c.Request.Host = "example.com"
		c.Request.Header.Set("X-Forwarded-Proto", "https")

		assert.Equal(t, "http://example.com", GetAccessHost(c))
	})

	t.Run("trusts URL.Scheme set by Proxy middleware", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "https://example.com/api/test", nil)
		c.Request.Host = "example.com"
		c.Request.URL.Scheme = "https"

		assert.Equal(t, "https://example.com", GetAccessHost(c))
	})

	t.Run("uses https when TLS connection state is present", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/api/test", nil)
		c.Request.Host = "secure.example.com"
		c.Request.TLS = &tls.ConnectionState{}

		assert.Equal(t, "https://secure.example.com", GetAccessHost(c))
	})
}
