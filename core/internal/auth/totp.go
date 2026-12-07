package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image/png"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
)

const (
	totpIssuer       = "PH Panel"
	backupCodeCount  = 10
	backupCodeLength = 8
	twoFactorTTL     = 5 * time.Minute
)

// TwoFactorClaims represents the JWT claims for a 2FA challenge token.
type TwoFactorClaims struct {
	SessionVersion int64     `json:"session_version"`
	UserID         uuid.UUID `json:"user_id"`
	jwt.RegisteredClaims
}

// GenerateTOTPKey creates a new TOTP key for the given user.
func GenerateTOTPKey(username string) (*otp.Key, error) {
	return totp.Generate(totp.GenerateOpts{
		Issuer:      totpIssuer,
		AccountName: username,
		Period:      30,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
}

// TOTPKeyToQRDataURI renders the TOTP key as a PNG QR code and returns a data URI.
func TOTPKeyToQRDataURI(key *otp.Key) (string, error) {
	img, err := key.Image(200, 200)
	if err != nil {
		return "", fmt.Errorf("generate qr image: %w", err)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", fmt.Errorf("encode qr png: %w", err)
	}

	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// totpPeriod and totpSkew match GenerateTOTPKey and the authenticator apps
// it targets: 30-second steps, with one step of clock drift accepted either
// side of the server's current step.
const (
	totpPeriod = 30
	totpSkew   = 1
)

// MatchTOTPStep checks a 6-digit TOTP code against a secret at time now and
// returns the time step (Unix time / 30s) the code belongs to. The caller
// must refuse a step that is not newer than the last one it accepted for this
// secret (RFC 6238 section 5.2); a valid code alone may be a replay.
func MatchTOTPStep(secret, code string, now time.Time) (int64, bool) {
	current := now.Unix() / totpPeriod
	opts := hotp.ValidateOpts{Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}
	for step := current - totpSkew; step <= current+totpSkew; step++ {
		if step < 0 {
			continue
		}
		ok, err := hotp.ValidateCustom(code, uint64(step), secret, opts)
		if err != nil || !ok {
			continue
		}
		// Six-digit values can collide across steps with overlapping validity
		// windows. Refuse the later occurrence even after the earlier step
		// leaves the window, or its spent code could acquire a fresh step.
		for prior := max(int64(0), step-2*totpSkew); prior < step; prior++ {
			if duplicate, err := hotp.ValidateCustom(code, uint64(prior), secret, opts); err == nil && duplicate {
				return 0, false
			}
		}
		return step, true
	}
	return 0, false
}

// GenerateBackupCodes creates a set of random backup codes and their SHA-256 hashes.
// Returns (plaintext codes for display, hashed codes for storage).
func GenerateBackupCodes() ([]string, []string, error) {
	plain := make([]string, backupCodeCount)
	hashed := make([]string, backupCodeCount)

	for i := 0; i < backupCodeCount; i++ {
		code, err := randomDigits(backupCodeLength)
		if err != nil {
			return nil, nil, fmt.Errorf("generate backup code: %w", err)
		}
		plain[i] = code
		hashed[i] = hashBackupCode(code)
	}

	return plain, hashed, nil
}

// BackupCodeHash returns the stored form of a backup code.
func BackupCodeHash(code string) string {
	return hashBackupCode(code)
}

// VerifyBackupCode checks a code against a list of hashed backup codes.
// Returns the index of the matched code, or -1 if no match.
func VerifyBackupCode(code string, hashedCodes []string) int {
	h := hashBackupCode(code)
	for i, stored := range hashedCodes {
		if stored == h {
			return i
		}
	}
	return -1
}

func hashBackupCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func randomDigits(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = '0' + b[i]%10
	}
	return string(b), nil
}

// GenerateTwoFactorToken creates a short-lived JWT for the 2FA challenge step.
func GenerateTwoFactorToken(secret string, userID uuid.UUID, sessionVersion int64) (string, error) {
	now := time.Now()
	claims := TwoFactorClaims{
		SessionVersion: sessionVersion,
		UserID:         userID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(twoFactorTTL)),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    "phpanel",
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"phpanel-2fa"},
			ID:        uuid.New().String(),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// ValidateTwoFactorToken parses and validates a 2FA challenge token
// against a single secret. Convenience wrapper over the Multi variant.
func ValidateTwoFactorToken(secret, tokenString string) (*TwoFactorClaims, error) {
	return ValidateTwoFactorTokenMulti([]string{secret}, tokenString)
}

// ValidateTwoFactorTokenMulti validates a 2FA challenge token, accepting
// any of the configured secrets (primary first, then previous during a
// JWT_SECRET rotation window).
func ValidateTwoFactorTokenMulti(secrets []string, tokenString string) (*TwoFactorClaims, error) {
	claims, token, err := verifyMulti(secrets, tokenString, func() *TwoFactorClaims { return &TwoFactorClaims{} }, jwt.WithAudience("phpanel-2fa"))
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("invalid 2fa token claims")
	}
	return claims, nil
}
