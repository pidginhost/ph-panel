package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGAccountResolver is the production AccountResolver. It maps an
// agent-emitted mailbox (the event's resource_id) to the panel-side
// (account_id, node_id, tenant_id) tuple the consumer needs in order
// to advance webmail_index_seq for the right row.
//
// Resolution joins email_accounts -> domains -> accounts on the
// canonical (lower(local_part), lower(domain.name)) pair. Deleted
// mailboxes and domains keep their rows, so one address can match a
// deleted row and the live one that replaced it; the query prefers a
// fully active chain, then one with nothing deleted, then the newest.
// If the chosen row's email account, domain, or account is not in the
// `active` status, or its accounts.node_id is NULL, the result is
// ErrAccountNotFound so the consumer drops the event as a permanent
// classification.
type PGAccountResolver struct {
	db     accountQueryer
	logger *slog.Logger
}

type accountQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var _ AccountResolver = (*PGAccountResolver)(nil)

// PGAccountResolverOption customises the resolver.
type PGAccountResolverOption func(*PGAccountResolver)

// WithLogger overrides the package default logger.
func WithLogger(l *slog.Logger) PGAccountResolverOption {
	return func(r *PGAccountResolver) {
		if l != nil {
			r.logger = l
		}
	}
}

// NewPGAccountResolver returns a production AccountResolver backed by
// the supplied pgx pool.
func NewPGAccountResolver(pool *pgxpool.Pool, opts ...PGAccountResolverOption) (*PGAccountResolver, error) {
	if pool == nil {
		return nil, errors.New("index: pgxpool is nil")
	}
	r := &PGAccountResolver{
		db:     pool,
		logger: slog.Default(),
	}
	for _, opt := range opts {
		opt(r)
	}
	return r, nil
}

// ResolveByMailbox implements AccountResolver.
func (r *PGAccountResolver) ResolveByMailbox(ctx context.Context, mailbox string) (Account, error) {
	canon, err := canonicalMailbox(mailbox)
	if err != nil {
		// Malformed mailbox is treated as a permanent classification
		// so the consumer drops the event.
		return Account{}, fmt.Errorf("%w: %v", ErrAccountNotFound, err)
	}

	if err := ctx.Err(); err != nil {
		return Account{}, err
	}

	const q = `
SELECT ea.id,
       a.id,
       a.node_id,
       ea.status,
       d.status,
       a.status
  FROM email_accounts ea
  JOIN accounts a ON a.id = ea.account_id
  JOIN domains  d ON d.id = ea.domain_id
                 AND d.account_id = a.id
 WHERE lower(ea.local_part) = $1
   AND lower(d.name)        = $2
 ORDER BY (ea.status = 'active' AND d.status = 'active' AND a.status = 'active') DESC,
          (ea.status <> 'deleted' AND d.status <> 'deleted' AND a.status <> 'deleted') DESC,
          ea.created_at DESC
 LIMIT 1`

	local, domain := splitCanonical(canon)
	var (
		accountID   uuid.UUID
		tenantID    uuid.UUID
		nodeID      *uuid.UUID
		emailState  string
		domainState string
		acctState   string
	)
	err = r.db.QueryRow(ctx, q, local, domain).Scan(&accountID, &tenantID, &nodeID, &emailState, &domainState, &acctState)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			r.logRedactedMiss(canon, "no email_accounts row")
			return Account{}, ErrAccountNotFound
		}
		// Transient: let the consumer retry.
		return Account{}, fmt.Errorf("index: resolve mailbox: %w", err)
	}
	if nodeID == nil {
		r.logRedactedMiss(canon, "accounts.node_id is null")
		return Account{}, ErrAccountNotFound
	}
	if label, state, ok := inactiveStatus(emailState, domainState, acctState); !ok {
		r.logRedactedMiss(canon, label+" status is "+state)
		return Account{}, ErrAccountNotFound
	}

	return Account{
		AccountID: accountID,
		NodeID:    *nodeID,
		TenantID:  tenantID.String(),
	}, nil
}

// logRedactedMiss logs a resolver miss without leaking the mailbox
// local-part. Domain + 8-byte SHA-256 prefix of the local-part are
// sufficient for an operator to spot a misconfigured tenant.
func (r *PGAccountResolver) logRedactedMiss(canonMailbox, reason string) {
	local, domain := splitCanonical(canonMailbox)
	sum := sha256.Sum256([]byte(local))
	r.logger.Warn("index: account resolver miss",
		"domain", domain,
		"local_sha256_prefix", hex.EncodeToString(sum[:8]),
		"reason", reason,
	)
}

