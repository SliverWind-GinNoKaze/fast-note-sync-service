package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
)

func TestTokenManager_ShareGenerateAndParse(t *testing.T) {
	cfg := TokenConfig{
		SecretKey:     "user-secret",
		ShareTokenKey: "share-secret",
		ShareExpiry:   1 * time.Hour,
		Issuer:        "test-issuer",
	}
	tm := NewTokenManager(cfg)

	// 测试数据
	shareID := int64(12345)
	uid := int64(1001)
	resources := map[string][]string{
		"note": {"note_id_1", "note_id_2"},
		"file": {"file_id_1"},
	}

	// 1. 测试生成和解析
	token, err := tm.ShareGenerate(shareID, uid, resources)
	if err != nil {
		t.Fatalf("ShareGenerate failed: %v", err)
	}

	parsedClaims, err := tm.ShareParse(token)
	if err != nil {
		t.Fatalf("ShareParse failed: %v", err)
	}

	// 验证 SID
	if parsedClaims.SID != shareID {
		t.Errorf("Expected SID %d, got %d", shareID, parsedClaims.SID)
	}

	// 验证 UID
	if parsedClaims.UID != uid {
		t.Errorf("Expected UID %d, got %d", uid, parsedClaims.UID)
	}

	// 验证 ExpiresAt (由于只存了秒级 Unix 戳，允许 1 秒内的误差)
	now := time.Now()
	expectedExp := now.Add(cfg.ShareExpiry)
	if parsedClaims.ExpiresAt.Unix() < expectedExp.Unix()-1 || parsedClaims.ExpiresAt.Unix() > expectedExp.Unix()+1 {
		t.Errorf("Expected ExpiresAt around %v, got %v", expectedExp, parsedClaims.ExpiresAt)
	}

	// 3. 测试错误的密钥
	wrongKeyCfg := cfg
	wrongKeyCfg.ShareTokenKey = "wrong-secret"
	tmWrongKey := NewTokenManager(wrongKeyCfg)

	wrongToken, _ := tmWrongKey.ShareGenerate(shareID, uid, resources)
	_, err = tm.ShareParse(wrongToken)
	if err == nil {
		t.Error("Expected error when parsing token with wrong secret key, but got nil")
	}

	// 4. 测试篡改后的 Token
	tamperedToken := token + "tampered"
	_, err = tm.ShareParse(tamperedToken)
	if err == nil {
		t.Error("Expected error for tampered token, but got nil")
	}
}

func TestTokenManager_GenerateAndParse(t *testing.T) {
	cfg := TokenConfig{
		SecretKey: "user-secret",
		Expiry:    24 * time.Hour,
		Issuer:    "user-issuer",
	}
	tm := NewTokenManager(cfg)

	uid := int64(1001)
	nickname := "testuser"
	ip := "127.0.0.1"

	// 1. 测试生成和解析
	token, err := tm.Generate(uid, nickname, ip, 1, "test-nonce")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	parsedUser, err := tm.Parse(token)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	// 验证字段
	if parsedUser.UID != uid {
		t.Errorf("Expected UID %d, got %d", uid, parsedUser.UID)
	}
	if parsedUser.Nickname != nickname {
		t.Errorf("Expected Nickname %s, got %s", nickname, parsedUser.Nickname)
	}
	if parsedUser.TokenID != 1 {
		t.Errorf("Expected TokenID 1, got %d", parsedUser.TokenID)
	}
	if parsedUser.Nonce != "test-nonce" {
		t.Errorf("Expected Nonce test-nonce, got %s", parsedUser.Nonce)
	}
	if parsedUser.Issuer != cfg.Issuer {
		t.Errorf("Expected Issuer %s, got %s", cfg.Issuer, parsedUser.Issuer)
	}

	// 2. 测试过期（手工签发已过期 JWT 验证 Parse 拒绝）
	expiredClaims := &UserEntity{
		UID:      uid,
		Nickname: nickname,
		TokenID:  1,
		Nonce:    "test-nonce",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-10 * time.Second)),
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-20 * time.Second)),
			NotBefore: jwt.NewNumericDate(time.Now().Add(-20 * time.Second)),
			Issuer:    cfg.Issuer,
			Subject:   "user-token",
			ID:        fmt.Sprintf("%d", uid),
		},
	}
	expiredToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, expiredClaims).SignedString([]byte(cfg.SecretKey + "_" + util.GetMachineID()))
	if err != nil {
		t.Fatalf("sign expired token failed: %v", err)
	}

	_, err = tm.Parse(expiredToken)
	if err == nil {
		t.Error("Expected error for expired token, but got nil")
	}

	// 3. 测试错误的密钥
	wrongKeyCfg := cfg
	wrongKeyCfg.SecretKey = "wrong-user-secret"
	tmWrongKey := NewTokenManager(wrongKeyCfg)

	wrongToken, _ := tmWrongKey.Generate(uid, nickname, ip, 1, "test-nonce")
	_, err = tm.Parse(wrongToken)
	if err == nil {
		t.Error("Expected error for token generated with different secret key, but got nil")
	}

	// 4. 测试篡改后的 Token
	tamperedToken := token + "xyz"
	_, err = tm.Parse(tamperedToken)
	if err == nil {
		t.Error("Expected error for tampered user token, but got nil")
	}
}

