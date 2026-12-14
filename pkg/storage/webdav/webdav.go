package webdav

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/studio-b12/gowebdav"
)

type clientCacheKey struct {
	Endpoint string
	User     string
	Password string
}

type cachedClient struct {
	davClient  *gowebdav.Client
	httpClient *http.Client
}

// Config 结构体用于存储 WebDAV 连接信息。
type Config struct {
	Endpoint   string `yaml:"endpoint"`
	User       string `yaml:"user"`
	Password   string `yaml:"password"`
	CustomPath string `yaml:"custom-path"`
}

// WebDAV 结构体表示 WebDAV 客户端。
type WebDAV struct {
	Client     *gowebdav.Client
	Config     *Config
	httpClient *http.Client
}

var (
	clientsMu sync.RWMutex
	clients   = make(map[clientCacheKey]*cachedClient)
)

// NewClient 创建一个新的 WebDAV 客户端实例。
func NewClient(conf *Config) (*WebDAV, error) {
	if conf == nil {
		return nil, errors.New("webdav: config is nil")
	}

	cfgCopy := *conf
	key := clientCacheKey{
		Endpoint: cfgCopy.Endpoint,
		User:     cfgCopy.User,
		Password: cfgCopy.Password,
	}

	clientsMu.RLock()
	cached := clients[key]
	clientsMu.RUnlock()

	if cached == nil {
		c := gowebdav.NewClient(cfgCopy.Endpoint, cfgCopy.User, cfgCopy.Password)
		_ = c.Connect()

		candidate := &cachedClient{
			davClient:  c,
			httpClient: &http.Client{Timeout: 30 * time.Second},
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

	return &WebDAV{
		Client:     cached.davClient,
		Config:     &cfgCopy,
		httpClient: cached.httpClient,
	}, nil
}