func canonicalMailbox(mailbox string) (string, error) {
	// Reject control chars and structural separators on the raw
	// input so a trailing newline cannot smuggle past TrimSpace.
	// The `*` rejection matches the master-user LOGIN syntax used
	// by the agent draft IMAP path; allowing it would let a
	// crafted mailbox impersonate the master user.
	if strings.ContainsAny(mailbox, "\x00\r\n\t/\\:*") {
		return "", fmt.Errorf("mailbox %q contains unsafe characters", mailbox)
	}
	v := strings.ToLower(strings.TrimSpace(mailbox))
	if v == "" {
		return "", errors.New("empty mailbox")
	}
	if strings.ContainsRune(v, ' ') {
		return "", fmt.Errorf("mailbox %q contains embedded whitespace", mailbox)
	}
	if strings.Count(v, "@") != 1 {
		return "", fmt.Errorf("mailbox %q is not a full address", mailbox)
	}
	local, domain, _ := strings.Cut(v, "@")
	if local == "" || domain == "" {
		return "", fmt.Errorf("mailbox %q has empty local or domain", mailbox)
	}
	domain = strings.TrimSuffix(domain, ".")
	if domain == "" {
		return "", fmt.Errorf("mailbox %q has empty domain after trim", mailbox)
	}
	return local + "@" + domain, nil
}

func splitCanonical(canon string) (local, domain string) {
	at := strings.IndexByte(canon, '@')
	if at < 0 {
		return canon, ""
	}
	return canon[:at], canon[at+1:]
}

// PGAccountLookup is the reverse mapping snapshot.Snapshotter needs:
// given an email_accounts.id, return the (node_id, tenant_id,
// mailbox) tuple so the snapshot client knows which agent to dial
// and which mailbox to scope the stream to.
type PGAccountLookup struct {
	db     accountQueryer
	logger *slog.Logger
}

var _ AccountLookup = (*PGAccountLookup)(nil)

// NewPGAccountLookup returns a production AccountLookup. The lookup
// surface is read-only and stateless; no caching is added because
// the snapshotter consumes it once per pending-resync row.
func NewPGAccountLookup(pool *pgxpool.Pool, opts ...PGAccountResolverOption) (*PGAccountLookup, error) {
	if pool == nil {
		return nil, errors.New("index: pgxpool is nil")
	}
	r := &PGAccountLookup{
		db:     pool,
		logger: slog.Default(),
	}
	for _, opt := range opts {
		// Reuse PGAccountResolverOption for logger override only.
		dummy := &PGAccountResolver{logger: r.logger}
		opt(dummy)
		r.logger = dummy.logger
	}
	return r, nil
}

// LoadByAccountID returns the panel-side mapping for an email
// account id. ErrAccountNotFound is the permanent-classification
// sentinel; any other error is transient.
func (l *PGAccountLookup) LoadByAccountID(ctx context.Context, accountID uuid.UUID) (AccountAddress, error) {
	const q = `
SELECT a.id,
       a.node_id,
       lower(ea.local_part),
       lower(d.name),
       ea.status,
       d.status,
       a.status
  FROM email_accounts ea
  JOIN accounts a ON a.id = ea.account_id
  JOIN domains  d ON d.id = ea.domain_id
                 AND d.account_id = a.id
 WHERE ea.id = $1`

	var (
		tenantID    uuid.UUID
		nodeID      *uuid.UUID
		local       string
		domain      string
		emailState  string
		domainState string
		acctState   string
	)
	err := l.db.QueryRow(ctx, q, accountID).Scan(&tenantID, &nodeID, &local, &domain, &emailState, &domainState, &acctState)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			l.logMiss(accountID, "", "", "no email_accounts row")
			return AccountAddress{}, ErrAccountNotFound
		}
		return AccountAddress{}, fmt.Errorf("index: lookup account: %w", err)
	}
	if nodeID == nil {
		l.logMiss(accountID, local, domain, "accounts.node_id is null")
		return AccountAddress{}, ErrAccountNotFound
	}
	if label, state, ok := inactiveStatus(emailState, domainState, acctState); !ok {
		l.logMiss(accountID, local, domain, label+" status is "+state)
		return AccountAddress{}, ErrAccountNotFound
	}
	return AccountAddress{
		AccountID: accountID,
		NodeID:    *nodeID,
		TenantID:  tenantID.String(),
		Mailbox:   local + "@" + domain,
	}, nil
}

func (l *PGAccountLookup) logMiss(accountID uuid.UUID, local, domain, reason string) {
	attrs := []any{
		"account_id", accountID,
		"reason", reason,
	}
	if domain != "" {
		sum := sha256.Sum256([]byte(local))
		attrs = append(attrs,
			"domain", domain,
			"local_sha256_prefix", hex.EncodeToString(sum[:8]),
		)
	}
	l.logger.Warn("index: account lookup miss", attrs...)
}

func inactiveStatus(emailState, domainState, acctState string) (string, string, bool) {
	for _, check := range []struct {
		label string
		state string
	}{
		{label: "email_account", state: emailState},
		{label: "domain", state: domainState},
		{label: "account", state: acctState},
	} {
		if !strings.EqualFold(strings.TrimSpace(check.state), "active") {
			return check.label, check.state, false
		}
	}
	return "", "", true
}
