package appsdk

import (
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestValidateBootstrapTokenSingleSecret(t *testing.T) {
	token := signBootstrapToken(t, "old-secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"})

	claims, err := ValidateBootstrapToken("old-secret", token)
	if err != nil {
		t.Fatalf("bootstrap token should validate with its signing secret: %v", err)
	}
	if claims.App != "file-manager" {
		t.Fatalf("App = %q, want file-manager", claims.App)
	}

	_, err = ValidateBootstrapToken("new-secret", token)
	if err == nil {
		t.Fatal("bootstrap token must not validate against a different secret")
	}
	if !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Fatalf("wrong bootstrap secret should report signature invalid, got %v", err)
	}
}

func TestValidateBootstrapTokenRejectsExpiredToken(t *testing.T) {
	token := signBootstrapToken(t, "secret", time.Now().Add(-time.Second), jwt.ClaimStrings{"bootstrap"})

	_, err := ValidateBootstrapToken("secret", token)
	if err == nil {
		t.Fatal("expired bootstrap token must be rejected")
	}
	if !errors.Is(err, jwt.ErrTokenExpired) {
		t.Fatalf("expired bootstrap token should report expiry, got %v", err)
	}
}

func TestValidateBootstrapTokenRequiresIssuerExpiryAndHS256(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name   string
		claims BootstrapClaims
		method jwt.SigningMethod
	}{
		{
			name: "missing expiration",
			claims: BootstrapClaims{RegisteredClaims: jwt.RegisteredClaims{
				Issuer: "phpanel", Audience: jwt.ClaimStrings{"bootstrap"},
			}},
			method: jwt.SigningMethodHS256,
		},
		{
			name: "wrong issuer",
			claims: BootstrapClaims{RegisteredClaims: jwt.RegisteredClaims{
				Issuer: "other", Audience: jwt.ClaimStrings{"bootstrap"},
				ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
			}},
			method: jwt.SigningMethodHS256,
		},
		{
			name: "wrong signing algorithm",
			claims: BootstrapClaims{RegisteredClaims: jwt.RegisteredClaims{
				Issuer: "phpanel", Audience: jwt.ClaimStrings{"bootstrap"},
				ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
			}},
			method: jwt.SigningMethodHS512,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := jwt.NewWithClaims(tt.method, tt.claims).SignedString([]byte("secret"))
			if err != nil {
				t.Fatalf("sign token: %v", err)
			}
			if _, err := ValidateBootstrapToken("secret", token); err == nil {
				t.Fatal("invalid bootstrap token was accepted")
			}
		})
	}
}

func TestValidateBootstrapAppRejectsDifferentApp(t *testing.T) {
	claims := &BootstrapClaims{App: "file-manager"}
	if err := validateBootstrapApp(claims, "db-manager"); err == nil {
		t.Fatal("bootstrap token for another app was accepted")
	}
	if err := validateBootstrapApp(claims, "file-manager"); err != nil {
		t.Fatalf("matching app rejected: %v", err)
	}
}

func signBootstrapToken(t *testing.T, secret string, expiresAt time.Time, audience jwt.ClaimStrings) string {
	return signBootstrapTokenForApp(t, secret, expiresAt, audience, "file-manager")
}

func signBootstrapTokenForApp(t *testing.T, secret string, expiresAt time.Time, audience jwt.ClaimStrings, appName string) string {
	t.Helper()
	claims := BootstrapClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "phpanel",
			Subject:   "user-1",
			Audience:  audience,
			ID:        rand.Text(),
		},
		UserID:    "user-1",
		AccountID: "account-1",
		App:       appName,
		Credentials: map[string]any{
			"host": "example.test",
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign bootstrap token: %v", err)
	}
	return token
}
