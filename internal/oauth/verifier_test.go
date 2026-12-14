package oauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestJWTVerifier_Verify_validRSAJWKSAccessToken(t *testing.T) {
	key := newTestRSAKey(t)
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testJWKS("test-key", &key.PublicKey)))
	}))
	defer jwks.Close()

	verifier := NewJWTVerifier(JWTVerifierConfig{
		Issuer:         "https://issuer.example.com",
		Audience:       "fns-mcp",
		JWKSURL:        jwks.URL,
		RequiredScopes: []string{"notes:read"},
	})

	claims, err := verifier.Verify(context.Background(), newTestJWT(t, key, "test-key", jwt.MapClaims{
		"iss":   "https://issuer.example.com",
		"aud":   "fns-mcp",
		"sub":   "subject-1",
		"email": "user@example.com",
		"scope": "notes:read files:read",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"nbf":   time.Now().Add(-time.Minute).Unix(),
		"iat":   time.Now().Add(-time.Minute).Unix(),
	}))
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if claims.Subject != "subject-1" {
		t.Fatalf("Verify() subject = %q, want subject-1", claims.Subject)
	}
	if claims.Raw["email"] != "user@example.com" {
		t.Fatalf("Verify() email claim = %v, want user@example.com", claims.Raw["email"])
	}
}

func TestJWTVerifier_Verify_acceptsAuth0PermissionsClaim(t *testing.T) {
	key := newTestRSAKey(t)
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testJWKS("test-key", &key.PublicKey)))
	}))
	defer jwks.Close()

	verifier := NewJWTVerifier(JWTVerifierConfig{
		Issuer:         "https://issuer.example.com/",
		Audience:       "https://example.test/api/mcp",
		JWKSURL:        jwks.URL,
		RequiredScopes: []string{"notes:read"},
	})

	claims, err := verifier.Verify(context.Background(), newTestJWT(t, key, "test-key", jwt.MapClaims{
		"iss":         "https://issuer.example.com/",
		"aud":         "https://example.test/api/mcp",
		"sub":         "subject-1",
		"permissions": []interface{}{"notes:read", "files:read"},
		"exp":         time.Now().Add(time.Hour).Unix(),
		"nbf":         time.Now().Add(-time.Minute).Unix(),
		"iat":         time.Now().Add(-time.Minute).Unix(),
	}))
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if len(claims.Scopes) != 2 {
		t.Fatalf("Verify() scopes = %v, want Auth0 permissions", claims.Scopes)
	}
}

func TestJWTVerifier_Verify_unknownKidReturnsInvalidToken(t *testing.T) {
	key := newTestRSAKey(t)
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testJWKS("different-key", &key.PublicKey)))
	}))
	defer jwks.Close()

	verifier := NewJWTVerifier(JWTVerifierConfig{
		Issuer:   "https://issuer.example.com",
		Audience: "fns-mcp",
		JWKSURL:  jwks.URL,
	})

	_, err := verifier.Verify(context.Background(), newTestJWT(t, key, "test-key", jwt.MapClaims{
		"iss": "https://issuer.example.com",
		"aud": "fns-mcp",
		"sub": "subject-1",
		"exp": time.Now().Add(time.Hour).Unix(),
	}))
	if !IsInvalidToken(err) {
		t.Fatalf("Verify() error = %v, want invalid token", err)
	}
}

func TestJWTVerifier_Verify_missingRequiredScopeReturnsInsufficientScope(t *testing.T) {
	key := newTestRSAKey(t)
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testJWKS("test-key", &key.PublicKey)))
	}))
	defer jwks.Close()

	verifier := NewJWTVerifier(JWTVerifierConfig{
		Issuer:         "https://issuer.example.com",
		Audience:       "fns-mcp",
		JWKSURL:        jwks.URL,
		RequiredScopes: []string{"notes:write"},
	})

	_, err := verifier.Verify(context.Background(), newTestJWT(t, key, "test-key", jwt.MapClaims{
		"iss":   "https://issuer.example.com",
		"aud":   "fns-mcp",
		"sub":   "subject-1",
		"scope": "notes:read",
		"exp":   time.Now().Add(time.Hour).Unix(),
	}))
	if !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("Verify() error = %v, want ErrInsufficientScope", err)
	}
}

