package minio

import (
	"context"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/pkg/errors"
)

type clientCacheKey struct {
	Endpoint        string
	Region          string
	AccessKeyID     string
	AccessKeySecret string
}

type cachedClient struct {
	s3Client        *s3.Client
	transferManager *transfermanager.Client
}

type Config struct {
	BucketName      string `yaml:"bucket-name"`
	Endpoint        string `yaml:"endpoint"`
	Region          string `yaml:"region"`
	AccessKeyID     string `yaml:"access-key-id"`
	AccessKeySecret string `yaml:"access-key-secret"`
	CustomPath      string `yaml:"custom-path"`
}

type MinIO struct {
	S3Client        *s3.Client
	TransferManager *transfermanager.Client
	Config          *Config
}

var (
	clientsMu sync.RWMutex
	clients   = make(map[clientCacheKey]*cachedClient)
)

func NewClient(conf *Config) (*MinIO, error) {
	if conf == nil {
		return nil, errors.New("minio: config is nil")
	}

	cfgCopy := *conf
	key := clientCacheKey{
		Endpoint:        cfgCopy.Endpoint,
		Region:          cfgCopy.Region,
		AccessKeyID:     cfgCopy.AccessKeyID,
		AccessKeySecret: cfgCopy.AccessKeySecret,
	}

	clientsMu.RLock()
	cached := clients[key]
	clientsMu.RUnlock()

	if cached == nil {
		cfg, err := config.LoadDefaultConfig(context.TODO(),
			config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfgCopy.AccessKeyID, cfgCopy.AccessKeySecret, "")),
			config.WithRegion(cfgCopy.Region),
		)
		if err != nil {
			return nil, errors.Wrap(err, "minio")
		}

		client := s3.NewFromConfig(cfg, func(o *s3.Options) {
			o.UsePathStyle = true
			o.BaseEndpoint = aws.String(cfgCopy.Endpoint)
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

	return &MinIO{
		S3Client:        cached.s3Client,
		TransferManager: cached.transferManager,
		Config:          &cfgCopy,
	}, nil
}
