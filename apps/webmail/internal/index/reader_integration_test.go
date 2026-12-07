//go:build integration

package index

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

func TestPGStore_RecipientLookup_EmptyQueryRanksByHitCount(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	seedRecipient(t, pool, fx.accountID, "rare@example.org", "Rare", 1, time.Now().Add(-72*time.Hour))
	seedRecipient(t, pool, fx.accountID, "top@example.org", "Top Hit", 12, time.Now().Add(-1*time.Hour))
	seedRecipient(t, pool, fx.accountID, "mid@example.org", "Mid", 5, time.Now().Add(-24*time.Hour))

	store := NewPGStore(pool)
	hits, err := store.RecipientLookup(ctx, fx.accountID, "", 10)
	require.NoError(t, err)
	require.Len(t, hits, 3)
	require.Equal(t, "top@example.org", hits[0].EmailLower)
	require.EqualValues(t, 12, hits[0].HitCount)
	require.Equal(t, "mid@example.org", hits[1].EmailLower)
	require.Equal(t, "rare@example.org", hits[2].EmailLower)
}

func TestPGStore_RecipientLookup_SubstringMatch(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	seedRecipient(t, pool, fx.accountID, "annita@example.org", "Annita", 4, time.Now())
	seedRecipient(t, pool, fx.accountID, "joann@example.org", "Joann", 3, time.Now())
	seedRecipient(t, pool, fx.accountID, "noisy@elsewhere.org", "Mr Noise", 9, time.Now())

	store := NewPGStore(pool)
	hits, err := store.RecipientLookup(ctx, fx.accountID, "ann", 10)
	require.NoError(t, err)
	require.Len(t, hits, 2)
	got := []string{hits[0].EmailLower, hits[1].EmailLower}
	require.ElementsMatch(t, []string{"annita@example.org", "joann@example.org"}, got)
}

func TestPGStore_RecipientLookup_ShortQueryUsesPrefixMatch(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	seedRecipient(t, pool, fx.accountID, "annita@example.org", "Annita", 4, time.Now())
	seedRecipient(t, pool, fx.accountID, "joann@example.org", "Joann", 3, time.Now())

	store := NewPGStore(pool)
	hits, err := store.RecipientLookup(ctx, fx.accountID, "an", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "annita@example.org", hits[0].EmailLower)
}

func TestPGStore_RecipientLookup_UnknownAccountReturnsEmpty(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	store := NewPGStore(pool)
	ctx := context.Background()
	hits, err := store.RecipientLookup(ctx, uuid.New(), "ann", 10)
	require.NoError(t, err)
	require.Empty(t, hits)
}

func TestPGStore_RecipientLookup_LimitClamped(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		seedRecipient(t, pool, fx.accountID, "user"+uuid.NewString()[:4]+"@example.org", "User", int64(10-i), time.Now())
	}
	store := NewPGStore(pool)
	hits, err := store.RecipientLookup(ctx, fx.accountID, "", 2)
	require.NoError(t, err)
	require.Len(t, hits, 2)
}

func TestPGStore_ContactQuery_TrigramOnFormattedName(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	seedContact(t, pool, fx.accountID, "contacts", "alice.vcf", "alice-uid", "Alice Example", "alice@example.org",
		[]string{"alice@example.org"})
	seedContact(t, pool, fx.accountID, "contacts", "bob.vcf", "bob-uid", "Bob Other", "bob@example.org",
		[]string{"bob@example.org"})

	store := NewPGStore(pool)
	hits, err := store.ContactQuery(ctx, fx.accountID, "ALI", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "Alice Example", hits[0].FormattedName)
}

func TestPGStore_ContactQuery_SubstringOnPrimaryEmail(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	seedContact(t, pool, fx.accountID, "contacts", "fin.vcf", "fin-uid", "Fin Display", "finance@example.org",
		[]string{"finance@example.org"})
	seedContact(t, pool, fx.accountID, "contacts", "bob.vcf", "bob-uid", "Bob Other", "bob@example.org",
		[]string{"bob@example.org"})

	store := NewPGStore(pool)
	hits, err := store.ContactQuery(ctx, fx.accountID, "finan", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "finance@example.org", hits[0].PrimaryEmail)
}

func TestPGStore_ContactQuery_ShortQueryUsesPrefixMatch(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	seedContact(t, pool, fx.accountID, "contacts", "annita.vcf", "annita-uid", "Annita", "annita@example.org",
		[]string{"annita@example.org"})
	seedContact(t, pool, fx.accountID, "contacts", "joann.vcf", "joann-uid", "Joann", "joann@example.org",
		[]string{"joann@example.org"})

	store := NewPGStore(pool)
	hits, err := store.ContactQuery(ctx, fx.accountID, "an", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "annita-uid", hits[0].UID)
}

