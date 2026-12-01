package openpgp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/mail"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// Service is the panel-side Openpgp/* business logic. The service
// validates wire-shape ciphertext + KDF parameters against the
// migration's CHECK constraints before any SQL dispatch so the SPA
// gets a clear error when wrapping parameters drift.
type Service struct{ repo *Repo }

// NewService builds a Service bound to repo.
func NewService(repo *Repo) (*Service, error) {
	if repo == nil {
		return nil, errors.New("openpgp: repo is nil")
	}
	return &Service{repo: repo}, nil
}

// --- Key flow -----------------------------------------------------------

// KeyUploadInput is the per-Upload payload from the SPA.
type KeyUploadInput struct {
	EmailAccountID       uuid.UUID
	KeyID                string
	FingerprintHex       string
	PubkeyArmored        string
	PrivateKeyCiphertext []byte
	PrivateKeyNonce      []byte
	KDFParams            map[string]any
}

// KeyUpload validates and persists one private-key row.
func (s *Service) KeyUpload(ctx context.Context, in KeyUploadInput) (Key, error) {
	if in.EmailAccountID == uuid.Nil {
		return Key{}, ErrInvalidAccountID
	}
	if !validFingerprint(in.FingerprintHex) {
		return Key{}, ErrInvalidFingerprint
	}
	if !validKeyID(in.KeyID) {
		return Key{}, ErrInvalidKeyID
	}
	if len(in.PrivateKeyNonce) != 12 {
		return Key{}, ErrInvalidNonce
	}
	if len(in.PubkeyArmored) < 64 || len(in.PubkeyArmored) > 65536 {
		return Key{}, ErrInvalidPubkey
	}
	if len(in.PrivateKeyCiphertext) < 64 || len(in.PrivateKeyCiphertext) > 524288 {
		return Key{}, ErrInvalidCiphertext
	}
	if err := validateKDFParams(in.KDFParams); err != nil {
		return Key{}, err
	}
	row := Key{
		EmailAccountID:       in.EmailAccountID,
		KeyID:                strings.TrimSpace(in.KeyID),
		FingerprintHex:       strings.ToLower(strings.TrimSpace(in.FingerprintHex)),
		PubkeyArmored:        in.PubkeyArmored,
		PrivateKeyCiphertext: in.PrivateKeyCiphertext,
		PrivateKeyNonce:      in.PrivateKeyNonce,
		KDFName:              "argon2id",
		KDFParams:            in.KDFParams,
	}
	return s.repo.KeyCreate(ctx, row)
}

// KeyList returns every key (revoked included) for one mailbox.
func (s *Service) KeyList(ctx context.Context, accountID uuid.UUID) ([]Key, error) {
	if accountID == uuid.Nil {
		return nil, ErrInvalidAccountID
	}
	return s.repo.KeyList(ctx, accountID)
}

// KeyDelete revokes one key row.
func (s *Service) KeyDelete(ctx context.Context, accountID, id uuid.UUID) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	if id == uuid.Nil {
		return ErrInvalidKeyRowID
	}
	return s.repo.KeyRevoke(ctx, accountID, id)
}

// --- Ring flow ----------------------------------------------------------

// RingImportInput is the per-Import payload.
type RingImportInput struct {
	EmailAccountID uuid.UUID
	RecipientEmail string
	FingerprintHex string
	KeyID          string
	PubkeyArmored  string
	TrustState     TrustState
}

// RingImport validates and persists one trust-ring entry.
func (s *Service) RingImport(ctx context.Context, in RingImportInput) (RingEntry, error) {
	if in.EmailAccountID == uuid.Nil {
		return RingEntry{}, ErrInvalidAccountID
	}
	recipientEmail, ok := normalizeRecipientEmail(in.RecipientEmail)
	if !ok {
		return RingEntry{}, ErrInvalidEmail
	}
	if !validFingerprint(in.FingerprintHex) {
		return RingEntry{}, ErrInvalidFingerprint
	}
	if !validKeyID(in.KeyID) {
		return RingEntry{}, ErrInvalidKeyID
	}
	if len(in.PubkeyArmored) < 64 || len(in.PubkeyArmored) > 65536 {
		return RingEntry{}, ErrInvalidPubkey
	}
	state := in.TrustState
	if state == "" {
		state = TrustTrusted
	}
	if !state.IsValid() {
		return RingEntry{}, ErrInvalidTrustState
	}
	row := RingEntry{
		EmailAccountID:      in.EmailAccountID,
		RecipientEmailLower: recipientEmail,
		FingerprintHex:      strings.ToLower(strings.TrimSpace(in.FingerprintHex)),
		KeyID:               strings.TrimSpace(in.KeyID),
		PubkeyArmored:       in.PubkeyArmored,
		TrustState:          state,
	}
	return s.repo.RingCreate(ctx, row)
}

