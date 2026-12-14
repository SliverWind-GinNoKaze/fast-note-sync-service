package cloudflare_r2

import (
	"context"
	"fmt"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/pkg/errors"
)

func validateAccountID(accountID string) error {
	if accountID == "" {
		return fmt.Errorf("Invalid R2 AccountID: AccountID is empty. The AccountID should be your Cloudflare Account ID (a hex string like abc123def456), not a custom domain. You can find your Account ID in the Cloudflare R2 dashboard settings.")
	}
	for _, c := range accountID {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return fmt.Errorf("Invalid R2 AccountID format '%s'. The AccountID should be your Cloudflare Account ID (a hex string like abc123def456), not a custom domain. You can find your Account ID in the Cloudflare R2 dashboard settings.", accountID)
		}
	}
	return nil
}

type clientCacheKey struct {
	AccountID       string
	AccessKeyID     string
	AccessKeySecret string
}

type cachedClient struct {
	s3Client        *s3.Client
	transferManager *transfermanager.Client
}

type Config struct {
	AccountID       string `yaml:"account-id"`
	BucketName      string `yaml:"bucket-name"`
	AccessKeyID     string `yaml:"access-key-id"`
	AccessKeySecret string `yaml:"access-key-secret"`
	CustomPath      string `yaml:"custom-path"`
}

type R2 struct {
	S3Client        *s3.Client
	TransferManager *transfermanager.Client
	Config          *Config
}

var (
	clientsMu sync.RWMutex
	clients   = make(map[clientCacheKey]*cachedClient)
)

func NewClient(conf *Config) (*R2, error) {
	if conf == nil {
		return nil, errors.New("cloudflare_r2: config is nil")
	}

	cfgCopy := *conf
	if err := validateAccountID(cfgCopy.AccountID); err != nil {
		return nil, err
	}

	key := clientCacheKey{
		AccountID:       cfgCopy.AccountID,
		AccessKeyID:     cfgCopy.AccessKeyID,
		AccessKeySecret: cfgCopy.AccessKeySecret,
	}

	clientsMu.RLock()
	cached := clients[key]
	clientsMu.RUnlock()

	if cached == nil {
		cfg, err := config.LoadDefaultConfig(context.TODO(),
			config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfgCopy.AccessKeyID, cfgCopy.AccessKeySecret, "")),
			config.WithRegion("auto"),
		)
		if err != nil {
			return nil, errors.Wrap(err, "cloudflare_r2")
		}

		client := s3.NewFromConfig(cfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(fmt.Sprintf("https://%s.r2.cloudflarestorage.com", cfgCopy.AccountID))
		})
		candidate := &cachedClient{
			s3Client:        client,
			transferManager: transfermanager.New(client),
		}

		clientsMu.Lock()
		if existing := clients[key]; existing != nil {
			cached = existing
		} else {
			clients[key] = candidate
			cached = candidate
		}
		clientsMu.Unlock()
	}

	return &R2{
		S3Client:        cached.s3Client,
		TransferManager: cached.transferManager,
		Config:          &cfgCopy,
	}, nil
}
