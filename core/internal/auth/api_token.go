package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

const APITokenPrefix = "phpt_"

// GenerateAPIToken creates a new API token and returns both the raw token
// (to show the user once) and the SHA-256 hash (to store in the database).
func GenerateAPIToken() (rawToken string, tokenHash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate token: %w", err)
	}
	raw := APITokenPrefix + base64.URLEncoding.EncodeToString(b)
	hash := sha256.Sum256([]byte(raw))
	return raw, hex.EncodeToString(hash[:]), nil
}

// HashAPIToken hashes a raw API token for database lookup.
func HashAPIToken(rawToken string) string {
	hash := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(hash[:])
}

// IsAPIToken checks if a token string has the API token prefix.
func IsAPIToken(token string) bool {
	return strings.HasPrefix(token, APITokenPrefix)
}
