//go:build integration

package smime

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

// TestSignatureRepoCreateKeepsLatestVerdict re-verifies the same signed
// body under stricter rules. The stored badge must follow the newest
// verdict, or a record written as valid before a verifier fix keeps
// showing as valid forever.
func TestSignatureRepoCreateKeepsLatestVerdict(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	pool := testpostgres.OpenTestPool(t)
	repo := NewSignatureRepo(pool)
	ctx := context.Background()
	emailID := seedSignatureEmailAccount(t, pool)

	sigHash := hash256([]byte("signed body"))
	first := SignatureRecord{
		EmailAccountID:  emailID,
		Mailbox:         "mbox-inbox",
		UIDValidity:     7,
		UID:             11,
		SignerEmail:     "user@example.com",
		SignatureSHA256: sigHash,
		Status:          StatusValid,
		ReasonCode:      "ok",
		VerifiedAt:      time.Now().UTC().Add(-time.Hour),
	}
	if _, err := repo.Create(ctx, first); err != nil {
		t.Fatalf("create first: %v", err)
	}
	second := first
	second.ID = uuid.Nil
	second.Status = StatusInvalid
	second.ReasonCode = "signer_mismatch"
	second.VerifiedAt = time.Now().UTC()
	if _, err := repo.Create(ctx, second); err != nil {
		t.Fatalf("create second: %v", err)
	}

	got, ok, err := repo.Lookup(ctx, emailID, "mbox-inbox", 7, 11)
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	if got.Status != StatusInvalid || got.ReasonCode != "signer_mismatch" {
		t.Fatalf("stored verdict = %s/%s, want invalid/signer_mismatch", got.Status, got.ReasonCode)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM webmail_signature_record WHERE email_account_id = $1`, emailID).Scan(&rows); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 1 {
		t.Fatalf("re-verification added rows: %d, want 1", rows)
	}
}

func TestSignatureRepoCreateRejectsOlderVerdict(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	pool := testpostgres.OpenTestPool(t)
	repo := NewSignatureRepo(pool)
	ctx := context.Background()
	emailID := seedSignatureEmailAccount(t, pool)

	// A check started before certificate expiry can persist after a newer
	// check, for example while waiting for a connection from the pool.
	old := SignatureRecord{
		EmailAccountID: emailID, Mailbox: "mbox-inbox", UIDValidity: 7, UID: 11,
		RFC5322MessageID: "<old@example.com>", SignerEmail: "user@example.com",
		SignerSubject: "old subject", Issuer: "old issuer",
		SignerFingerprintSHA256: hash256([]byte("old cert")),
		SignatureSHA256:         hash256([]byte("signature")),
		Status:                  StatusValid, ReasonCode: "ok",
		VerifiedAt: time.Now().Truncate(time.Microsecond).Add(-time.Hour),
	}
	newest := old
	newest.RFC5322MessageID = "<new@example.com>"
	newest.SignerEmail = "alias@example.com"
	newest.SignerSubject = "new subject"
	newest.Issuer = "new issuer"
	newest.SignerFingerprintSHA256 = nil
	newest.Status = StatusExpired
	newest.ReasonCode = "expired_signer_cert"
	newest.VerifiedAt = old.VerifiedAt.Add(time.Hour)
	stored, err := repo.Create(ctx, newest)
	require.NoError(t, err)
	newest.ID = stored.ID
	require.Equal(t, newest, stored)

	// Another signature for this UID must not be returned in place of the
	// row matching the delayed write's signature hash.
	other := newest
	other.ID = uuid.Nil
	other.SignatureSHA256 = hash256([]byte("other signature"))
	other.VerifiedAt = newest.VerifiedAt.Add(time.Second)
	otherStored, err := repo.Create(ctx, other)
	require.NoError(t, err)

	got, err := repo.Create(ctx, old)
	require.NoError(t, err)
	require.Equal(t, newest, got, "Create must return the stored verdict")
	rows, err := repo.List(ctx, emailID)
	require.NoError(t, err)
	require.Equal(t, []SignatureRecord{otherStored, newest}, rows,
		"a delayed write must preserve the newer verdict and all its metadata")
}

func seedSignatureEmailAccount(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	userID, accountID, domainID, emailID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	suffix := userID.String()[:8]
	steps := []struct {
		label string
		sql   string
		args  []any
	}{
		{"users", `INSERT INTO users (id, email, username, password_hash, role) VALUES ($1, $2, $3, 'x', 'account')`,
			[]any{userID, "webmail-test-" + suffix + "@example.com", "webmail-test-" + suffix}},
		{"accounts", `INSERT INTO accounts (id, user_id, reseller_id) VALUES ($1, $2, $2)`, []any{accountID, userID}},
		{"domains", `INSERT INTO domains (id, account_id, name) VALUES ($1, $2, $3)`,
			[]any{domainID, accountID, "webmail-test-" + suffix + ".example.com"}},
		{"email_accounts", `INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash) VALUES ($1, $2, $3, $4, 'x')`,
			[]any{emailID, accountID, domainID, "user-" + suffix}},
	}
	for _, s := range steps {
		if _, err := pool.Exec(ctx, s.sql, s.args...); err != nil {
			t.Fatalf("seed %s: %v", s.label, err)
		}
	}
	t.Cleanup(func() {
		for _, c := range []struct {
			label string
			sql   string
			arg   uuid.UUID
		}{
			{"webmail_signature_record", `DELETE FROM webmail_signature_record WHERE email_account_id = $1`, emailID},
			{"email_accounts", `DELETE FROM email_accounts WHERE id = $1`, emailID},
			{"domains", `DELETE FROM domains WHERE id = $1`, domainID},
			{"accounts", `DELETE FROM accounts WHERE id = $1`, accountID},
			{"users", `DELETE FROM users WHERE id = $1`, userID},
		} {
			if _, err := pool.Exec(ctx, c.sql, c.arg); err != nil {
				t.Errorf("cleanup %s: %v", c.label, err)
			}
		}
	})
	return emailID
}
