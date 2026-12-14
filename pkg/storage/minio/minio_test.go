package minio

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient(t *testing.T) {
	config := &Config{
		Endpoint:        "http://localhost:9000",
		Region:          "us-east-1",
		BucketName:      "test-bucket",
		AccessKeyID:     "minio-test-key",
		AccessKeySecret: "minio-test-secret",
	}

	client, err := NewClient(config)
	require.NoError(t, err)
	require.NotNil(t, client)

	// Underlying SDK client is reused for identical credentials/endpoint
	client2, err := NewClient(config)
	require.NoError(t, err)
	assert.Equal(t, client, client2)
	assert.Same(t, client.S3Client, client2.S3Client)
	assert.Same(t, client.TransferManager, client2.TransferManager)

	// Changing BucketName or CustomPath must take effect immediately while still reusing S3Client
	updatedCfg := *config
	updatedCfg.BucketName = "new-bucket"
	updatedCfg.CustomPath = "vault-2"
	client3, err := NewClient(&updatedCfg)
	require.NoError(t, err)
	assert.Same(t, client.S3Client, client3.S3Client)
	assert.Equal(t, "test-bucket", client.Config.BucketName)
	assert.Equal(t, "new-bucket", client3.Config.BucketName)
	assert.Equal(t, "vault-2", client3.Config.CustomPath)
}

func TestNewClient_DeleteUsesUpdatedBucketAndPath(t *testing.T) {
	var requestedPaths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestedPaths = append(requestedPaths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	baseCfg := Config{
		Endpoint:        srv.URL,
		Region:          "us-east-1",
		BucketName:      "bucket-old",
		CustomPath:      "old-prefix",
		AccessKeyID:     "del-key",
		AccessKeySecret: "del-secret",
	}
	c1, err := NewClient(&baseCfg)
	require.NoError(t, err)
	require.NoError(t, c1.Delete("note.md"))

	newCfg := baseCfg
	newCfg.BucketName = "bucket-new"
	newCfg.CustomPath = "new-prefix"
	c2, err := NewClient(&newCfg)
	require.NoError(t, err)
	require.NoError(t, c2.Delete("note.md"))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, requestedPaths, 2)
	assert.Equal(t, "DELETE /bucket-old/old-prefix/note.md", requestedPaths[0])
	assert.Equal(t, "DELETE /bucket-new/new-prefix/note.md", requestedPaths[1])
}

func TestNewClient_ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg := &Config{
				Endpoint:        "http://localhost:9000",
				Region:          "us-east-1",
				BucketName:      fmt.Sprintf("bucket-%d", i),
				CustomPath:      fmt.Sprintf("path-%d", i),
				AccessKeyID:     fmt.Sprintf("race-key-%d", i%4),
				AccessKeySecret: "race-secret",
			}
			c, err := NewClient(cfg)
			assert.NoError(t, err)
			if c != nil {
				assert.Equal(t, cfg.BucketName, c.Config.BucketName)
				assert.Equal(t, cfg.CustomPath, c.Config.CustomPath)
			}
		}()
	}
	wg.Wait()
}
