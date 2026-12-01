// VAPID configuration + helpers for Phase 3 push.
//
// VAPID (Voluntary Application Server Identification for Web Push,
// RFC 8292) authenticates the webmail backend to the push provider
// when it sends a notification. The signature is over a P-256 EC
// key pair: the private key signs delivery JWTs, the public key
// goes into the SPA's PushManager.subscribe call as
// `applicationServerKey`.
//
// This file ships the config validator + key-pair generator + a
// JSON body for GET /api/push/public-key. The actual WebPush
// signing + send lives in webpush.go (Stage C4).

package push

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// VAPIDConfig is the resolved VAPID environment. An empty value
// (Configured() == false) keeps the WebPush channel disabled so
// the rest of webmail boots without the operator setting up keys.
type VAPIDConfig struct {
	PrivateKey string // base64url-encoded raw 32-byte P-256 d
	PublicKey  string // base64url-encoded uncompressed P-256 public key (65 bytes)
	Subject    string // mailto:... or https://... per RFC 8292 §2
	KeyID      string // stamps push_subscription rows for rotation tracking
}

// Configured reports whether all VAPID settings are present to
// drive a WebPush send. Missing pieces disable push without erroring.
func (c VAPIDConfig) Configured() bool {
	return c.PrivateKey != "" && c.PublicKey != "" && c.Subject != "" && c.KeyID != ""
}

// Validate makes sure every piece decodes to the right shape. It
// is called once at startup; later push sends rely on this to have
// run successfully.
func (c VAPIDConfig) Validate() error {
	if !c.Configured() {
		return ErrVAPIDNotConfigured
	}
	priv, err := decodeVAPIDPrivate(c.PrivateKey)
	if err != nil {
		return fmt.Errorf("vapid: private key: %w", err)
	}
	pub, err := decodeVAPIDPublic(c.PublicKey)
	if err != nil {
		return fmt.Errorf("vapid: public key: %w", err)
	}
	if !bytes.Equal(priv.PublicKey().Bytes(), pub.Bytes()) {
		return errors.New("vapid: public key does not match private key")
	}
	if err := validateVAPIDSubject(c.Subject); err != nil {
		return err
	}
	if strings.ContainsAny(c.KeyID, " \t\r\n") {
		return errors.New("vapid: key id must not contain whitespace")
	}
	return nil
}

// ErrVAPIDNotConfigured surfaces when handlers ask for the active
// VAPID state and the operator has not provided one. The push
// handlers translate this into a clear "push unavailable"
// problem so the SPA can show the toggle as unsupported.
var ErrVAPIDNotConfigured = errors.New("push: VAPID not configured")

// GenerateVAPIDKeys produces a fresh P-256 keypair encoded the
// way webpush-go and the SPA's PushManager expect: raw 32-byte
// scalar for the private key, 65-byte uncompressed point for the
// public key, both base64url without padding.
//
// Operators generate these once; the same values land in
// webmail.env as VAPID_PRIVATE_KEY + VAPID_PUBLIC_KEY.
func GenerateVAPIDKeys() (privateKey, publicKey string, err error) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("vapid: generate key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(priv.Bytes()),
		base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		nil
}

// PublicKeyResponse is the GET /api/push/public-key body. The SPA
// passes the value verbatim to PushManager.subscribe.
type PublicKeyResponse struct {
	PublicKey string `json:"public_key"`
	KeyID     string `json:"key_id"`
}

// decodeVAPIDPrivate parses the base64url private scalar into an
// ecdh.PrivateKey. Used by startup validation.
func decodeVAPIDPrivate(encoded string) (*ecdh.PrivateKey, error) {
	if encoded == "" {
		return nil, errors.New("empty private key")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("base64: %w", err)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("expected 32 raw bytes, got %d", len(raw))
	}
	priv, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid private scalar: %w", err)
	}
	return priv, nil
}

func decodeVAPIDPublic(encoded string) (*ecdh.PublicKey, error) {
	if encoded == "" {
		return nil, errors.New("empty public key")
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("base64: %w", err)
	}
	if len(raw) != 65 {
		return nil, fmt.Errorf("expected 65 uncompressed bytes, got %d", len(raw))
	}
	pub, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid point: %w", err)
	}
	return pub, nil
}

func validateVAPIDSubject(subject string) error {
	if subject == "" {
		return errors.New("vapid: subject required")
	}
	if strings.TrimSpace(subject) != subject {
		return errors.New("vapid: subject must not have surrounding whitespace")
	}
	parsed, err := url.Parse(subject)
	if err != nil {
		return fmt.Errorf("vapid: subject URI: %w", err)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "mailto":
		if parsed.Opaque == "" {
			return errors.New("vapid: subject mailto:<addr> missing address")
		}
		if strings.ContainsAny(parsed.Opaque, " \t\r\n") {
			return errors.New("vapid: subject mailto:<addr> must not contain whitespace")
		}
		return nil
	case "https":
		if parsed.Host == "" {
			return errors.New("vapid: subject https URL missing host")
		}
		return nil
	case "http":
		return errors.New("vapid: subject must not use http")
	default:
		return errors.New("vapid: subject must start with mailto: or https://")
	}
}
