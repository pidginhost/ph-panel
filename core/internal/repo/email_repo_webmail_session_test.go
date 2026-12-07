package repo_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// A webmail session stores the mailbox password it logged in with.
// Every write that changes that password or takes the mailbox out of
// service must end the mailbox's sessions; other edits must not.
func TestEmailAccountWritesEndWebmailSessions(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	ctx := t.Context()
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "wm-session-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(ctx, domain))
	emails := repo.NewEmailAccountRepo(db)

	cases := []struct {
		name      string
		write     func(e *models.EmailAccount) error
		wantEnded bool
	}{
		{"password reset", func(e *models.EmailAccount) error {
			return emails.UpdatePassword(ctx, e.ID, "new-test-hash")
		}, true},
		{"login suspended", func(e *models.EmailAccount) error {
			return emails.UpdateSuspension(ctx, e.ID, models.MailboxSuspension{Login: true})
		}, true},
		{"incoming and outgoing suspended", func(e *models.EmailAccount) error {
			return emails.UpdateSuspension(ctx, e.ID, models.MailboxSuspension{Incoming: true, Outgoing: true})
		}, false},
		{"delete", func(e *models.EmailAccount) error {
			return emails.Delete(ctx, e.ID)
		}, true},
		{"same password hash", func(e *models.EmailAccount) error {
			return emails.UpdatePassword(ctx, e.ID, e.PasswordHash)
		}, false},
		{"quota change", func(e *models.EmailAccount) error {
			e.QuotaMB = 512
			return emails.Update(ctx, e)
		}, false},
		{"filters", func(e *models.EmailAccount) error {
			return emails.UpdateFilters(ctx, e.ID, []models.EmailFilter{})
		}, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &models.EmailAccount{
				AccountID:    accountID,
				DomainID:     domain.ID,
				LocalPart:    "box" + string(rune('a'+i)),
				PasswordHash: "test-hash",
				QuotaMB:      250,
				Status:       models.EmailStatusActive,
			}
			require.NoError(t, emails.Create(ctx, e))
			insertWebmailSession(t, db, e.ID)
			var before, after uuid.UUID
			require.NoError(t, db.QueryRowContext(ctx,
				`SELECT webmail_auth_version FROM email_accounts WHERE id=$1`, e.ID).Scan(&before))

			require.NoError(t, tc.write(e))
			require.NoError(t, db.QueryRowContext(ctx,
				`SELECT webmail_auth_version FROM email_accounts WHERE id=$1`, e.ID).Scan(&after))

			var n int
			require.NoError(t, db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM webmail_session WHERE email_account_id = $1`, e.ID).Scan(&n))
			if tc.wantEnded {
				require.Zero(t, n, "webmail session survived %s", tc.name)
				require.NotEqual(t, before, after, "pending login survived %s", tc.name)
			} else {
				require.Equal(t, 1, n, "%s ended the webmail session", tc.name)
				require.Equal(t, before, after, "%s revoked a pending login", tc.name)
			}
		})
	}
}

func insertWebmailSession(t *testing.T, db *sql.DB, emailID uuid.UUID) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO webmail_session (
			id, email_account_id, owner_email, csrf_token, imap_password_enc, ip, expires_at)
		VALUES ($1, $2, 'user@example.test', 'csrf', '\x01'::bytea, '127.0.0.1', $3)`,
		uuid.New(), emailID, time.Now().Add(time.Hour))
	require.NoError(t, err)
}

func TestEmailAccountUpdateSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDomainRepoAccount(t, db)
	defer cleanup()
	ctx := t.Context()
	domain := &models.Domain{
		AccountID:    accountID,
		Name:         "suspension-" + uuid.NewString()[:8] + ".test",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(ctx, domain))
	emails := repo.NewEmailAccountRepo(db)
	e := &models.EmailAccount{
		AccountID: accountID, DomainID: domain.ID, LocalPart: "info",
		PasswordHash: "test-hash", QuotaMB: 250, Status: models.EmailStatusActive,
	}
	require.NoError(t, emails.Create(ctx, e))

	got, err := emails.FindByID(ctx, e.ID)
	require.NoError(t, err)
	require.Equal(t, models.MailboxSuspension{}, got.Suspension(), "a new mailbox is in full service")

	want := models.MailboxSuspension{Login: true, Outgoing: true}
	require.NoError(t, emails.UpdateSuspension(ctx, e.ID, want))
	got, err = emails.FindByID(ctx, e.ID)
	require.NoError(t, err)
	require.Equal(t, want, got.Suspension())
	require.Equal(t, models.EmailStatusActive, got.Status, "suspension is not a status")

	listed, err := emails.ListByDomain(ctx, domain.ID)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, want, listed[0].Suspension())

	require.NoError(t, emails.UpdateSuspension(ctx, e.ID, models.MailboxSuspension{}))
	got, err = emails.FindByID(ctx, e.ID)
	require.NoError(t, err)
	require.Equal(t, models.MailboxSuspension{}, got.Suspension())

	require.NoError(t, emails.Delete(ctx, e.ID))
	require.ErrorIs(t, emails.UpdateSuspension(ctx, e.ID, want), sql.ErrNoRows)

	// A mailbox can be created suspended, as orphan adoption does for one
	// the node already suspends.
	adopted := &models.EmailAccount{
		AccountID: accountID, DomainID: domain.ID, LocalPart: "adopted",
		PasswordHash: "test-hash", QuotaMB: 250, Status: models.EmailStatusActive,
		IncomingSuspended: true,
	}
	require.NoError(t, emails.Create(ctx, adopted))
	got, err = emails.FindByID(ctx, adopted.ID)
	require.NoError(t, err)
	require.Equal(t, models.MailboxSuspension{Incoming: true}, got.Suspension())
}

// Mailbox suspension is the three flags alone: the enum no longer has a
// status a mailbox can sit in other than active or deleted.
func TestEmailStatusHasNoSuspendedValue(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	var values []string
	rows, err := db.QueryContext(t.Context(), `SELECT unnest(enum_range(NULL::email_status))::text`)
	require.NoError(t, err)
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var v string
		require.NoError(t, rows.Scan(&v))
		values = append(values, v)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{models.EmailStatusActive, models.EmailStatusDeleted}, values)
}
