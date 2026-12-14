package shortlink

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSinkCoolClient_Create(t *testing.T) {
	// Create a mock HTTP server
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/link/create", r.URL.Path)
		assert.Equal(t, "Bearer test-api-key", r.Header.Get("Authorization"))

		// Check decoding request
		var reqBody CreateRequest
		err := json.NewDecoder(r.Body).Decode(&reqBody)
		assert.NoError(t, err)
		assert.Equal(t, "https://example.com/long-url", reqBody.URL)
		assert.Equal(t, "my-pass", reqBody.Password)
		assert.Equal(t, "Test Title", reqBody.Title)

		// Mock response
		w.WriteHeader(http.StatusOK)
		res := CreateResponse{
			Slug:      "test-slug",
			URL:       reqBody.URL,
			ShortLink: "https://sink.cool/test-slug",
		}
		json.NewEncoder(w).Encode(res)
	}))
	defer mockServer.Close()

	// Use mock server URL
	client := NewSinkCoolClient(mockServer.URL, "test-api-key")

	// Test creating link
	expiresAt := time.Now().Add(24 * time.Hour)
	shortLink, err := client.Create("https://example.com/long-url", expiresAt, "my-pass", true, "Test Title")

	assert.NoError(t, err)
	assert.Equal(t, "https://sink.cool/test-slug", shortLink)
}

func TestSinkCoolClient_ErrorHandling(t *testing.T) {
	// Create a mock HTTP server that returns an error
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error": "invalid url"}`))
	}))
	defer mockServer.Close()

	client := NewSinkCoolClient(mockServer.URL, "test-api-key")
	shortLink, err := client.Create("invalid", time.Time{}, "", false, "")

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "sink.cool api error: status=400")
	assert.Empty(t, shortLink)
}

func TestSinkCoolClient_TrailingSlashAndEmptyShortLink(t *testing.T) {
	t.Run("trims trailing slashes from BaseURL", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/link/create", r.URL.Path)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(CreateResponse{
				Slug:      "ok",
				URL:       "https://example.com",
				ShortLink: "https://sink.cool/ok",
			})
		}))
		defer mockServer.Close()

		client := NewSinkCoolClient(mockServer.URL+"///", "k")
		assert.Equal(t, mockServer.URL, client.BaseURL)
		got, err := client.Create("https://example.com", time.Time{}, "", false, "")
		assert.NoError(t, err)
		assert.Equal(t, "https://sink.cool/ok", got)

		// Also handles direct struct construction with trailing slash
		direct := &SinkCoolClient{BaseURL: mockServer.URL + "/", APIKey: "k"}
		got2, err := direct.Create("https://example.com", time.Time{}, "", false, "")
		assert.NoError(t, err)
		assert.Equal(t, "https://sink.cool/ok", got2)
	})

	t.Run("returns error when shortLink is empty", func(t *testing.T) {
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(CreateResponse{
				Slug:      "empty",
				URL:       "https://example.com",
				ShortLink: "",
			})
		}))
		defer mockServer.Close()

		client := NewSinkCoolClient(mockServer.URL, "k")
		got, err := client.Create("https://example.com", time.Time{}, "", false, "")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "empty shortLink")
		assert.Empty(t, got)
	})
}
