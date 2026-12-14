package cloudflare_r2

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient(t *testing.T) {
	config := &Config{
		AccountID:       "abc123def456",
		BucketName:      "test-bucket",
		AccessKeyID:     "r2-test-key",
		AccessKeySecret: "r2-test-secret",
	}

	client, err := NewClient(config)
	require.NoError(t, err)
	require.NotNil(t, client)
	assert.NotNil(t, client.S3Client)

	// Check cache reuse
	client2, err := NewClient(config)
	require.NoError(t, err)
	assert.Equal(t, client, client2)
	assert.Same(t, client.S3Client, client2.S3Client)

	// Updating BucketName and CustomPath takes effect immediately
	updated := *config
	updated.BucketName = "r2-bucket-2"
	updated.CustomPath = "notes/v2"
	client3, err := NewClient(&updated)
	require.NoError(t, err)
	assert.Same(t, client.S3Client, client3.S3Client)
	assert.Equal(t, "test-bucket", client.Config.BucketName)
	assert.Equal(t, "r2-bucket-2", client3.Config.BucketName)
	assert.Equal(t, "notes/v2", client3.Config.CustomPath)
}

func TestNewClient_ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg := &Config{
				AccountID:       "abc123def456",
				BucketName:      fmt.Sprintf("r2-bucket-%d", i),
				CustomPath:      fmt.Sprintf("path-%d", i),
				AccessKeyID:     fmt.Sprintf("r2-race-key-%d", i%4),
				AccessKeySecret: "r2-race-secret",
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
