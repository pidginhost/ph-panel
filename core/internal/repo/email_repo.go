package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ErrEmailForwarderExists is returned when a forwarder update would
// duplicate a source and destination pair already on the domain.
var ErrEmailForwarderExists = errors.New("email forwarder already exists")

type EmailAccountRepo struct {
	db DBTX
}

const emailAccountSelectColumns = `e.id, e.account_id, e.domain_id, e.local_part, e.password_hash,
	e.quota_mb, e.used_mb, e.status, e.autoresponder_enabled, e.autoresponder_subject,
	e.autoresponder_body, COALESCE(e.filters, '[]'::jsonb),
	e.login_suspended, e.incoming_suspended, e.outgoing_suspended,
	COALESCE(d.name,''), e.created_at, e.updated_at`

type emailAccountScanner interface {
	Scan(dest ...any) error
}

func NewEmailAccountRepo(db DBTX) *EmailAccountRepo {
	return &EmailAccountRepo{db: db}
}

func scanEmailAccount(scanner emailAccountScanner, e *models.EmailAccount) error {
	var filtersJSON []byte
	if err := scanner.Scan(&e.ID, &e.AccountID, &e.DomainID, &e.LocalPart,
		&e.PasswordHash, &e.QuotaMB, &e.UsedMB, &e.Status,
		&e.AutoresponderEnabled, &e.AutoresponderSubject, &e.AutoresponderBody,
		&filtersJSON, &e.LoginSuspended, &e.IncomingSuspended, &e.OutgoingSuspended,
		&e.DomainName, &e.CreatedAt, &e.UpdatedAt); err != nil {
		return err
	}
	if len(filtersJSON) == 0 {
		e.Filters = []models.EmailFilter{}
		return nil
	}
	if err := json.Unmarshal(filtersJSON, &e.Filters); err != nil {
		return fmt.Errorf("decode email filters: %w", err)
	}
	if e.Filters == nil {
		e.Filters = []models.EmailFilter{}
	}
	return nil
}

func (r *EmailAccountRepo) ListAll(ctx context.Context, limit, offset int) ([]models.EmailAccount, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM email_accounts WHERE status!='deleted'`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+emailAccountSelectColumns+`
		 FROM email_accounts e LEFT JOIN domains d ON d.id = e.domain_id
		 WHERE e.status!='deleted' ORDER BY e.local_part LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck
	var emails []models.EmailAccount
	for rows.Next() {
		var e models.EmailAccount
		if err := scanEmailAccount(rows, &e); err != nil {
			return nil, 0, err
		}
		emails = append(emails, e)
	}
	return emails, total, rows.Err()
}

func (r *EmailAccountRepo) ListByReseller(ctx context.Context, resellerID uuid.UUID, limit, offset int) ([]models.EmailAccount, int, error) {
	scope := `e.account_id IN (SELECT id FROM accounts WHERE reseller_id = $1) AND e.status != 'deleted'`
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM email_accounts e WHERE `+scope, resellerID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+emailAccountSelectColumns+`
		 FROM email_accounts e LEFT JOIN domains d ON d.id = e.domain_id
		 WHERE `+scope+` ORDER BY e.local_part LIMIT $2 OFFSET $3`,
		resellerID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck
	var emails []models.EmailAccount
	for rows.Next() {
		var e models.EmailAccount
		if err := scanEmailAccount(rows, &e); err != nil {
			return nil, 0, err
		}
		emails = append(emails, e)
	}
	return emails, total, rows.Err()
}

func (r *EmailAccountRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.EmailAccount, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+emailAccountSelectColumns+`
		 FROM email_accounts e LEFT JOIN domains d ON d.id = e.domain_id
		 WHERE e.domain_id=$1 AND e.status!='deleted' ORDER BY e.local_part`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var emails []models.EmailAccount
	for rows.Next() {
		var e models.EmailAccount
		if err := scanEmailAccount(rows, &e); err != nil {
			return nil, err
		}
		emails = append(emails, e)
	}
	return emails, rows.Err()
}

// Create inserts the mailbox only while its domain is a live domain of
// the account, and returns sql.ErrNoRows otherwise. The parent row stays
// locked until the insert commits, so domain removal either sees this
// mailbox or finishes first and prevents the insert.
func (r *EmailAccountRepo) Create(ctx context.Context, e *models.EmailAccount) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO email_accounts (account_id, domain_id, local_part, password_hash, quota_mb, status,
		     login_suspended, incoming_suspended, outgoing_suspended)
		 SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9 FROM domains
		 WHERE id=$2 AND account_id=$1 AND status!='deleted' FOR SHARE
		 RETURNING id, created_at, updated_at`,
		e.AccountID, e.DomainID, e.LocalPart, e.PasswordHash, e.QuotaMB, e.Status,
		e.LoginSuspended, e.IncomingSuspended, e.OutgoingSuspended,
	).Scan(&e.ID, &e.CreatedAt, &e.UpdatedAt)
}

