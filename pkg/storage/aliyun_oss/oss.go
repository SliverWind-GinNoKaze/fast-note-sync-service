package aliyun_oss

import (
	"errors"
	"regexp"
	"strings"
	"sync"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
)

type clientCacheKey struct {
	Endpoint        string
	Region          string
	AccessKeyID     string
	AccessKeySecret string
}

type Config struct {
	Endpoint        string `yaml:"endpoint"`
	Region          string `yaml:"region"`
	BucketName      string `yaml:"bucket-name"`
	AccessKeyID     string `yaml:"access-key-id"`
	AccessKeySecret string `yaml:"access-key-secret"`
	CustomPath      string `yaml:"custom-path"`
}

type OSS struct {
	Client *oss.Client
	Config *Config
}

var (
	clientsMu sync.RWMutex
	clients   = make(map[clientCacheKey]*oss.Client)
)

func NewClient(conf *Config) (*OSS, error) {
	if conf == nil {
		return nil, errors.New("aliyun_oss: config is nil")
	}

	cfgCopy := *conf
	region := cfgCopy.Region
	if region == "" && cfgCopy.Endpoint != "" {
		region = extractRegionFromEndpoint(cfgCopy.Endpoint)
	}

	key := clientCacheKey{
		Endpoint:        cfgCopy.Endpoint,
		Region:          region,
		AccessKeyID:     cfgCopy.AccessKeyID,
		AccessKeySecret: cfgCopy.AccessKeySecret,
	}

	clientsMu.RLock()
	ossClient := clients[key]
	clientsMu.RUnlock()

	if ossClient == nil {
		cfg := oss.LoadDefaultConfig().
			WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfgCopy.AccessKeyID, cfgCopy.AccessKeySecret)).
			WithRegion(region)

		if cfgCopy.Endpoint != "" {
			cfg.WithEndpoint(cfgCopy.Endpoint)
		}

		candidate := oss.NewClient(cfg)

		clientsMu.Lock()
		if existing := clients[key]; existing != nil {
			ossClient = existing
		} else {
			clients[key] = candidate
			ossClient = candidate
		}
		clientsMu.Unlock()
	}

	return &OSS{
		Client: ossClient,
		Config: &cfgCopy,
	}, nil
}

var ossEndpointRegionRe = regexp.MustCompile(`oss-([a-z0-9-]+)(?:-internal)?\.aliyuncs\.com`)

func extractRegionFromEndpoint(endpoint string) string {
	// Pattern to match region in standard OSS endpoints
	// oss-cn-hangzhou.aliyuncs.com -> cn-hangzhou
	// oss-cn-hangzhou-internal.aliyuncs.com -> cn-hangzhou
	matches := ossEndpointRegionRe.FindStringSubmatch(endpoint)
	if len(matches) > 1 {
		return matches[1]
	}

	// Try to handle format like cn-hangzhou.oss.aliyuncs.com
	if strings.Contains(endpoint, ".oss.aliyuncs.com") {
		parts := strings.Split(endpoint, ".")
		if len(parts) > 0 {
			return parts[0]
		}
	}

	return ""
}
