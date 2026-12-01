package session

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNotFound means a session is not live or its login was revoked.
	ErrNotFound = errors.New("session: not found")
	// ErrInvalidIP is returned before an invalid address reaches the INET column.
	ErrInvalidIP = errors.New("session: invalid ip")
)

// Repo persists webmail_session rows in Postgres. It is intentionally
// thin: no encryption, no token minting, no auth side-effects. The
// Service in service.go owns those concerns.
type Repo struct {
	pool *pgxpool.Pool
}

// NewRepo wires a Repo against the supplied pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	return &Repo{pool: pool}
}

// Create locks the active ownership chain until the insert commits.
// A concurrent revocation either sees the new session or invalidates
// the login's version before it can create one.
func (r *Repo) Create(ctx context.Context, in CreateInput) (Session, error) {
	ip, ok := formatIP(in.IP)
	if !ok {
		return Session{}, ErrInvalidIP
	}
	id := uuid.New()
	row := r.pool.QueryRow(ctx, `
		INSERT INTO webmail_session (
			id, email_account_id, owner_email, csrf_token,
			imap_password_enc, ip, user_agent, expires_at)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8
		FROM accounts a
		JOIN domains d ON d.account_id = a.id
		JOIN email_accounts e ON e.domain_id = d.id AND e.account_id = a.id
		WHERE e.id = $2 AND e.webmail_auth_version = $9
		  AND e.status = 'active' AND NOT e.login_suspended
		  AND d.status = 'active' AND a.status = 'active'
		FOR SHARE OF a, d, e
		RETURNING id, email_account_id, owner_email, csrf_token,
		          imap_password_enc, host(ip)::text, COALESCE(user_agent, ''), created_at, last_seen_at, expires_at`,
		id, in.EmailAccountID, in.OwnerEmail, in.CSRFToken,
		in.IMAPPasswordEnc, ip, in.UserAgent, in.ExpiresAt, in.AuthVersion)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("session: create row: %w", err)
	}
	return sess, nil
}

// liveSessions limits a query to unexpired sessions whose mailbox,
// domain and hosting account are all active and whose mailbox login is
// not suspended, the same chain Session/login checks. A suspension
// anywhere on it ends access at once instead of at expiry.
const liveSessions = `webmail_session s
	JOIN email_accounts e ON e.id = s.email_account_id
	JOIN domains d ON d.id = e.domain_id
	JOIN accounts a ON a.id = e.account_id
	WHERE s.expires_at > now()
	  AND e.status = 'active' AND NOT e.login_suspended
	  AND d.status = 'active' AND a.status = 'active'`

// Get returns one live Session by id.
func (r *Repo) Get(ctx context.Context, id uuid.UUID) (Session, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT s.id, s.email_account_id, s.owner_email, s.csrf_token,
		       s.imap_password_enc, host(s.ip)::text, COALESCE(s.user_agent, ''), s.created_at, s.last_seen_at, s.expires_at
		FROM `+liveSessions+` AND s.id=$1`, id)
	s, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("session: get row: %w", err)
	}
	return s, nil
}

// Touch records request activity for idle connection cleanup. It does not extend
// the absolute session expiry.
func (r *Repo) Touch(ctx context.Context, id uuid.UUID) error {
	tag, err := r.pool.Exec(ctx,
		`UPDATE webmail_session SET last_seen_at = now() WHERE id=$1 AND expires_at > now()`, id)
	if err != nil {
		return fmt.Errorf("session: touch row: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes one session by id. Idempotent: deleting a missing id
// is not an error.
func (r *Repo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM webmail_session WHERE id=$1`, id)
	if err != nil {
		return fmt.Errorf("session: delete row: %w", err)
	}
	return nil
}

// DeleteExpired purges every row whose expires_at has passed. Returns
// the number of rows removed so the caller (a janitor goroutine) can
// log progress.
func (r *Repo) DeleteExpired(ctx context.Context) (int64, error) {
	tag, err := r.pool.Exec(ctx, `DELETE FROM webmail_session WHERE expires_at <= now()`)
	if err != nil {
		return 0, fmt.Errorf("session: delete expired rows: %w", err)
	}
	return tag.RowsAffected(), nil
}

// LiveIDs returns the subset of ids that still name a live session.
// The sweeper uses it to release IMAP connections pooled for sessions
// that expired, were revoked, or lost their mailbox, domain or account.
func (r *Repo) LiveIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]struct{}, error) {
	live := make(map[uuid.UUID]struct{}, len(ids))
	if len(ids) == 0 {
		return live, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT s.id FROM `+liveSessions+` AND s.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("session: query live ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("session: scan live id: %w", err)
		}
		live[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("session: iterate live ids: %w", err)
	}
	return live, nil
}

// scanSession reads one row in the column order used by both Create's
// RETURNING and Get's SELECT. INET is scanned as text and normalised via
// parseIP because pgx returns "127.0.0.1/32" for plain host addresses.
func scanSession(row pgx.Row) (Session, error) {
	var s Session
	var ip string
	if err := row.Scan(&s.ID, &s.EmailAccountID, &s.OwnerEmail, &s.CSRFToken,
		&s.IMAPPasswordEnc, &ip, &s.UserAgent, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt); err != nil {
		return Session{}, err
	}
	s.IP = parseIP(ip)
	if s.IP == nil {
		return Session{}, fmt.Errorf("session: parse stored ip: %w", ErrInvalidIP)
	}
	return s, nil
}

func formatIP(ip net.IP) (string, bool) {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return "", false
	}
	addr = addr.Unmap()
	if !addr.IsValid() {
		return "", false
	}
	return addr.String(), true
}

func parseIP(raw string) net.IP {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.Contains(raw, "/") {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return nil
		}
		return addrToIP(prefix.Addr().Unmap())
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return nil
	}
	return addrToIP(addr.Unmap())
}

func addrToIP(addr netip.Addr) net.IP {
	if !addr.IsValid() {
		return nil
	}
	if addr.Is4() {
		a := addr.As4()
		return net.IPv4(a[0], a[1], a[2], a[3])
	}
	a := addr.As16()
	return append(net.IP(nil), a[:]...)
}