func (r *EmailAccountRepo) Update(ctx context.Context, e *models.EmailAccount) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts SET quota_mb=$2, status=$3, updated_at=NOW() WHERE id=$1`,
		e.ID, e.QuotaMB, e.Status,
	)
	return err
}

// UpdateUsage rolls forward the per-mailbox used_mb column from
// the agent's mailbox-usage report. Identification is by full
// address (`local_part@domain`) because that's the vocabulary
// the agent's `doveadm quota get` returns; the panel resolves
// the row via the join with `domains`. Best-effort: an unknown
// address is a no-op rather than an error so an
// agent-reported-but-deleted-on-panel mailbox doesn't surface
// as a noisy warn on every tick.
func (r *EmailAccountRepo) UpdateUsage(ctx context.Context, address string, usedMB int) error {
	parts := splitEmailAddress(address)
	if parts.local == "" || parts.domain == "" {
		return errBadEmailAddress
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts e
		 SET used_mb = $3, updated_at = NOW()
		 FROM domains d
		 WHERE e.domain_id = d.id
		   AND d.name = $2
		   AND e.local_part = $1
		   AND e.status != 'deleted'`,
		parts.local, parts.domain, usedMB,
	)
	return err
}

// MailboxHome places a live mailbox relative to the node reporting on
// it, by the node its account is homed on. Only a live domain counts:
// a soft-deleted domain keeps its name and its mailbox rows, and the
// name may since have been re-added by another tenant. An address
// without a local part and a domain names no mailbox.
func (r *EmailAccountRepo) MailboxHome(ctx context.Context, nodeID uuid.UUID, address string) (models.ResourceHome, error) {
	parts := splitEmailAddress(address)
	if parts.local == "" || parts.domain == "" {
		return models.ResourceUnknown, nil
	}
	var owner uuid.NullUUID
	err := r.db.QueryRowContext(ctx,
		`SELECT a.node_id
		 FROM email_accounts e
		 JOIN domains d ON d.id = e.domain_id
		 JOIN accounts a ON a.id = e.account_id
		 WHERE d.name = $2 AND d.status != 'deleted'
		   AND e.local_part = $1 AND e.status != 'deleted' AND a.status != 'deleted'`,
		parts.local, parts.domain,
	).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ResourceUnknown, nil
	}
	if err != nil {
		return models.ResourceUnknown, err
	}
	return models.HomeFor(nodeID, owner), nil
}

// UpdateUsageOnNode is UpdateUsage for a figure the agent on nodeID
// reported in a mailbox_usage event. It matches the same live mailbox
// MailboxHome resolves, and only when its account is homed on nodeID;
// any other address is a no-op.
func (r *EmailAccountRepo) UpdateUsageOnNode(ctx context.Context, nodeID uuid.UUID, address string, usedMB int) error {
	parts := splitEmailAddress(address)
	if parts.local == "" || parts.domain == "" {
		return errBadEmailAddress
	}
	// The account placement and domain liveness must stay valid until
	// the mailbox write commits, including while it waits for a row lock.
	_, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts e
		 SET used_mb = $4, updated_at = NOW()
		 WHERE e.local_part = $2 AND e.status != 'deleted'
		   AND EXISTS (
		       SELECT 1 FROM accounts a, domains d
		       WHERE a.id = e.account_id AND a.node_id = $1 AND a.status != 'deleted'
		         AND d.id = e.domain_id AND d.name = $3 AND d.status != 'deleted'
		       FOR SHARE OF a, d)`,
		nodeID, parts.local, parts.domain, usedMB,
	)
	return err
}

// CountUpdatedOnNode counts live mailboxes of accounts homed on nodeID
// whose rows changed since the cutoff. This is only an activity heuristic:
// mailbox_usage reports, mailbox creation, and other edits all set updated_at.
// It cannot prove that the node delivered a usage report.
func (r *EmailAccountRepo) CountUpdatedOnNode(ctx context.Context, nodeID uuid.UUID, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM email_accounts e
		 JOIN accounts a ON a.id = e.account_id
		 JOIN domains d ON d.id = e.domain_id
		 WHERE a.node_id = $1 AND a.status != 'deleted' AND e.status != 'deleted'
		   AND d.status != 'deleted'
		   AND e.updated_at >= $2`,
		nodeID, since,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count updated mailboxes: %w", err)
	}
	return n, nil
}

