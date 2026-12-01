package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestGenerateBootstrapTokensHaveUniqueIDs(t *testing.T) {
	userID, accountID := uuid.New(), uuid.New()
	var previousID string
	for range 2 {
		raw, err := GenerateBootstrapToken("test-secret", userID, accountID, "file-manager", map[string]any{"host": "example.test"})
		if err != nil {
			t.Fatal(err)
		}
		claims := &BootstrapClaims{}
		_, err = jwt.ParseWithClaims(raw, claims, func(*jwt.Token) (any, error) {
			return []byte("test-secret"), nil
		}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
			jwt.WithIssuer("phpanel"), jwt.WithAudience("bootstrap"), jwt.WithExpirationRequired())
		if err != nil {
			t.Fatalf("validate launch token: %v", err)
		}
		if claims.ID == "" || claims.ID == previousID {
			t.Fatal("each launch token must have a fresh nonempty id")
		}
		previousID = claims.ID
	}
}

func TestGenerateAndValidateAccessToken(t *testing.T) {
	secret := "test-secret"
	userID := uuid.New()

	token, err := GenerateAccessToken(secret, 15*time.Minute, userID, "test@example.com", "testuser", "owner", 7)
	if err != nil {
		t.Fatal(err)
	}

	claims, err := ValidateAccessToken(secret, token)
	if err != nil {
		t.Fatal(err)
	}

	if claims.UserID != userID {
		t.Errorf("user_id = %v, want %v", claims.UserID, userID)
	}
	if claims.SessionVersion != 7 {
		t.Errorf("session_version = %d, want 7", claims.SessionVersion)
	}
	if claims.Email != "test@example.com" {
		t.Errorf("email = %v, want test@example.com", claims.Email)
	}
	if claims.Role != "owner" {
		t.Errorf("role = %v, want owner", claims.Role)
	}
}

func TestAccessTokenExpiry(t *testing.T) {
	secret := "test-secret"
	userID := uuid.New()

	token, _ := GenerateAccessToken(secret, -1*time.Second, userID, "x@x.com", "x", "owner", 0)
	_, err := ValidateAccessToken(secret, token)
	if err == nil {
		t.Fatal("expected expired token error")
	}
}

func TestAccessTokenWrongSecret(t *testing.T) {
	userID := uuid.New()
	token, _ := GenerateAccessToken("secret1", 15*time.Minute, userID, "x@x.com", "x", "owner", 0)
	_, err := ValidateAccessToken("secret2", token)
	if err == nil {
		t.Fatal("expected invalid signature error")
	}
}

func TestRefreshTokenRoundTrip(t *testing.T) {
	secret := "test-secret"
	userID := uuid.New()

	sessionID := uuid.NewString()

	token, err := GenerateRefreshToken(secret, 7*24*time.Hour, userID, 7, sessionID)
	if err != nil {
		t.Fatal(err)
	}

	claims, err := ValidateRefreshToken(secret, token)
	if err != nil {
		t.Fatal(err)
	}

	if claims.SessionVersion != 7 {
		t.Errorf("session_version = %d, want 7", claims.SessionVersion)
	}

	if claims.SessionID != sessionID {
		t.Errorf("sid = %q, want %q", claims.SessionID, sessionID)
	}

	if claims.UserID != userID {
		t.Errorf("user_id = %v, want %v", claims.UserID, userID)
	}
}

func TestRefreshTokenCannotBeUsedAsAccess(t *testing.T) {
	secret := "test-secret"
	userID := uuid.New()

	refreshToken, _ := GenerateRefreshToken(secret, 7*24*time.Hour, userID, 7, uuid.NewString())
	_, err := ValidateAccessToken(secret, refreshToken)
	if err == nil {
		t.Fatal("refresh token should not validate as access token (different audience)")
	}
}

func TestPasswordHashAndCheck(t *testing.T) {
	hash, err := HashPassword("mypassword")
	if err != nil {
		t.Fatal(err)
	}

	if !CheckPassword(hash, "mypassword") {
		t.Error("expected password to match")
	}
	if CheckPassword(hash, "wrongpassword") {
		t.Error("expected wrong password to not match")
	}
}
