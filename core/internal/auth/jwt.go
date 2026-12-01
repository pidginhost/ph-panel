package auth

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// verifyMulti parses tokenString against each secret in order, returning
// the first that validates. It falls through to the next secret only on a
// signature mismatch, which lets JWT_SECRET rotate without invalidating
// tokens minted under the previous secret: sign with the primary, accept
// either during the rotation window. Any non-signature failure (expired,
// wrong audience, malformed) short-circuits and is returned as-is, since a
// different key cannot fix it and the primary's error is the meaningful
// one to surface.
//
// jwt.ParseWithClaims populates claims before verifying the signature, so
// every secret attempt gets a fresh claims value. Failed signature attempts
// must not leak their decoded-but-untrusted claims into the returned value.
func verifyMulti[C jwt.Claims](secrets []string, tokenString string, newClaims func() C, opts ...jwt.ParserOption) (C, *jwt.Token, error) {
	var zero C
	if len(secrets) == 0 {
		return zero, nil, fmt.Errorf("no JWT secret configured")
	}
	var firstErr error
	for _, secret := range secrets {
		claims := newClaims()
		token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
			if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
			}
			return []byte(secret), nil
		}, opts...)
		if err == nil {
			return claims, token, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
			return zero, nil, err
		}
	}
	return zero, nil, firstErr
}

// Claims represents the JWT claims for access tokens.
type Claims struct {
	SessionVersion int64     `json:"session_version"`
	UserID         uuid.UUID `json:"user_id"`
	Email          string    `json:"email"`
	Username       string    `json:"username"`
	Role           string    `json:"role"`
	jwt.RegisteredClaims
}

// RefreshClaims represents the JWT claims for refresh tokens. SessionID
// names the browser session the token belongs to; it is minted at login
// and carried by every rotated token, so revoking the session ends the
// refresh chain too.
type RefreshClaims struct {
	SessionVersion int64     `json:"session_version"`
	UserID         uuid.UUID `json:"user_id"`
	SessionID      string    `json:"sid"`
	jwt.RegisteredClaims
}

// BootstrapClaims represents the JWT claims for app bootstrap tokens.
type BootstrapClaims struct {
	UserID      uuid.UUID   `json:"user_id"`
	AccountID   uuid.UUID   `json:"account_id"`
	App         string      `json:"app"`
	Credentials interface{} `json:"credentials"`
	jwt.RegisteredClaims
}

// GenerateAccessToken creates a short-lived JWT access token. Each
// call mints a fresh `jti` (RegisteredClaims.ID); the auth
// middleware rejects any jti that's been added to the Redis
// blocklist on logout. Without a per-token id we'd have no way to
// revoke a still-valid access token short of forcing a no-previous-secret
// JWT_SECRET rotation.
func GenerateAccessToken(secret string, ttl time.Duration, userID uuid.UUID, email, username, role string, sessionVersion int64) (string, error) {
	now := time.Now()
	claims := Claims{
		SessionVersion: sessionVersion,
		UserID:         userID,
		Email:          email,
		Username:       username,
		Role:           role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "phpanel",
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"phpanel"},
			ID:        uuid.New().String(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// GenerateRefreshToken creates a long-lived JWT refresh token for the
// browser session sessionID.
func GenerateRefreshToken(secret string, ttl time.Duration, userID uuid.UUID, sessionVersion int64, sessionID string) (string, error) {
	now := time.Now()
	claims := RefreshClaims{
		SessionVersion: sessionVersion,
		UserID:         userID,
		SessionID:      sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "phpanel",
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"phpanel-refresh"},
			ID:        uuid.New().String(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// GenerateBootstrapToken creates a short-lived token for app session bootstrap.
func GenerateBootstrapToken(secret string, userID, accountID uuid.UUID, app string, credentials interface{}) (string, error) {
	now := time.Now()
	claims := BootstrapClaims{
		UserID:      userID,
		AccountID:   accountID,
		App:         app,
		Credentials: credentials,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(30 * time.Second)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "phpanel",
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"bootstrap"},
			// Apps accept each launch token once, keyed by this id.
			ID: uuid.NewString(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// ParseJTI returns the `jti` (registered ID claim) of a freshly
// issued access token without performing the full audience /
// expiry check. Used by the session-tracking path in the login
// handler — the token is freshly minted, so we don't need to
// validate; we just want the id to register the session in
// Redis. Errors only on a malformed signature, which would mean
// our own minting just produced an unparseable token.
func ParseJTI(secret, tokenString string) (string, error) {
	claims, err := ValidateAccessToken(secret, tokenString)
	if err != nil {
		return "", err
	}
	return claims.ID, nil
}

// ValidateAccessToken parses and validates an access token against a
// single secret. Convenience wrapper over ValidateAccessTokenMulti.
func ValidateAccessToken(secret, tokenString string) (*Claims, error) {
	return ValidateAccessTokenMulti([]string{secret}, tokenString)
}

// ValidateAccessTokenMulti validates an access token, accepting any of the
// configured secrets (primary first, then previous during a JWT_SECRET
// rotation window).
func ValidateAccessTokenMulti(secrets []string, tokenString string) (*Claims, error) {
	claims, token, err := verifyMulti(secrets, tokenString, func() *Claims { return &Claims{} }, jwt.WithAudience("phpanel"))
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("invalid token claims")
	}
	return claims, nil
}

// ValidateRefreshToken parses and validates a refresh token against a
// single secret. Convenience wrapper over ValidateRefreshTokenMulti.
func ValidateRefreshToken(secret, tokenString string) (*RefreshClaims, error) {
	return ValidateRefreshTokenMulti([]string{secret}, tokenString)
}

// ValidateRefreshTokenMulti validates a refresh token, accepting any of the
// configured secrets (primary first, then previous during rotation).
func ValidateRefreshTokenMulti(secrets []string, tokenString string) (*RefreshClaims, error) {
	claims, token, err := verifyMulti(secrets, tokenString, func() *RefreshClaims { return &RefreshClaims{} }, jwt.WithAudience("phpanel-refresh"))
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("invalid refresh token claims")
	}
	return claims, nil
}