type emailAddressParts struct{ local, domain string }

func splitEmailAddress(s string) emailAddressParts {
	at := -1
	for i, c := range s {
		if c == '@' {
			at = i
			break
		}
	}
	if at < 0 {
		return emailAddressParts{}
	}
	return emailAddressParts{local: s[:at], domain: s[at+1:]}
}

var errBadEmailAddress = fmt.Errorf("repo: bad email address")

func (r *EmailAccountRepo) UpdatePassword(ctx context.Context, id uuid.UUID, hash string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts SET password_hash=$2, updated_at=NOW() WHERE id=$1`, id, hash)
	return err
}

// ErrEmailQuotaBelowUsage is returned when a quota would be lower than the
// mailbox's recorded usage.
var ErrEmailQuotaBelowUsage = errors.New("email quota below mailbox usage")

// UpdateQuota sets a live mailbox's quota. The usage condition is part of
// the write, so a usage report that lands after the caller read the mailbox
// still refuses a quota below it. It returns ErrEmailQuotaBelowUsage when
// the quota is below the stored usage and sql.ErrNoRows when the mailbox
// has been deleted.
func (r *EmailAccountRepo) UpdateQuota(ctx context.Context, id uuid.UUID, quotaMB int) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts SET quota_mb=$2, updated_at=NOW()
		 WHERE id=$1 AND status!='deleted' AND used_mb <= $2`, id, quotaMB)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var used int
	err = r.db.QueryRowContext(ctx,
		`SELECT used_mb FROM email_accounts WHERE id=$1 AND status!='deleted'`, id).Scan(&used)
	if err != nil {
		return err
	}
	return ErrEmailQuotaBelowUsage
}

// UpdateSuspension replaces a live mailbox's suspension flags, and returns
// sql.ErrNoRows when the mailbox has been deleted. Turning the login
// suspension on ends the mailbox's webmail sessions and pending logins
// (trigger webmail_email_account_session_revoke).
func (r *EmailAccountRepo) UpdateSuspension(ctx context.Context, id uuid.UUID, s models.MailboxSuspension) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts
		 SET login_suspended=$2, incoming_suspended=$3, outgoing_suspended=$4, updated_at=NOW()
		 WHERE id=$1 AND status!='deleted'`,
		id, s.Login, s.Incoming, s.Outgoing)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *EmailAccountRepo) UpdateAutoresponder(ctx context.Context, id uuid.UUID, enabled bool, subject, body string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts
		 SET autoresponder_enabled=$2,
		     autoresponder_subject=$3,
		     autoresponder_body=$4,
		     updated_at=NOW()
		 WHERE id=$1`,
		id, enabled, subject, body)
	return err
}

func (r *EmailAccountRepo) UpdateFilters(ctx context.Context, id uuid.UUID, filters []models.EmailFilter) error {
	data, err := json.Marshal(filters)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE email_accounts SET filters=$2, updated_at=NOW() WHERE id=$1`,
		id, data)
	return err
}

func (r *EmailAccountRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE email_accounts SET status='deleted', updated_at=NOW() WHERE id=$1`, id)
	return err
}