func TestPGStore_ContactQuery_JSONBEmailsArrayMatch(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	// The primary email does not match; only the secondary in emails_lower does.
	seedContact(t, pool, fx.accountID, "contacts", "alice.vcf", "alice-uid", "Alice", "primary@example.org",
		[]string{"primary@example.org", "secret-handle@example.org"})
	seedContact(t, pool, fx.accountID, "contacts", "bob.vcf", "bob-uid", "Bob", "bob@example.org",
		[]string{"bob@example.org"})

	store := NewPGStore(pool)
	hits, err := store.ContactQuery(ctx, fx.accountID, "secret-handle", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, "alice-uid", hits[0].UID)
	require.Contains(t, hits[0].EmailsLower, "secret-handle@example.org")
}

func TestPGStore_ContactQuery_LimitHonoured(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	fx := seedIndexAccount(t, pool)
	t.Cleanup(func() { cleanupIndexAccount(t, pool, fx) })
	ctx := context.Background()

	for i := 0; i < 4; i++ {
		seedContact(t, pool, fx.accountID, "contacts",
			"r"+uuid.NewString()[:6]+".vcf", uuid.NewString(),
			"Match Me", "match-me@example.org", []string{"match-me@example.org"})
	}
	store := NewPGStore(pool)
	hits, err := store.ContactQuery(ctx, fx.accountID, "match", 2)
	require.NoError(t, err)
	require.Len(t, hits, 2)
}

// indexFixture is the panel-side test fixture for the index reader.
// accountID is the email_accounts.id the projection tables key on
// (the FK target). The intermediate users/accounts/domains rows
// satisfy the email_accounts FK chain; cleanup unwinds them in
// reverse order.
type indexFixture struct {
	userID         uuid.UUID
	billingAccount uuid.UUID
	domainID       uuid.UUID
	accountID      uuid.UUID // email_accounts.id, the index FK
}

func seedIndexAccount(t *testing.T, pool *pgxpool.Pool) indexFixture {
	t.Helper()
	ctx := context.Background()
	fx := indexFixture{
		userID:         uuid.New(),
		billingAccount: uuid.New(),
		domainID:       uuid.New(),
		accountID:      uuid.New(),
	}
	suffix := fx.userID.String()[:8]
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, email, username, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		fx.userID, "index-test-"+suffix+"@example.com", "index-test-"+suffix,
	); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO accounts (id, user_id, reseller_id)
		VALUES ($1, $2, $2)`, fx.billingAccount, fx.userID); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO domains (id, account_id, name)
		VALUES ($1, $2, $3)`, fx.domainID, fx.billingAccount, "index-test-"+suffix+".example.com"); err != nil {
		t.Fatalf("seed domains: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash)
		VALUES ($1, $2, $3, $4, 'x')`,
		fx.accountID, fx.billingAccount, fx.domainID, "user-"+suffix); err != nil {
		t.Fatalf("seed email_accounts: %v", err)
	}
	return fx
}

func cleanupIndexAccount(t *testing.T, pool *pgxpool.Pool, fx indexFixture) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM webmail_contact_index WHERE account_id=$1`, fx.accountID); err != nil {
		t.Errorf("cleanup webmail_contact_index: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM webmail_recipient_index WHERE account_id=$1`, fx.accountID); err != nil {
		t.Errorf("cleanup webmail_recipient_index: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM webmail_index_seq WHERE account_id=$1`, fx.accountID); err != nil {
		t.Errorf("cleanup webmail_index_seq: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM email_accounts WHERE id=$1`, fx.accountID); err != nil {
		t.Errorf("cleanup email_accounts: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM domains WHERE id=$1`, fx.domainID); err != nil {
		t.Errorf("cleanup domains: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM accounts WHERE id=$1`, fx.billingAccount); err != nil {
		t.Errorf("cleanup accounts: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, fx.userID); err != nil {
		t.Errorf("cleanup users: %v", err)
	}
}

func seedRecipient(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID, email, display string, hits int64, lastSeen time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO webmail_recipient_index (account_id, email_lower, display_name, hit_count, last_seen_at)
		VALUES ($1,$2,$3,$4,$5)`,
		accountID, email, display, hits, lastSeen,
	); err != nil {
		t.Fatalf("seed recipient %q: %v", email, err)
	}
}

func seedContact(t *testing.T, pool *pgxpool.Pool, accountID uuid.UUID, slug, resource, uid, fn, primary string, emails []string) {
	t.Helper()
	emailsJSON, err := encodeEmailsLower(emails)
	require.NoError(t, err)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO webmail_contact_index
		    (account_id, addressbook_slug, resource_name, uid, etag,
		     formatted_name, primary_email, emails_lower, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb, now())`,
		accountID, slug, resource, uid, `"test-etag-`+uid+`"`,
		fn, primary, emailsJSON,
	); err != nil {
		t.Fatalf("seed contact %q: %v", resource, err)
	}
}
