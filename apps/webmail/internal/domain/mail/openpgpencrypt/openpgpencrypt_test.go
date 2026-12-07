package openpgpencrypt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	openpgp "github.com/ProtonMail/go-crypto/openpgp/v2"
	"github.com/google/uuid"

	pgpdom "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/openpgp"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

const rawMessage = "From: me@example.com\r\n" +
	"To: bob@example.com\r\n" +
	"Subject: hi\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"\r\n" +
	"hello\r\n"

type fakeRing struct {
	entries []pgpdom.RingEntry
	err     error
}

func (f fakeRing) RingList(_ context.Context, _ uuid.UUID) ([]pgpdom.RingEntry, error) {
	return f.entries, f.err
}

func newEntity(t *testing.T, email string) *openpgp.Entity {
	t.Helper()
	e, err := openpgp.NewEntity("T", "", email, nil)
	if err != nil {
		t.Fatalf("NewEntity: %v", err)
	}
	return e
}

func armorPub(t *testing.T, email string) string {
	t.Helper()
	return armorEntity(t, newEntity(t, email))
}

func armorEntity(t *testing.T, e *openpgp.Entity) string {
	t.Helper()
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatalf("armor: %v", err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatalf("serialize: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close armor: %v", err)
	}
	return buf.String()
}

func decryptPayload(t *testing.T, out []byte, e *openpgp.Entity) []byte {
	t.Helper()
	const begin = "-----BEGIN PGP MESSAGE-----"
	const end = "-----END PGP MESSAGE-----"
	s := string(out)
	i := strings.Index(s, begin)
	j := strings.Index(s, end)
	if i < 0 || j < 0 {
		t.Fatalf("no PGP MESSAGE block in output:\n%s", s)
	}
	block := s[i : j+len(end)]
	dec, err := armor.Decode(strings.NewReader(block))
	if err != nil {
		t.Fatalf("armor decode: %v", err)
	}
	md, err := openpgp.ReadMessage(dec.Body, openpgp.EntityList{e}, nil, nil)
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	plain, err := io.ReadAll(md.UnverifiedBody)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return plain
}

func trustedEntry(t *testing.T, email string) pgpdom.RingEntry {
	return pgpdom.RingEntry{
		ID:                  uuid.New(),
		RecipientEmailLower: strings.ToLower(email),
		PubkeyArmored:       armorPub(t, email),
		TrustState:          pgpdom.TrustTrusted,
	}
}

func trustedEntityEntry(t *testing.T, email string, e *openpgp.Entity) pgpdom.RingEntry {
	return pgpdom.RingEntry{
		ID:                  uuid.New(),
		RecipientEmailLower: strings.ToLower(email),
		PubkeyArmored:       armorEntity(t, e),
		TrustState:          pgpdom.TrustTrusted,
	}
}

func TestEncryptForRecipients_AllTrusted(t *testing.T) {
	ring := fakeRing{entries: []pgpdom.RingEntry{trustedEntry(t, "bob@example.com")}}
	enc := New(ring)
	out, err := enc.EncryptForRecipients(context.Background(), uuid.New(),
		[]string{"bob@example.com"}, []byte(rawMessage))
	if err != nil {
		t.Fatalf("EncryptForRecipients: %v", err)
	}
	if !strings.Contains(string(out), "multipart/encrypted") {
		t.Error("output is not multipart/encrypted")
	}
	if strings.Contains(string(out), "hello") {
		t.Error("plaintext leaked")
	}
}

func TestEncryptForRecipients_EncryptsToEveryTrustedKeyForRecipient(t *testing.T) {
	first := newEntity(t, "bob@example.com")
	second := newEntity(t, "bob@example.com")
	ring := fakeRing{entries: []pgpdom.RingEntry{
		trustedEntityEntry(t, "bob@example.com", first),
		trustedEntityEntry(t, "bob@example.com", second),
	}}
	enc := New(ring)
	out, err := enc.EncryptForRecipients(context.Background(), uuid.New(),
		[]string{"bob@example.com"}, []byte(rawMessage))
	if err != nil {
		t.Fatalf("EncryptForRecipients: %v", err)
	}
	for name, entity := range map[string]*openpgp.Entity{"first": first, "second": second} {
		plain := string(decryptPayload(t, out, entity))
		if !strings.Contains(plain, "hello") {
			t.Fatalf("%s trusted key could not decrypt the message: %q", name, plain)
		}
	}
}

func TestEncryptForRecipients_RFCAddressForms(t *testing.T) {
	ring := fakeRing{entries: []pgpdom.RingEntry{trustedEntry(t, "bob@example.com")}}
	enc := New(ring)
	// Display-name and comment forms must both resolve to the bare address
	// the ring stores (RFC 5322 mailbox parsing, not naive slicing).
	for _, form := range []string{
		"Bob Jones <Bob@Example.com>",
		"bob@example.com (Bob Jones)",
	} {
		if _, err := enc.EncryptForRecipients(context.Background(), uuid.New(),
			[]string{form}, []byte(rawMessage)); err != nil {
			t.Errorf("recipient %q should match the ring: %v", form, err)
		}
	}
}

func TestEncryptForRecipients_MissingKeyFailsClosed(t *testing.T) {
	ring := fakeRing{entries: []pgpdom.RingEntry{trustedEntry(t, "bob@example.com")}}
	enc := New(ring)
	_, err := enc.EncryptForRecipients(context.Background(), uuid.New(),
		[]string{"bob@example.com", "carol@example.com"}, []byte(rawMessage))
	if !errors.Is(err, methods.ErrOpenpgpNoRecipientKey) {
		t.Fatalf("want ErrOpenpgpNoRecipientKey, got %v", err)
	}
}

func TestEncryptForRecipients_SkipsUntrustedAndRevoked(t *testing.T) {
	untrusted := trustedEntry(t, "bob@example.com")
	untrusted.TrustState = pgpdom.TrustUntrusted

	revokedAt := time.Now()
	revoked := trustedEntry(t, "bob@example.com")
	revoked.RevokedAt = &revokedAt

	for name, entry := range map[string]pgpdom.RingEntry{
		"untrusted": untrusted,
		"revoked":   revoked,
	} {
		enc := New(fakeRing{entries: []pgpdom.RingEntry{entry}})
		_, err := enc.EncryptForRecipients(context.Background(), uuid.New(),
			[]string{"bob@example.com"}, []byte(rawMessage))
		if !errors.Is(err, methods.ErrOpenpgpNoRecipientKey) {
			t.Errorf("%s key: want ErrOpenpgpNoRecipientKey, got %v", name, err)
		}
	}
}

func TestEncryptForRecipients_NoRecipients(t *testing.T) {
	enc := New(fakeRing{})
	_, err := enc.EncryptForRecipients(context.Background(), uuid.New(),
		nil, []byte(rawMessage))
	if !errors.Is(err, methods.ErrOpenpgpNoRecipientKey) {
		t.Fatalf("want ErrOpenpgpNoRecipientKey, got %v", err)
	}
}