func (r *EmailAccountRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.EmailAccount, error) {
	var e models.EmailAccount
	row := r.db.QueryRowContext(ctx,
		`SELECT `+emailAccountSelectColumns+`
		 FROM email_accounts e LEFT JOIN domains d ON d.id = e.domain_id
		 WHERE e.id=$1`, id,
	)
	err := scanEmailAccount(row, &e)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (r *EmailAccountRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.EmailAccount, error) {
	// password_hash is included so resync paths (NodePushService /
	// orphan adoption) can re-emit Email CREATE events with the
	// stored credential intact. Without it the agent's mail
	// provisioner writes an empty hash to /etc/phpanel/mail/passwd
	// and dovecot rejects every IMAP login with
	// AUTHENTICATIONFAILED. Mailboxes under a removed domain are left
	// out so a resync cannot bring them back.
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+emailAccountSelectColumns+`
		 FROM email_accounts e JOIN domains d ON d.id = e.domain_id
		 WHERE e.account_id=$1 AND e.status!='deleted' AND d.status!='deleted'
		 ORDER BY e.local_part`, accountID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var emails []models.EmailAccount
	for rows.Next() {
		var e models.EmailAccount
		if err := scanEmailAccount(rows, &e); err != nil {
			return nil, err
		}
		emails = append(emails, e)
	}
	return emails, rows.Err()
}

// CountByAccount counts the account's live mailboxes. A mailbox under a
// removed domain is not live, even on a row that predates removal
// cascading to mailboxes.
func (r *EmailAccountRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM email_accounts e JOIN domains d ON d.id = e.domain_id
		 WHERE e.account_id=$1 AND e.status!='deleted' AND d.status!='deleted'`, accountID,
	).Scan(&count)
	return count, err
}

// EmailForwarderRepo

type EmailForwarderRepo struct {
	db DBTX
}

func NewEmailForwarderRepo(db DBTX) *EmailForwarderRepo {
	return &EmailForwarderRepo{db: db}
}

func (r *EmailForwarderRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.EmailForwarder, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, source, destination, created_at, updated_at
		 FROM email_forwarders WHERE domain_id=$1 ORDER BY source`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var fwds []models.EmailForwarder
	for rows.Next() {
		var f models.EmailForwarder
		if err := rows.Scan(&f.ID, &f.AccountID, &f.DomainID, &f.Source, &f.Destination, &f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, err
		}
		fwds = append(fwds, f)
	}
	return fwds, rows.Err()
}

// ListByAccount returns the forwarders on the account's live domains.
func (r *EmailForwarderRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.EmailForwarder, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT f.id, f.account_id, f.domain_id, f.source, f.destination, f.created_at, f.updated_at
		 FROM email_forwarders f JOIN domains d ON d.id = f.domain_id
		 WHERE f.account_id=$1 AND d.status!='deleted'
		 ORDER BY f.source`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var fwds []models.EmailForwarder
	for rows.Next() {
		var f models.EmailForwarder
		if err := rows.Scan(&f.ID, &f.AccountID, &f.DomainID, &f.Source, &f.Destination, &f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, err
		}
		fwds = append(fwds, f)
	}
	return fwds, rows.Err()
}

func (r *EmailForwarderRepo) Create(ctx context.Context, f *models.EmailForwarder) error {
	// The ownership check in the handler may precede a concurrent removal.
	// Lock and recheck the parent until the insert commits so domain cleanup
	// either sees this row or finishes first and prevents the insert.
	return r.db.QueryRowContext(ctx,
		`INSERT INTO email_forwarders (account_id, domain_id, source, destination)
		 SELECT $1, $2, $3, $4 FROM domains
		 WHERE id=$2 AND account_id=$1 AND status!='deleted' FOR SHARE
		 RETURNING id, created_at, updated_at`,
		f.AccountID, f.DomainID, f.Source, f.Destination,
	).Scan(&f.ID, &f.CreatedAt, &f.UpdatedAt)
}

// Update sets the forwarder's source and destination while its domain is
// still a live domain of the account, and returns the row as it was just
// before, or sql.ErrNoRows. Like Create it locks the parent row, so domain
// removal, which deletes the domain's forwarders, either sees the new pair
// or finishes first. The replaced pair is read under the row lock, so of
// two racing edits the second reports the first one's pair, not the pair
// both started from.
func (r *EmailForwarderRepo) Update(ctx context.Context, f *models.EmailForwarder) (*models.EmailForwarder, error) {
	previous := *f
	err := r.db.QueryRowContext(ctx,
		`WITH previous AS (
		     SELECT f.id, f.source, f.destination, f.updated_at
		     FROM email_forwarders f JOIN domains d ON d.id = f.domain_id
		     WHERE f.id=$1 AND f.account_id=$5
		       AND d.id=$2 AND d.account_id=$5 AND d.status!='deleted'
		     FOR UPDATE OF f FOR SHARE OF d)
		 UPDATE email_forwarders f SET source=$3, destination=$4, updated_at=NOW()
		 FROM previous WHERE f.id = previous.id
		 RETURNING previous.source, previous.destination, previous.updated_at, f.updated_at`,
		f.ID, f.DomainID, f.Source, f.Destination, f.AccountID,
	).Scan(&previous.Source, &previous.Destination, &previous.UpdatedAt, &f.UpdatedAt)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return nil, ErrEmailForwarderExists
	}
	if err != nil {
		return nil, err
	}
	return &previous, nil
}

func (r *EmailForwarderRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.EmailForwarder, error) {
	var f models.EmailForwarder
	err := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, source, destination, created_at, updated_at
		 FROM email_forwarders WHERE id=$1`, id,
	).Scan(&f.ID, &f.AccountID, &f.DomainID, &f.Source, &f.Destination, &f.CreatedAt, &f.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (r *EmailForwarderRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM email_forwarders WHERE id=$1`, id)
	return err
}

func (r *EmailForwarderRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM email_forwarders WHERE account_id=$1`, accountID,
	).Scan(&count)
	return count, err
}
