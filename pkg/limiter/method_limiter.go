package limiter

import (
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/juju/ratelimit"
)

const (
	defaultMaxBuckets = 10000
	defaultIdleTTL    = 10 * time.Minute
)

type bucketEntry struct {
	bucket     *ratelimit.Bucket
	lastAccess time.Time
}

type methodLimiterState struct {
	mu         sync.Mutex
	rules      map[string]BucketRule
	entries    map[string]*bucketEntry
	maxBuckets int
	idleTTL    time.Duration
	now        func() time.Time
	inserts    uint64
}

type MethodLimiter struct {
	*Limiter
	state *methodLimiterState
}

func NewMethodLimiter() Face {
	l := &Limiter{limiterBuckets: make(map[string]*ratelimit.Bucket)}
	return MethodLimiter{
		Limiter: l,
		state: &methodLimiterState{
			rules:      make(map[string]BucketRule),
			entries:    make(map[string]*bucketEntry),
			maxBuckets: defaultMaxBuckets,
			idleTTL:    defaultIdleTTL,
			now:        time.Now,
		},
	}
}

func normalizePath(raw string) string {
	if raw == "" {
		return ""
	}
	if idx := strings.IndexByte(raw, '?'); idx != -1 {
		raw = raw[:idx]
	}
	if unescaped, err := url.PathUnescape(raw); err == nil {
		raw = unescaped
	}
	if raw == "" {
		return ""
	}
	cleaned := path.Clean(raw)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned
}

// Key returns "<normalizedRoutePath>:<clientIP>" using Gin's matched FullPath when available
// (falling back to normalized URL.Path) to prevent URL-encoding bypasses and cross-IP DoS (PR #502).
func (l MethodLimiter) Key(c *gin.Context) string {
	routePath := c.FullPath()
	if routePath == "" && c.Request != nil {
		if c.Request.URL != nil && c.Request.URL.Path != "" {
			routePath = normalizePath(c.Request.URL.Path)
		} else if c.Request.RequestURI != "" {
			routePath = normalizePath(c.Request.RequestURI)
		}
	}
	return routePath + ":" + c.ClientIP()
}

func (l MethodLimiter) matchRuleLocked(key string) (BucketRule, bool) {
	if rule, ok := l.state.rules[key]; ok {
		return rule, true
	}
	if idx := strings.IndexByte(key, ':'); idx > 0 {
		if rule, ok := l.state.rules[key[:idx]]; ok {
			return rule, true
		}
	}
	// Fallback for route templates containing ":" (e.g. Gin params like /api/note/:id)
	var matched BucketRule
	matchedLen := -1
	for ruleKey, rule := range l.state.rules {
		if len(ruleKey) > matchedLen && strings.HasPrefix(key, ruleKey+":") {
			matched = rule
			matchedLen = len(ruleKey)
		}
	}
	if matchedLen >= 0 {
		return matched, true
	}
	return BucketRule{}, false
}

func (l MethodLimiter) evictIdleLocked(now time.Time) {
	if l.state.idleTTL <= 0 {
		return
	}
	for k, entry := range l.state.entries {
		if now.Sub(entry.lastAccess) > l.state.idleTTL {
			delete(l.state.entries, k)
		}
	}
}

func (l MethodLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, entry := range l.state.entries {
		if first || entry.lastAccess.Before(oldestTime) {
			oldestKey = k
			oldestTime = entry.lastAccess
			first = false
		}
	}
	if !first {
		delete(l.state.entries, oldestKey)
	}
}

func (l MethodLimiter) GetBucket(key string) (*ratelimit.Bucket, bool) {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	now := l.state.now()
	if entry, ok := l.state.entries[key]; ok {
		entry.lastAccess = now
		return entry.bucket, true
	}

	rule, ok := l.matchRuleLocked(key)
	if !ok {
		return nil, false
	}

	l.state.inserts++
	if l.state.inserts%256 == 0 || len(l.state.entries) >= l.state.maxBuckets {
		l.evictIdleLocked(now)
	}
	for l.state.maxBuckets > 0 && len(l.state.entries) >= l.state.maxBuckets {
		l.evictOldestLocked()
	}

	bucket := ratelimit.NewBucketWithQuantum(
		rule.FillInterval,
		rule.Capacity,
		rule.Quantum,
	)
	l.state.entries[key] = &bucketEntry{
		bucket:     bucket,
		lastAccess: now,
	}
	return bucket, true
}

func (l MethodLimiter) AddBuckets(rules ...BucketRule) Face {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	for _, rule := range rules {
		ruleKey := normalizePath(rule.Key)
		if ruleKey == "" {
			ruleKey = rule.Key
		}
		rule.Key = ruleKey
		if _, ok := l.state.rules[ruleKey]; !ok {
			l.state.rules[ruleKey] = rule
		}
	}

	return l
}
