package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Double-key rotation: the running panel must accept tokens minted under
// the previous JWT secret while signing new tokens with the primary, so
// JWT_SECRET can be rotated without forcing every active user to log in
// again.

func TestValidateAccessTokenMulti_PreviousSecret(t *testing.T) {
	const oldSecret, newSecret = "old-secret", "new-secret"
	userID := uuid.New()

	token, err := GenerateAccessToken(oldSecret, 15*time.Minute, userID, "u@x.com", "u", "owner", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Token minted under the old secret must validate after rotation.
	claims, err := ValidateAccessTokenMulti([]string{newSecret, oldSecret}, token)
	if err != nil {
		t.Fatalf("token signed with previous secret must validate: %v", err)
	}
	if claims.UserID != userID {
		t.Errorf("user_id = %v, want %v", claims.UserID, userID)
	}

	// New-secret token validates too.
	newToken, _ := GenerateAccessToken(newSecret, 15*time.Minute, userID, "u@x.com", "u", "owner", 0)
	if _, err := ValidateAccessTokenMulti([]string{newSecret, oldSecret}, newToken); err != nil {
		t.Fatalf("token signed with primary secret must validate: %v", err)
	}
}

func TestValidateAccessTokenMulti_UnknownSecretRejected(t *testing.T) {
	token, _ := GenerateAccessToken("attacker-secret", 15*time.Minute, uuid.New(), "u@x.com", "u", "owner", 0)
	if _, err := ValidateAccessTokenMulti([]string{"new-secret", "old-secret"}, token); err == nil {
		t.Fatal("token signed with an unconfigured secret must be rejected")
	}
}

func TestValidateAccessTokenMulti_ExpiredReportsExpiry(t *testing.T) {
	const primary = "primary"
	token, _ := GenerateAccessToken(primary, -1*time.Second, uuid.New(), "u@x.com", "u", "owner", 0)

	// Expired token signed by the primary: the fallback to the previous
	// secret must not mask the expiry as a signature error.
	_, err := ValidateAccessTokenMulti([]string{primary, "previous"}, token)
	if err == nil {
		t.Fatal("expired token must be rejected")
	}
	if !errors.Is(err, jwt.ErrTokenExpired) {
		t.Errorf("expired token should report expiry, got %v", err)
	}
	if errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Error("expiry must not be masked as a signature error by the previous-secret fallback")
	}
}

func TestValidateAccessTokenMulti_PreviousSecretExpiredReportsExpiry(t *testing.T) {
	const primary, previous = "primary", "previous"
	token, _ := GenerateAccessToken(previous, -1*time.Second, uuid.New(), "u@x.com", "u", "owner", 0)

	_, err := ValidateAccessTokenMulti([]string{primary, previous}, token)
	if err == nil {
		t.Fatal("expired previous-secret token must be rejected")
	}
	if !errors.Is(err, jwt.ErrTokenExpired) {
		t.Errorf("expired previous-secret token should report expiry, got %v", err)
	}
	if errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Error("expiry must not be masked by the primary-secret signature miss")
	}
}

func TestValidateAccessTokenMulti_Empty(t *testing.T) {
	token, _ := GenerateAccessToken("s", 15*time.Minute, uuid.New(), "u@x.com", "u", "owner", 0)
	if _, err := ValidateAccessTokenMulti(nil, token); err == nil {
		t.Fatal("no configured secrets must reject")
	}
}

func TestVerifyMultiReturnsClaimsFromSuccessfulAttempt(t *testing.T) {
	const oldSecret, newSecret = "old-secret", "new-secret"
	userID := uuid.New()
	token, _ := GenerateAccessToken(oldSecret, 15*time.Minute, userID, "u@x.com", "u", "owner", 0)

	var attempts []*Claims
	claims, parsed, err := verifyMulti([]string{newSecret, oldSecret}, token, func() *Claims {
		c := &Claims{}
		attempts = append(attempts, c)
		return c
	}, jwt.WithAudience("phpanel"))
	if err != nil {
		t.Fatalf("previous-secret token should validate: %v", err)
	}
	if parsed == nil || !parsed.Valid {
		t.Fatal("previous-secret token returned invalid parsed token")
	}
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempts))
	}
	if attempts[0].UserID != userID {
		t.Fatal("test setup expected jwt to populate claims before signature verification")
	}
	if claims != attempts[1] {
		t.Fatal("verifyMulti returned claims from a failed signature attempt")
	}
	if claims.UserID != userID {
		t.Errorf("user_id = %v, want %v", claims.UserID, userID)
	}
}

func TestVerifyMultiDoesNotReturnClaimsWhenAllSecretsFail(t *testing.T) {
	userID := uuid.New()
	token, _ := GenerateAccessToken("attacker-secret", 15*time.Minute, userID, "u@x.com", "u", "owner", 0)

	var attempts []*Claims
	claims, parsed, err := verifyMulti([]string{"primary", "previous"}, token, func() *Claims {
		c := &Claims{}
		attempts = append(attempts, c)
		return c
	}, jwt.WithAudience("phpanel"))
	if err == nil {
		t.Fatal("unconfigured signer must be rejected")
	}
	if !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Fatalf("all-fail path should return wrapped signature error, got %v", err)
	}
	if parsed != nil {
		t.Fatalf("parsed token = %#v, want nil on failure", parsed)
	}
	if claims != nil {
		t.Fatalf("claims = %#v, want nil on failure", claims)
	}
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempts))
	}
	if attempts[0].UserID != userID || attempts[1].UserID != userID {
		t.Fatal("test setup expected failed signature attempts to decode untrusted claims")
	}
}

func TestSingleSecretValidatorsDelegate(t *testing.T) {
	const secret = "s"
	userID := uuid.New()

	at, _ := GenerateAccessToken(secret, time.Minute, userID, "u@x.com", "u", "owner", 0)
	if _, err := ValidateAccessToken(secret, at); err != nil {
		t.Fatalf("single-secret access validation broke: %v", err)
	}
	rt, _ := GenerateRefreshToken(secret, time.Hour, userID, 0, uuid.NewString())
	if _, err := ValidateRefreshToken(secret, rt); err != nil {
		t.Fatalf("single-secret refresh validation broke: %v", err)
	}
}

func TestValidateRefreshTokenMulti_PreviousSecret(t *testing.T) {
	const oldSecret, newSecret = "old", "new"
	userID := uuid.New()
	token, _ := GenerateRefreshToken(oldSecret, time.Hour, userID, 0, uuid.NewString())
	claims, err := ValidateRefreshTokenMulti([]string{newSecret, oldSecret}, token)
	if err != nil {
		t.Fatalf("refresh token signed with previous secret must validate: %v", err)
	}
	if claims.UserID != userID {
		t.Errorf("user_id = %v, want %v", claims.UserID, userID)
	}
}

func TestValidateTwoFactorTokenMulti_PreviousSecret(t *testing.T) {
	const oldSecret, newSecret = "old", "new"
	userID := uuid.New()
	token, _ := GenerateTwoFactorToken(oldSecret, userID, 0)
	claims, err := ValidateTwoFactorTokenMulti([]string{newSecret, oldSecret}, token)
	if err != nil {
		t.Fatalf("2fa token signed with previous secret must validate: %v", err)
	}
	if claims.UserID != userID {
		t.Errorf("user_id = %v, want %v", claims.UserID, userID)
	}
}