func TestTokenManager_NonPositiveExpiryFallbacks(t *testing.T) {
	tm := NewTokenManager(TokenConfig{
		SecretKey:     "secret",
		ShareTokenKey: "share-secret",
		Expiry:        -100 * time.Hour,
		ShareExpiry:   0,
	})

	tok, err := tm.Generate(42, "alice", "127.0.0.1", 7, "nonce-1")
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	parsed, err := tm.Parse(tok)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	expectedMin := time.Now().Add(364 * 24 * time.Hour)
	if parsed.ExpiresAt == nil || parsed.ExpiresAt.Time.Before(expectedMin) {
		t.Fatalf("expected ~365d fallback expiry, got %v", parsed.ExpiresAt)
	}

	shareTok, err := tm.ShareGenerate(99, 42, nil)
	if err != nil {
		t.Fatalf("ShareGenerate failed: %v", err)
	}
	shareEntity, err := tm.ShareParse(shareTok)
	if err != nil {
		t.Fatalf("ShareParse failed: %v", err)
	}
	expectedShareMin := time.Now().Add(29 * 24 * time.Hour)
	if shareEntity.ExpiresAt.Before(expectedShareMin) {
		t.Fatalf("expected ~30d fallback share expiry, got %v", shareEntity.ExpiresAt)
	}
}

func TestTokenManager_GenerateWithExpiry(t *testing.T) {
	tm := NewTokenManager(TokenConfig{
		SecretKey: "secret",
		Expiry:    365 * 24 * time.Hour,
	})
	tme, ok := tm.(TokenManagerWithExpiry)
	if !ok {
		t.Fatalf("expected TokenManager to implement TokenManagerWithExpiry")
	}

	customExpiry := 7 * 24 * time.Hour
	tok, err := tme.GenerateWithExpiry(101, "bob", "127.0.0.1", 55, "nonce-xyz", customExpiry)
	if err != nil {
		t.Fatalf("GenerateWithExpiry failed: %v", err)
	}
	parsed, err := tm.Parse(tok)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if parsed.UID != 101 || parsed.TokenID != 55 || parsed.Nonce != "nonce-xyz" {
		t.Fatalf("unexpected parsed claims: %+v", parsed)
	}
	expectedExp := time.Now().Add(customExpiry)
	diff := parsed.ExpiresAt.Time.Sub(expectedExp)
	if diff < -5*time.Second || diff > 5*time.Second {
		t.Fatalf("expected exp near %v, got %v", expectedExp, parsed.ExpiresAt.Time)
	}
}

func TestTokenManager_ShareGenerateWithExpiry(t *testing.T) {
	tm := NewTokenManager(TokenConfig{
		SecretKey:     "secret",
		ShareTokenKey: "share-secret",
		ShareExpiry:   30 * 24 * time.Hour,
	})
	tme, ok := tm.(TokenManagerWithExpiry)
	if !ok {
		t.Fatalf("expected TokenManager to implement TokenManagerWithExpiry")
	}

	// 1. Permanent share token (zero expiresAt)
	permTok, err := tme.ShareGenerateWithExpiry(123, 456, nil, time.Time{})
	if err != nil {
		t.Fatalf("ShareGenerateWithExpiry(permanent) failed: %v", err)
	}
	permEntity, err := tm.ShareParse(permTok)
	if err != nil {
		t.Fatalf("ShareParse(permanent) failed: %v", err)
	}
	if permEntity.SID != 123 || permEntity.UID != 456 || !permEntity.ExpiresAt.IsZero() {
		t.Fatalf("unexpected permanent share entity: %+v", permEntity)
	}

	// 2. Explicit future expiresAt
	exp := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	timedTok, err := tme.ShareGenerateWithExpiry(124, 456, nil, exp)
	if err != nil {
		t.Fatalf("ShareGenerateWithExpiry(timed) failed: %v", err)
	}
	timedEntity, err := tm.ShareParse(timedTok)
	if err != nil {
		t.Fatalf("ShareParse(timed) failed: %v", err)
	}
	if timedEntity.SID != 124 || timedEntity.UID != 456 || !timedEntity.ExpiresAt.Equal(exp) {
		t.Fatalf("unexpected timed share entity: got %+v want exp %v", timedEntity, exp)
	}

	// 3. Explicit past expiresAt is rejected
	pastTok, err := tme.ShareGenerateWithExpiry(125, 456, nil, time.Now().Add(-10*time.Second))
	if err != nil {
		t.Fatalf("ShareGenerateWithExpiry(past) failed: %v", err)
	}
	if _, err := tm.ShareParse(pastTok); err == nil {
		t.Fatal("expected error for expired share token, got nil")
	}
}
