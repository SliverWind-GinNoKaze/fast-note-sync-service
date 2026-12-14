package webdav

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient(t *testing.T) {
	config := &Config{
		Endpoint:   "http://localhost:8080/webdav",
		User:       "user",
		Password:   "password",
		CustomPath: "/my-notes",
	}

	client, err := NewClient(config)
	require.NoError(t, err)
	require.NotNil(t, client)
	assert.NotNil(t, client.Client)

	// Reuses underlying davClient for identical endpoint+user+password
	client2, err := NewClient(config)
	require.NoError(t, err)
	assert.Equal(t, client, client2)
	assert.Same(t, client.Client, client2.Client)

	// Changing CustomPath takes effect immediately while reusing underlying davClient
	updatedPath := *config
	updatedPath.CustomPath = "/other-notes"
	client3, err := NewClient(&updatedPath)
	require.NoError(t, err)
	assert.Same(t, client.Client, client3.Client)
	assert.Equal(t, "/my-notes", client.Config.CustomPath)
	assert.Equal(t, "/other-notes", client3.Config.CustomPath)

	// Changing Password must NOT reuse the stale client
	updatedPass := *config
	updatedPass.Password = "new-password"
	client4, err := NewClient(&updatedPass)
	require.NoError(t, err)
	assert.NotSame(t, client.Client, client4.Client)
	assert.Equal(t, "new-password", client4.Config.Password)
}

func TestNewClient_ConcurrentRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg := &Config{
				Endpoint:   srv.URL,
				User:       "user",
				Password:   fmt.Sprintf("pass-%d", i%3),
				CustomPath: fmt.Sprintf("/vault-%d", i),
			}
			c, err := NewClient(cfg)
			assert.NoError(t, err)
			if c != nil {
				assert.Equal(t, cfg.Password, c.Config.Password)
				assert.Equal(t, cfg.CustomPath, c.Config.CustomPath)
			}
		}()
	}
	wg.Wait()
}

func TestWebDAV_SendFileStreamingAndRetry(t *testing.T) {
	var (
		mu             sync.Mutex
		putAttempts    int
		mkcolCalled    bool
		proppatchSeen  bool
		receivedBodies []string
		authPasswords  []string
		failFirstPut   atomic.Bool
	)
	failFirstPut.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "alice" {
			w.Header().Set("WWW-Authenticate", `Basic realm="webdav"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusOK)
		case "MKCOL":
			mu.Lock()
			mkcolCalled = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			putAttempts++
			authPasswords = append(authPasswords, pass)
			mu.Unlock()
			if strings.Contains(r.URL.Path, "/missing-dir/") && failFirstPut.Swap(false) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			mu.Lock()
			receivedBodies = append(receivedBodies, string(body))
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case "PROPPATCH":
			_, _ = io.Copy(io.Discard, r.Body)
			mu.Lock()
			proppatchSeen = true
			mu.Unlock()
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<d:multistatus xmlns:d="DAV:"/>`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client, err := NewClient(&Config{
		Endpoint:   srv.URL,
		User:       "alice",
		Password:   "pass-v1",
		CustomPath: "/notes",
	})
	require.NoError(t, err)

	// 1. Seekable stream with missing parent dir -> rewinds, runs MKCOL, retries PUT, sets modTime
	payload := "streamed-file-content-with-seek-retry"
	key, err := client.SendFile("missing-dir/test.md", strings.NewReader(payload), "text/markdown", time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC))
	require.NoError(t, err)
	assert.Equal(t, "/notes/missing-dir/test.md", key)

	mu.Lock()
	assert.True(t, mkcolCalled, "expected MKCOL to be called on missing dir retry")
	assert.True(t, proppatchSeen, "expected PROPPATCH to be called when modTime is non-zero")
	assert.Equal(t, 2, putAttempts, "expected initial PUT + 1 retry PUT after MKCOL")
	assert.Equal(t, []string{payload}, receivedBodies)
	mu.Unlock()

	// 2. Non-seekable stream (io.NopCloser hides io.Seeker) succeeds on existing dir without ReadAll
	nonSeekable := io.NopCloser(bytes.NewBufferString("non-seekable-stream"))
	key2, err := client.SendFile("direct.md", nonSeekable, "text/plain", time.Time{})
	require.NoError(t, err)
	assert.Equal(t, "/notes/direct.md", key2)

	// 3. Password change immediately uses new credentials
	clientNewPass, err := NewClient(&Config{
		Endpoint:   srv.URL,
		User:       "alice",
		Password:   "pass-v2",
		CustomPath: "/notes",
	})
	require.NoError(t, err)
	_, err = clientNewPass.SendFile("after-pass-change.md", strings.NewReader("ok"), "text/plain", time.Time{})
	require.NoError(t, err)

	mu.Lock()
	assert.Equal(t, "pass-v2", authPasswords[len(authPasswords)-1])
	mu.Unlock()
}
