package mcp_router

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/middleware"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/mark3labs/mcp-go/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleSSE_HEAD(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Create a dummy app container or use a real one if possible
	// Here we just need a handler, but NewMCPHandler requires app and websocket server.
	// For simplicity, we can mock the behavior or just test if the handler sets the header.

	r := gin.New()

	// We'll manually create a handler state that doesn't crash
	h := &MCPHandler{}

	r.Match([]string{http.MethodGet, http.MethodHead}, "/sse", h.HandleSSE)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodHead, "/sse", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, "text/event-stream", w.Header().Get("Content-Type"))
	assert.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
	assert.Equal(t, "keep-alive", w.Header().Get("Connection"))
}

func TestMCPLocalhostProtectionOptions(t *testing.T) {
	tests := []struct {
		name       string
		disable    bool
		wantStatus int
	}{
		{name: "enabled by default", disable: false, wantStatus: http.StatusForbidden},
		{name: "disabled for trusted loopback proxy", disable: true, wantStatus: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mcpServer := server.NewMCPServer("localhost-protection-test", "1.0.0")
			sseOption, streamableOption := mcpLocalhostProtectionOptions(tt.disable)

			sseServer := server.NewSSEServer(mcpServer, sseOption)
			sseRecorder := httptest.NewRecorder()
			sseRequest := httptest.NewRequest(http.MethodPost, "http://vault.example.com/api/mcp/message", strings.NewReader("{}"))
			sseRequest = sseRequest.WithContext(context.WithValue(
				sseRequest.Context(),
				http.LocalAddrContextKey,
				&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9000},
			))
			sseServer.MessageHandler().ServeHTTP(sseRecorder, sseRequest)

			streamableServer := server.NewStreamableHTTPServer(mcpServer, streamableOption)
			streamableRecorder := httptest.NewRecorder()
			streamableRequest := httptest.NewRequest(http.MethodPost, "http://vault.example.com/api/mcp", strings.NewReader("{}"))
			streamableRequest = streamableRequest.WithContext(context.WithValue(
				streamableRequest.Context(),
				http.LocalAddrContextKey,
				&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9000},
			))
			streamableServer.ServeHTTP(streamableRecorder, streamableRequest)

			if tt.wantStatus != 0 {
				assert.Equal(t, tt.wantStatus, sseRecorder.Code)
				assert.Equal(t, tt.wantStatus, streamableRecorder.Code)
				return
			}
			assert.NotEqual(t, http.StatusForbidden, sseRecorder.Code)
			assert.NotEqual(t, http.StatusForbidden, streamableRecorder.Code)
		})
	}
}

func TestHandleStreamableHTTP_SessionRecovery404ProducesSingleCleanJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mcpServer := server.NewMCPServer("session-recovery-test", "1.0.0")
	streamableSrv := server.NewStreamableHTTPServer(mcpServer)
	h := &MCPHandler{
		mcpServer:        mcpServer,
		streamableServer: streamableSrv,
	}

	router := gin.New()
	router.Any("/api/mcp", func(c *gin.Context) {
		c.Set("user_token", &pkgapp.UserEntity{UID: 1})
		h.HandleStreamableHTTP(c)
	})

	// POST with a bogus Mcp-Session-Id causes mcp-go to return 404 "Invalid session ID".
	// sessionRecoveryWriter must buffer the 404 and output ONE valid JSON-RPC error object
	// (never double-concatenated bodies or status 404 with trailing JSON).
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderKeySessionID, "stale-session-id-123")
	w := httptest.NewRecorder()

	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var rpc map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rpc), "response must be a single valid JSON object, got: %s", w.Body.String())
	errObj, ok := rpc["error"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(-32001), errObj["code"])

	// Verify non-POST methods are never buffered or rewritten into JSON-RPC -32001
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/mcp", nil)
	reqDel.Header.Set(HeaderKeySessionID, "stale-session-id-123")
	wDel := httptest.NewRecorder()
	router.ServeHTTP(wDel, reqDel)
	assert.NotContains(t, wDel.Body.String(), "-32001")

	// Verify sessionRecoveryWriter passes through non-session 404 responses untouched
	rawRec := httptest.NewRecorder()
	sw := &sessionRecoveryWriter{ResponseWriter: rawRec, status: http.StatusOK, bufferOn404: true}
	sw.WriteHeader(http.StatusNotFound)
	_, err := sw.Write([]byte("resource not found"))
	require.NoError(t, err)
	assert.True(t, sw.buffering)
	assert.Empty(t, rawRec.Body.String(), "404 body must stay buffered until handler decides")
	assert.Equal(t, "resource not found", sw.buf.String())
}

func TestHandleStreamableHTTP_TrustedProxyBypassesLocalhostHost403(t *testing.T) {
	gin.SetMode(gin.TestMode)

	mcpServer := server.NewMCPServer("proxy-host-test", "1.0.0")
	// Keep localhost protection ENABLED (default)
	sseOpt, streamableOpt := mcpLocalhostProtectionOptions(false)
	sseSrv := server.NewSSEServer(mcpServer, sseOpt)
	streamableSrv := server.NewStreamableHTTPServer(mcpServer, streamableOpt)
	h := &MCPHandler{
		mcpServer:        mcpServer,
		sseServer:        sseSrv,
		streamableServer: streamableSrv,
	}

	t.Run("authenticated request from trusted proxy with external Host is allowed", func(t *testing.T) {
		router := gin.New()
		router.Any("/api/mcp", func(c *gin.Context) {
			c.Set("trusted_proxy_forwarded", true)
			c.Set("user_token", &pkgapp.UserEntity{UID: 1})
			h.HandleStreamableHTTP(c)
		})

		initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
		req := httptest.NewRequest(http.MethodPost, "http://notes.example.com/api/mcp", strings.NewReader(initBody))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9000}))
		w := httptest.NewRecorder()

		router.ServeHTTP(w, req)

		assert.NotEqual(t, http.StatusForbidden, w.Code)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	for _, tc := range []struct {
		name, remote, forwardedHost string
		status                      int
	}{
		{"direct loopback", "127.0.0.1:9001", "", http.StatusForbidden},
		{"direct loopback IPv6", "[::1]:9001", "", http.StatusForbidden},
		{"trusted reverse proxy", "127.0.0.1:9001", "notes.example.com", http.StatusOK},
		{"untrusted forwarding headers", "192.0.2.10:9001", "notes.example.com", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.Use(middleware.Proxy(nil))
			router.Any("/api/mcp", func(c *gin.Context) {
				c.Set("user_token", &pkgapp.UserEntity{UID: 1})
				h.HandleStreamableHTTP(c)
			})

			initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
			req := httptest.NewRequest(http.MethodPost, "http://evil.example.com/api/mcp", strings.NewReader(initBody))
			req.RemoteAddr = tc.remote
			if tc.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.forwardedHost)
				req.Header.Set("X-Forwarded-Proto", "https")
			}
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 9000}))
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			assert.Equal(t, tc.status, w.Code)
		})
	}
}
