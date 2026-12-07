// Package openpgpencrypt is the production OpenpgpEncryptor: it resolves
// recipients' trusted public keys from the sender's OpenPGP ring and
// rewrites a built MIME message into an RFC 3156 multipart/encrypted
// message via the pgpmime package. It fails closed when any recipient
// lacks a trusted, non-revoked key so an encrypt-requested message never
// goes out in the clear or with a silently dropped recipient.
package openpgpencrypt

import (
	"context"
	"net/mail"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail/pgpmime"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/openpgp"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

// RingLister is the narrow surface this encryptor consumes. Production
// wires *openpgp.Service.
type RingLister interface {
	RingList(ctx context.Context, accountID uuid.UUID) ([]openpgp.RingEntry, error)
}

// Encryptor implements adapter.OpenpgpEncryptor.
type Encryptor struct {
	ring RingLister
}

// New builds an Encryptor backed by the given ring store.
func New(ring RingLister) *Encryptor {
	return &Encryptor{ring: ring}
}

// EncryptForRecipients encrypts raw to every recipient's trusted public
// key. It returns methods.ErrOpenpgpNoRecipientKey if any recipient has
// no trusted, non-revoked key in the ring.
func (e *Encryptor) EncryptForRecipients(ctx context.Context, accountID uuid.UUID, recipients []string, raw []byte) ([]byte, error) {
	// matched maps a normalized recipient address to whether a trusted
	// key was found for it.
	matched := make(map[string]bool)
	for _, r := range recipients {
		if addr := normalizeEmail(r); addr != "" {
			matched[addr] = false
		}
	}
	if len(matched) == 0 {
		return nil, methods.ErrOpenpgpNoRecipientKey
	}

	entries, err := e.ring.RingList(ctx, accountID)
	if err != nil {
		return nil, err
	}

	var pubkeys []string
	for _, en := range entries {
		if en.TrustState != openpgp.TrustTrusted || en.RevokedAt != nil {
			continue
		}
		addr := strings.ToLower(strings.TrimSpace(en.RecipientEmailLower))
		if _, ok := matched[addr]; ok {
			matched[addr] = true
			pubkeys = append(pubkeys, en.PubkeyArmored)
		}
	}

	for _, ok := range matched {
		if !ok {
			return nil, methods.ErrOpenpgpNoRecipientKey
		}
	}
	return pgpmime.EncryptMessage(raw, pubkeys)
}

// normalizeEmail extracts the bare address from an RFC 5322 mailbox and
// lowercases it, matching how ring entries store RecipientEmailLower. It
// handles display-name (`Name <addr>`) and comment (`addr (Name)`) forms
// via the stdlib parser, falling back to a trimmed lowercase of the raw
// input when the address does not parse.
func normalizeEmail(raw string) string {
	if addr, err := mail.ParseAddress(raw); err == nil {
		return strings.ToLower(strings.TrimSpace(addr.Address))
	}
	return strings.ToLower(strings.TrimSpace(raw))
}
