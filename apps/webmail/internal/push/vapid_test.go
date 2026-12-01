package push

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func mustGenerate(t *testing.T) (string, string) {
	t.Helper()
	priv, pub, err := GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("GenerateVAPIDKeys: %v", err)
	}
	return priv, pub
}

func TestGenerateVAPIDKeys_RoundTrip(t *testing.T) {
	priv, pub := mustGenerate(t)
	if priv == "" || pub == "" {
		t.Fatal("empty keys")
	}
	// Both must decode back into a key.
	if _, err := decodeVAPIDPrivate(priv); err != nil {
		t.Fatalf("decode private: %v", err)
	}
	if _, err := decodeVAPIDPublic(pub); err != nil {
		t.Fatalf("decode public: %v", err)
	}
	// Private + public must match: derived public from private
	// equals the encoded public.
	privKey, _ := decodeVAPIDPrivate(priv)
	if _, ok := samePublicKey(privKey, pub); !ok {
		t.Fatal("derived public key does not match encoded one")
	}
}

func samePublicKey(priv *ecdh.PrivateKey, encodedPub string) (string, bool) {
	derived, err := decodeVAPIDPublic(encodedPub)
	if err != nil {
		return err.Error(), false
	}
	return "", bytes.Equal(priv.PublicKey().Bytes(), derived.Bytes())
}

func TestVAPIDConfig_Configured(t *testing.T) {
	cases := []struct {
		name string
		c    VAPIDConfig
		want bool
	}{
		{"all-set", VAPIDConfig{PrivateKey: "p", PublicKey: "P", Subject: "mailto:a@b", KeyID: "k"}, true},
		{"missing-private", VAPIDConfig{PublicKey: "P", Subject: "mailto:a@b", KeyID: "k"}, false},
		{"missing-public", VAPIDConfig{PrivateKey: "p", Subject: "mailto:a@b", KeyID: "k"}, false},
		{"missing-subject", VAPIDConfig{PrivateKey: "p", PublicKey: "P", KeyID: "k"}, false},
		{"missing-keyid", VAPIDConfig{PrivateKey: "p", PublicKey: "P", Subject: "mailto:a@b"}, false},
	}
	for _, tc := range cases {
		if got := tc.c.Configured(); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVAPIDConfig_Validate(t *testing.T) {
	priv, pub := mustGenerate(t)
	good := VAPIDConfig{
		PrivateKey: priv,
		PublicKey:  pub,
		Subject:    "mailto:webmaster@example.com",
		KeyID:      "key-1",
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("good config rejected: %v", err)
	}

	// Subject formats.
	subjects := map[string]bool{
		"":                       false,
		"webmaster@example.com":  false, // missing mailto:
		"mailto:":                false, // missing addr
		"mailto:webmaster@x.com": true,
		"https://example.com":    true,
		"http://example.com":     false, // not allowed by RFC 8292
		"https://":               false,
	}
	for s, ok := range subjects {
		cfg := good
		cfg.Subject = s
		err := cfg.Validate()
		if ok && err != nil {
			t.Fatalf("subject %q rejected: %v", s, err)
		}
		if !ok && err == nil {
			t.Fatalf("subject %q accepted, should reject", s)
		}
	}

	// Bad private key.
	bad := good
	bad.PrivateKey = base64.RawURLEncoding.EncodeToString([]byte("short"))
	if err := bad.Validate(); err == nil {
		t.Fatal("short private key accepted")
	}

	// Bad public key.
	bad = good
	rawPoint := make([]byte, 65)
	rawPoint[0] = 4
	bad.PublicKey = base64.RawURLEncoding.EncodeToString(rawPoint)
	if err := bad.Validate(); err == nil {
		t.Fatal("off-curve public key accepted")
	}
}

func TestVAPIDConfig_ValidateRejectsInvalidKeyPairs(t *testing.T) {
	priv, pub := mustGenerate(t)
	otherPriv, otherPub := mustGenerate(t)
	if priv == otherPriv || pub == otherPub {
		t.Fatal("GenerateVAPIDKeys returned duplicate keypairs")
	}

	good := VAPIDConfig{
		PrivateKey: priv,
		PublicKey:  pub,
		Subject:    "mailto:webmaster@example.com",
		KeyID:      "key-1",
	}

	mismatch := good
	mismatch.PublicKey = otherPub
	if err := mismatch.Validate(); err == nil {
		t.Fatal("mismatched public key accepted")
	}

	zeroScalar := good
	zeroScalar.PrivateKey = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if err := zeroScalar.Validate(); err == nil {
		t.Fatal("zero private scalar accepted")
	}

	curveOrder := good
	curveOrder.PrivateKey = base64.RawURLEncoding.EncodeToString(
		mustHexScalar(t, "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551"),
	)
	if err := curveOrder.Validate(); err == nil {
		t.Fatal("curve-order private scalar accepted")
	}

	tooLarge := good
	tooLarge.PrivateKey = base64.RawURLEncoding.EncodeToString(
		mustHexScalar(t, "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632552"),
	)
	if err := tooLarge.Validate(); err == nil {
		t.Fatal("out-of-range private scalar accepted")
	}
}

func mustHexScalar(t *testing.T, raw string) []byte {
	t.Helper()
	out, err := hex.DecodeString(raw)
	if err != nil {
		t.Fatalf("decode scalar: %v", err)
	}
	return out
}

func TestVAPIDConfig_NotConfiguredError(t *testing.T) {
	cfg := VAPIDConfig{}
	err := cfg.Validate()
	if !errors.Is(err, ErrVAPIDNotConfigured) {
		t.Fatalf("expected ErrVAPIDNotConfigured, got %v", err)
	}
}

func TestPublicKeyHandler_ReturnsKey(t *testing.T) {
	priv, pub := mustGenerate(t)
	h := PublicKeyHandler(VAPIDConfig{
		PrivateKey: priv,
		PublicKey:  pub,
		Subject:    "mailto:a@b",
		KeyID:      "key-1",
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/api/push/public-key", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "private, max-age=300" {
		t.Fatalf("missing private cache header: %q", rec.Header().Get("Cache-Control"))
	}
	var body PublicKeyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.PublicKey != pub {
		t.Fatalf("wrong key: %q vs %q", body.PublicKey, pub)
	}
	if body.KeyID != "key-1" {
		t.Fatalf("wrong key id: %q", body.KeyID)
	}
}

func TestPublicKeyHandler_NotConfigured(t *testing.T) {
	h := PublicKeyHandler(VAPIDConfig{})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/api/push/public-key", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing no-store cache header: %q", rec.Header().Get("Cache-Control"))
	}
	if !strings.Contains(rec.Body.String(), pushUnavailableError) {
		t.Fatalf("missing error message: %q", rec.Body.String())
	}
}

func TestPublicKeyHandler_InvalidConfigDoesNotLeakKeyMaterial(t *testing.T) {
	priv, pub := mustGenerate(t)
	_, otherPub := mustGenerate(t)
	h := PublicKeyHandler(VAPIDConfig{
		PrivateKey: priv,
		PublicKey:  otherPub,
		Subject:    "mailto:a@b",
		KeyID:      "bad-key-id",
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/api/push/public-key", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing no-store cache header: %q", rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	for _, sensitive := range []string{priv, pub, otherPub, "bad-key-id"} {
		if strings.Contains(body, sensitive) {
			t.Fatalf("503 body leaked key material %q in %q", sensitive, body)
		}
	}
	if !strings.Contains(body, pushUnavailableError) {
		t.Fatalf("missing error message: %q", body)
	}
}
