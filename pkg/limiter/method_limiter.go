package limiter

import (
	"container/list"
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
	keySeparator      = "\x00"
)

type bucketEntry struct {
	key        string
	bucket     *ratelimit.Bucket
	lastAccess time.Time
}

type methodLimiterState struct {
	mu         sync.Mutex
	rules      map[string]BucketRule
	entries    map[string]*list.Element
	order      *list.List
	maxBuckets int
	idleTTL    time.Duration
	now        func() time.Time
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
			entries:    make(map[string]*list.Element),
			order:      list.New(),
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

// Key returns "<normalizedRoutePath>\x00<clientIP>" using Gin's matched FullPath when available
// (falling back to normalized URL.Path) to prevent URL-encoding bypasses, cross-IP DoS,
// and ":" delimiter collisions with Gin route params or IPv6 addresses (PR #502).
func (l MethodLimiter) Key(c *gin.Context) string {
	routePath := c.FullPath()
	if routePath == "" && c.Request != nil {
		if c.Request.URL != nil && c.Request.URL.Path != "" {
			routePath = normalizePath(c.Request.URL.Path)
		} else if c.Request.RequestURI != "" {
			routePath = normalizePath(c.Request.RequestURI)
		}
	}
	return routePath + keySeparator + c.ClientIP()
}

func (l MethodLimiter) matchRuleLocked(key string) (BucketRule, bool) {
	if rule, ok := l.state.rules[key]; ok {
		return rule, true
	}
	if routePath, _, hasSep := strings.Cut(key, keySeparator); hasSep {
		if rule, ok := l.state.rules[routePath]; ok {
			return rule, true
		}
	}
	return BucketRule{}, false
}

func (l MethodLimiter) evictIdleLocked(now time.Time) {
	if l.state.idleTTL <= 0 {
		return
	}
	for oldest := l.state.order.Back(); oldest != nil; oldest = l.state.order.Back() {
		entry := oldest.Value.(*bucketEntry)
		if now.Sub(entry.lastAccess) <= l.state.idleTTL {
			break
		}
		delete(l.state.entries, entry.key)
		l.state.order.Remove(oldest)
	}
}

func (l MethodLimiter) evictOldestLocked() {
	oldest := l.state.order.Back()
	if oldest == nil {
		return
	}
	entry := oldest.Value.(*bucketEntry)
	delete(l.state.entries, entry.key)
	l.state.order.Remove(oldest)
}

func (l MethodLimiter) GetBucket(key string) (*ratelimit.Bucket, bool) {
	l.state.mu.Lock()
	defer l.state.mu.Unlock()

	now := l.state.now()
	if elem, ok := l.state.entries[key]; ok {
		entry := elem.Value.(*bucketEntry)
		entry.lastAccess = now
		l.state.order.MoveToFront(elem)
		return entry.bucket, true
	}

	rule, ok := l.matchRuleLocked(key)
	if !ok {
		return nil, false
	}

	l.evictIdleLocked(now)
	for l.state.maxBuckets > 0 && l.state.order.Len() >= l.state.maxBuckets {
		l.evictOldestLocked()
	}

	bucket := ratelimit.NewBucketWithQuantum(
		rule.FillInterval,
		rule.Capacity,
		rule.Quantum,
	)
	entry := &bucketEntry{
		key:        key,
		bucket:     bucket,
		lastAccess: now,
	}
	l.state.entries[key] = l.state.order.PushFront(entry)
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
