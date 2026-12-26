package limiter

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMethodLimiter_Key(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name       string
		url        string
		remoteAddr string
		expected   string
	}{
		{"plain path", "/api/v1/users", "10.0.0.1:1234", "/api/v1/users\x0010.0.0.1"},
		{"with query", "/api/v1/users?name=test&age=20", "10.0.0.2:1234", "/api/v1/users\x0010.0.0.2"},
		{"root", "/", "127.0.0.1:8080", "/\x00127.0.0.1"},
		{"root with query", "/?q=1", "127.0.0.1:8080", "/\x00127.0.0.1"},
		{"percent-encoded path bypass blocked", "/api/user/%6cogin", "203.0.113.5:9999", "/api/user/login\x00203.0.113.5"},
	}

	l := NewMethodLimiter()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req, err := http.NewRequest("GET", tt.url, nil)
			require.NoError(t, err)
			req.RequestURI = tt.url
			req.RemoteAddr = tt.remoteAddr
			c.Request = req

			key := l.Key(c)
			assert.Equal(t, tt.expected, key)
		})
	}
}

func TestMethodLimiter_Buckets(t *testing.T) {
	l := NewMethodLimiter()

	// Initially empty
	bucket, ok := l.GetBucket("/api/test")
	assert.False(t, ok)
	assert.Nil(t, bucket)

	// Add bucket rule
	rule := BucketRule{
		Key:          "/api/test",
		FillInterval: 1 * time.Second,
		Capacity:     10,
		Quantum:      1,
	}

	l.AddBuckets(rule)

	// Exact key match
	bucket, ok = l.GetBucket("/api/test")
	assert.True(t, ok)
	assert.NotNil(t, bucket)
	assert.Equal(t, int64(10), bucket.Capacity())

	// Composite path\x00ip key match
	ipBucket, ok := l.GetBucket("/api/test\x00192.168.1.10")
	assert.True(t, ok)
	assert.NotNil(t, ipBucket)
	assert.Equal(t, int64(10), ipBucket.Capacity())

	// Add another rule including Gin route param containing ":" and IPv6 client IP
	rule2 := BucketRule{
		Key:          "/api/user/auth/oidc/start/:providerID",
		FillInterval: 1 * time.Second,
		Capacity:     5,
		Quantum:      1,
	}
	l.AddBuckets(rule2)

	bucket2, ok := l.GetBucket("/api/user/auth/oidc/start/:providerID\x002001:db8::1")
	assert.True(t, ok)
	assert.Equal(t, int64(5), bucket2.Capacity())
}

func TestMethodLimiter_EncodedPathBypassAndIPIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	l := NewMethodLimiter().AddBuckets(BucketRule{
		Key:          "/api/user/login",
		FillInterval: time.Minute,
		Capacity:     2,
		Quantum:      1,
	})

	r := gin.New()
	r.Use(func(c *gin.Context) {
		key := l.Key(c)
		if b, ok := l.GetBucket(key); ok {
			if b.TakeAvailable(1) == 0 {
				c.AbortWithStatus(http.StatusTooManyRequests)
				return
			}
		}
		c.Next()
	})
	r.POST("/api/user/login", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	doReq := func(target, remoteAddr string) int {
		req := httptest.NewRequest(http.MethodPost, target, nil)
		req.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	// IP 1 consumes 2 tokens (one normal, one URL-encoded %6c)
	assert.Equal(t, http.StatusOK, doReq("/api/user/login", "198.51.100.1:1001"))
	assert.Equal(t, http.StatusOK, doReq("/api/user/%6cogin", "198.51.100.1:1002"))
	// 3rd request from IP 1 (encoded or plain) MUST be rate-limited
	assert.Equal(t, http.StatusTooManyRequests, doReq("/api/user/%6cogin", "198.51.100.1:1003"))
	assert.Equal(t, http.StatusTooManyRequests, doReq("/api/user/login", "198.51.100.1:1004"))

	// IP 2 must be completely unaffected by IP 1 exhausting its quota
	assert.Equal(t, http.StatusOK, doReq("/api/user/login", "198.51.100.2:2001"))
	assert.Equal(t, http.StatusOK, doReq("/api/user/login", "198.51.100.2:2002"))
	assert.Equal(t, http.StatusTooManyRequests, doReq("/api/user/login", "198.51.100.2:2003"))
}

func TestMethodLimiter_CapacityEvictionAndIdleExpiry(t *testing.T) {
	ml := NewMethodLimiter().(MethodLimiter)
	ml.state.maxBuckets = 3
	ml.state.idleTTL = 1 * time.Minute

	now := time.Now()
	ml.state.now = func() time.Time { return now }

	ml.AddBuckets(BucketRule{
		Key:          "/api/user/login",
		FillInterval: time.Minute,
		Capacity:     5,
		Quantum:      1,
	})

	_, ok := ml.GetBucket("/api/user/login\x001.1.1.1")
	require.True(t, ok)
	now = now.Add(10 * time.Second)
	_, ok = ml.GetBucket("/api/user/login\x001.1.1.2")
	require.True(t, ok)
	now = now.Add(10 * time.Second)
	_, ok = ml.GetBucket("/api/user/login\x001.1.1.3")
	require.True(t, ok)

	// Re-access 1.1.1.1 to promote it in O(1) LRU -> 1.1.1.2 becomes least-recently-used!
	now = now.Add(5 * time.Second)
	_, ok = ml.GetBucket("/api/user/login\x001.1.1.1")
	require.True(t, ok)

	// 4th entry triggers LRU eviction (1.1.1.2, NOT 1.1.1.1) so map stays bounded at maxBuckets=3
	now = now.Add(10 * time.Second)
	_, ok = ml.GetBucket("/api/user/login\x001.1.1.4")
	require.True(t, ok)

	ml.state.mu.Lock()
	assert.Len(t, ml.state.entries, 3)
	assert.Equal(t, 3, ml.state.order.Len())
	_, hasPromoted := ml.state.entries["/api/user/login\x001.1.1.1"]
	assert.True(t, hasPromoted, "recently accessed entry must be promoted and kept by LRU")
	_, hasLRU := ml.state.entries["/api/user/login\x001.1.1.2"]
	assert.False(t, hasLRU, "least recently used entry must be evicted")
	ml.state.mu.Unlock()

	// Advance past idleTTL and insert a new entry -> all stale entries cleaned up from LRU tail
	now = now.Add(2 * time.Minute)
	_, ok = ml.GetBucket("/api/user/login\x001.1.1.5")
	require.True(t, ok)

	ml.state.mu.Lock()
	assert.Len(t, ml.state.entries, 1)
	assert.Equal(t, 1, ml.state.order.Len())
	_, hasNewest := ml.state.entries["/api/user/login\x001.1.1.5"]
	assert.True(t, hasNewest)
	ml.state.mu.Unlock()
}

func TestMethodLimiter_ConcurrentAccess(t *testing.T) {
	l := NewMethodLimiter().AddBuckets(BucketRule{
		Key:          "/api/user/login",
		FillInterval: time.Second,
		Capacity:     100,
		Quantum:      10,
	})

	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := fmt.Sprintf("/api/user/login\x0010.0.%d.%d", id, i%20)
				b, ok := l.GetBucket(key)
				if ok && b != nil {
					_ = b.TakeAvailable(1)
				}
			}
		}(g)
	}
	wg.Wait()
}