// RingList returns every trust-ring row for one mailbox.
func (s *Service) RingList(ctx context.Context, accountID uuid.UUID) ([]RingEntry, error) {
	if accountID == uuid.Nil {
		return nil, ErrInvalidAccountID
	}
	return s.repo.RingList(ctx, accountID)
}

// RingDelete marks one trust-ring row revoked.
func (s *Service) RingDelete(ctx context.Context, accountID, id uuid.UUID) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	if id == uuid.Nil {
		return ErrInvalidKeyRowID
	}
	return s.repo.RingDelete(ctx, accountID, id)
}

// --- Wire projection ----------------------------------------------------

// ToWire projects k to the SPA-facing JSON shape.
func (k Key) ToWire() KeyWire {
	return KeyWire{
		ID:                   k.ID,
		KeyID:                k.KeyID,
		FingerprintHex:       k.FingerprintHex,
		PubkeyArmored:        k.PubkeyArmored,
		PrivateKeyCiphertext: base64.StdEncoding.EncodeToString(k.PrivateKeyCiphertext),
		PrivateKeyNonce:      base64.StdEncoding.EncodeToString(k.PrivateKeyNonce),
		KDFName:              k.KDFName,
		KDFParams:            k.KDFParams,
		CreatedAt:            k.CreatedAt,
		RevokedAt:            k.RevokedAt,
	}
}

// ToWire projects e to the SPA-facing JSON shape.
func (e RingEntry) ToWire() RingEntryWire {
	return RingEntryWire{
		ID:             e.ID,
		RecipientEmail: e.RecipientEmailLower,
		FingerprintHex: e.FingerprintHex,
		KeyID:          e.KeyID,
		PubkeyArmored:  e.PubkeyArmored,
		TrustState:     e.TrustState,
		CreatedAt:      e.CreatedAt,
		RevokedAt:      e.RevokedAt,
	}
}

// --- Validation helpers --------------------------------------------------

var (
	fingerprintRE = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	keyIDRE       = regexp.MustCompile(`^[0-9A-Fa-f]{8,16}$`)
	saltB64URLRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{22,256}={0,2}$`)
)

func validFingerprint(s string) bool {
	return fingerprintRE.MatchString(strings.ToLower(strings.TrimSpace(s)))
}

func validKeyID(s string) bool {
	return keyIDRE.MatchString(strings.TrimSpace(s))
}

func normalizeRecipientEmail(s string) (string, bool) {
	addr := strings.ToLower(strings.TrimSpace(s))
	if addr == "" || strings.ContainsAny(addr, "\r\n\x00") {
		return "", false
	}
	if len(addr) < 3 || len(addr) > 320 {
		return "", false
	}
	parsed, err := mail.ParseAddress(addr)
	if err != nil || parsed.Name != "" || parsed.Address != addr {
		return "", false
	}
	return addr, true
}

func validateKDFParams(p map[string]any) error {
	if p == nil {
		return ErrInvalidKDFParams
	}
	required := map[string]struct{}{
		"salt_b64url": {},
		"memory_kib":  {},
		"iterations":  {},
		"parallelism": {},
		"version":     {},
	}
	if len(p) != len(required) {
		return ErrInvalidKDFParams
	}
	for k := range p {
		if _, ok := required[k]; !ok {
			return ErrInvalidKDFParams
		}
	}
	for k := range required {
		if _, ok := p[k]; !ok {
			return ErrInvalidKDFParams
		}
	}
	salt, ok := p["salt_b64url"].(string)
	if !ok || !saltB64URLRE.MatchString(salt) || len(salt) < 22 || len(salt) > 258 {
		return ErrInvalidKDFParams
	}
	if !numInRange(p["memory_kib"], 65536, 1048576) {
		return ErrInvalidKDFParams
	}
	if !numInRange(p["iterations"], 3, 16) {
		return ErrInvalidKDFParams
	}
	if !numInRange(p["parallelism"], 1, 8) {
		return ErrInvalidKDFParams
	}
	if !numInRange(p["version"], 19, 19) {
		return ErrInvalidKDFParams
	}
	return nil
}

func numInRange(v any, min, max int) bool {
	min64 := int64(min)
	max64 := int64(max)
	switch n := v.(type) {
	case int:
		return n >= min && n <= max
	case int32:
		return int64(n) >= min64 && int64(n) <= max64
	case int64:
		return n >= min64 && n <= max64
	case float32:
		f := float64(n)
		return math.Trunc(f) == f && f >= float64(min) && f <= float64(max)
	case float64:
		return math.Trunc(n) == n && n >= float64(min) && n <= float64(max)
	case json.Number:
		i, err := n.Int64()
		return err == nil && i >= min64 && i <= max64
	default:
		return false
	}
}
