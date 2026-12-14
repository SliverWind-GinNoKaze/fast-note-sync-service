package aliyun_oss

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient(t *testing.T) {
	config := &Config{
		Endpoint:        "oss-cn-hangzhou.aliyuncs.com",
		Region:          "cn-hangzhou",
		BucketName:      "test-bucket",
		AccessKeyID:     "test-key",
		AccessKeySecret: "test-secret",
	}

	client, err := NewClient(config)
	require.NoError(t, err)
	require.NotNil(t, client)
	assert.NotNil(t, client.Client)

	// Test auto-extraction
	config2 := &Config{
		Endpoint:        "oss-cn-shanghai-internal.aliyuncs.com",
		BucketName:      "test-bucket",
		AccessKeyID:     "test-key-2",
		AccessKeySecret: "test-secret-2",
	}
	client2, err := NewClient(config2)
	require.NoError(t, err)
	assert.NotNil(t, client2)

	// Underlying SDK client is reused for same credentials/endpoint/region
	client3, err := NewClient(config)
	require.NoError(t, err)
	assert.Equal(t, client, client3)
	assert.Same(t, client.Client, client3.Client)

	// Changing BucketName or CustomPath takes effect immediately
	updated := *config
	updated.BucketName = "new-oss-bucket"
	updated.CustomPath = "backup/notes"
	client4, err := NewClient(&updated)
	require.NoError(t, err)
	assert.Same(t, client.Client, client4.Client)
	assert.Equal(t, "test-bucket", client.Config.BucketName)
	assert.Equal(t, "new-oss-bucket", client4.Config.BucketName)
	assert.Equal(t, "backup/notes", client4.Config.CustomPath)
}

func TestNewClient_ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg := &Config{
				Endpoint:        "oss-cn-hangzhou.aliyuncs.com",
				Region:          "cn-hangzhou",
				BucketName:      fmt.Sprintf("oss-bucket-%d", i),
				CustomPath:      fmt.Sprintf("path-%d", i),
				AccessKeyID:     fmt.Sprintf("oss-race-key-%d", i%4),
				AccessKeySecret: "oss-race-secret",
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