func TestJWTVerifier_CachesJWKSAndCoalescesConcurrentRequests(t *testing.T) {
	key := newTestRSAKey(t)
	var hits atomic.Int32
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testJWKS("k1", &key.PublicKey)))
	}))
	defer jwks.Close()

	verifier := NewJWTVerifier(JWTVerifierConfig{
		Issuer:          "https://issuer.example.com",
		Audience:        "fns-mcp",
		JWKSURL:         jwks.URL,
		CacheTTL:        10 * time.Minute,
		RefreshCooldown: 30 * time.Second,
	})

	tok := newTestJWT(t, key, "k1", jwt.MapClaims{
		"iss": "https://issuer.example.com",
		"aud": "fns-mcp",
		"sub": "user-1",
		"exp": time.Now().Add(time.Hour).Unix(),
		"iat": time.Now().Add(-time.Minute).Unix(),
	})

	// Concurrent verification must coalesce into a single JWKS HTTP fetch via singleflight
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claims, err := verifier.Verify(context.Background(), tok)
			if err != nil {
				t.Errorf("Verify() error = %v", err)
				return
			}
			if claims.Subject != "user-1" {
				t.Errorf("Subject = %q, want user-1", claims.Subject)
			}
		}()
	}
	wg.Wait()

	// Sequential verifications within TTL must also hit cache
	for i := 0; i < 5; i++ {
		if _, err := verifier.Verify(context.Background(), tok); err != nil {
			t.Fatalf("Verify() error = %v", err)
		}
	}

	if got := hits.Load(); got != 1 {
		t.Fatalf("JWKS HTTP requests = %d, want 1", got)
	}
}

func TestJWTVerifier_UnknownKidRefreshCooldown(t *testing.T) {
	key1 := newTestRSAKey(t)
	key2 := newTestRSAKey(t)

	var hits atomic.Int32
	var serveKey2 atomic.Bool
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if serveKey2.Load() {
			_, _ = w.Write([]byte(testJWKS("k2", &key2.PublicKey)))
			return
		}
		_, _ = w.Write([]byte(testJWKS("k1", &key1.PublicKey)))
	}))
	defer jwks.Close()

	var clockMu sync.Mutex
	currentTime := time.Now()
	verifier := NewJWTVerifier(JWTVerifierConfig{
		Issuer:          "https://issuer.example.com",
		Audience:        "fns-mcp",
		JWKSURL:         jwks.URL,
		CacheTTL:        10 * time.Minute,
		RefreshCooldown: 30 * time.Second,
	})
	verifier.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentTime
	}

	tok1 := newTestJWT(t, key1, "k1", jwt.MapClaims{
		"iss": "https://issuer.example.com",
		"aud": "fns-mcp",
		"sub": "user-1",
		"exp": time.Now().Add(time.Hour).Unix(),
		"iat": time.Now().Add(-time.Minute).Unix(),
	})
	tokUnknown := newTestJWT(t, key2, "k2", jwt.MapClaims{
		"iss": "https://issuer.example.com",
		"aud": "fns-mcp",
		"sub": "user-2",
		"exp": time.Now().Add(time.Hour).Unix(),
		"iat": time.Now().Add(-time.Minute).Unix(),
	})

	// Initial fetch populates cache with k1
	if _, err := verifier.Verify(context.Background(), tok1); err != nil {
		t.Fatalf("Verify(tok1) error = %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("initial JWKS hits = %d, want 1", got)
	}

	// Simulate key rotation to k2, but within 30s cooldown: unknown kid must NOT trigger HTTP refetch
	serveKey2.Store(true)
	for i := 0; i < 5; i++ {
		if _, err := verifier.Verify(context.Background(), tokUnknown); !IsInvalidToken(err) {
			t.Fatalf("expected invalid token during cooldown, got %v", err)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("JWKS hits during cooldown = %d, want 1", got)
	}

	// Advance clock past 30s cooldown: now unknown kid k2 triggers a refresh and succeeds
	clockMu.Lock()
	currentTime = currentTime.Add(31 * time.Second)
	clockMu.Unlock()

	claims, err := verifier.Verify(context.Background(), tokUnknown)
	if err != nil {
		t.Fatalf("Verify(tok2 after cooldown) error = %v", err)
	}
	if claims.Subject != "user-2" {
		t.Fatalf("Subject = %q, want user-2", claims.Subject)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("JWKS hits after cooldown refresh = %d, want 2", got)
	}
}

func newTestRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	return key
}

func newTestJWT(t *testing.T, key *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatalf("SignedString() error = %v", err)
	}
	return signed
}

func testJWKS(kid string, key *rsa.PublicKey) string {
	n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
	return `{"keys":[{"kty":"RSA","use":"sig","kid":"` + kid + `","alg":"RS256","n":"` + n + `","e":"` + e + `"}]}`
}
