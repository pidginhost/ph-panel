package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainRepo struct {
	db DBTX
}

func NewDomainRepo(db DBTX) *DomainRepo {
	return &DomainRepo{db: db}
}

// IsDomainNameConflict distinguishes a taken name from unrelated unique
// failures in the transaction that also creates the zone and its records.
func IsDomainNameConflict(err error) bool {
	if errors.Is(err, domainname.ErrTaken) {
		return true
	}
	var pgErr *pq.Error
	return errors.As(err, &pgErr) && pgErr.Code == "23505" &&
		pgErr.Table == "domains" && pgErr.Constraint == "idx_domains_name_lower_active"
}

const domainColumns = `id, account_id, name, type, document_root, status,
	mail_routing, ssl_enabled, ssl_expires_at, ssl_issuer, ssl_fingerprint, ssl_mode,
	mta_sts_mode, directory_index_mode, php_version, waf_mode, caa_enabled, alias_target_domain_id,
	ownership_verified_at, COALESCE(ownership_verified_via, ''), ownership_token, created_at, updated_at`

// ErrAliasTargetInvalid refuses a parked domain target that is not a live
// main or addon domain of the same account.
var ErrAliasTargetInvalid = errors.New("alias target is not a live site of the account")

func scanDomain(row interface {
	Scan(dest ...interface{}) error
}) (*models.Domain, error) {
	d := &models.Domain{}
	err := row.Scan(&d.ID, &d.AccountID, &d.Name, &d.Type, &d.DocumentRoot,
		&d.Status, &d.MailRouting, &d.SSLEnabled, &d.SSLExpiresAt, &d.SSLIssuer, &d.SSLFingerprint, &d.SSLMode,
		&d.MTASTSMode, &d.DirectoryIndexMode, &d.PHPVersion, &d.WAFMode, &d.CAAEnabled, &d.AliasTargetDomainID,
		&d.OwnershipVerifiedAt, &d.OwnershipVerifiedVia, &d.OwnershipToken, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

func scanDomainWithUser(rows interface {
	Scan(dest ...interface{}) error
}) (*models.Domain, error) {
	d := &models.Domain{}
	err := rows.Scan(&d.ID, &d.AccountID, &d.Name, &d.Type, &d.DocumentRoot,
		&d.Status, &d.MailRouting, &d.SSLEnabled, &d.SSLExpiresAt, &d.SSLIssuer, &d.SSLFingerprint, &d.SSLMode,
		&d.MTASTSMode, &d.DirectoryIndexMode, &d.PHPVersion, &d.WAFMode, &d.CAAEnabled, &d.AliasTargetDomainID,
		&d.OwnershipVerifiedAt, &d.OwnershipVerifiedVia, &d.OwnershipToken, &d.Username, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

func (r *DomainRepo) ListAll(ctx context.Context, limit, offset int) ([]models.Domain, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM domains WHERE status!='deleted'`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT d.id, d.account_id, d.name, d.type, d.document_root, d.status,
		        d.mail_routing, d.ssl_enabled, d.ssl_expires_at, d.ssl_issuer, d.ssl_fingerprint, d.ssl_mode,
		        d.mta_sts_mode, d.directory_index_mode, d.php_version, d.waf_mode, d.caa_enabled, d.alias_target_domain_id,
		        d.ownership_verified_at, COALESCE(d.ownership_verified_via, ''), d.ownership_token, COALESCE(u.username,''), d.created_at, d.updated_at
		 FROM domains d
		 LEFT JOIN accounts a ON a.id = d.account_id
		 LEFT JOIN users u ON u.id = a.user_id
		 WHERE d.status!='deleted' ORDER BY d.name LIMIT $1 OFFSET $2`,
		limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck
	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomainWithUser(rows)
		if err != nil {
			return nil, 0, err
		}
		domains = append(domains, *d)
	}
	return domains, total, rows.Err()
}

func (r *DomainRepo) ListByReseller(ctx context.Context, resellerID uuid.UUID, limit, offset int) ([]models.Domain, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM domains WHERE account_id IN (SELECT id FROM accounts WHERE reseller_id = $1) AND status != 'deleted'`,
		resellerID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT d.id, d.account_id, d.name, d.type, d.document_root, d.status,
		        d.mail_routing, d.ssl_enabled, d.ssl_expires_at, d.ssl_issuer, d.ssl_fingerprint, d.ssl_mode,
		        d.mta_sts_mode, d.directory_index_mode, d.php_version, d.waf_mode, d.caa_enabled, d.alias_target_domain_id,
		        d.ownership_verified_at, COALESCE(d.ownership_verified_via, ''), d.ownership_token, COALESCE(u.username,''), d.created_at, d.updated_at
		 FROM domains d
		 LEFT JOIN accounts a ON a.id = d.account_id
		 LEFT JOIN users u ON u.id = a.user_id
		 WHERE d.account_id IN (SELECT id FROM accounts WHERE reseller_id = $1) AND d.status != 'deleted'
		 ORDER BY d.name LIMIT $2 OFFSET $3`,
		resellerID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck
	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomainWithUser(rows)
		if err != nil {
			return nil, 0, err
		}
		domains = append(domains, *d)
	}
	return domains, total, rows.Err()
}

func (r *DomainRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.Domain, error) {
	return r.listByAccount(ctx, accountID, false)
}

// ListStaticSites lists only domains with static hosting turned on. A site
// can have a deploy token before its first version.
func (r *DomainRepo) ListStaticSites(ctx context.Context, accountID uuid.UUID) ([]models.Domain, error) {
	return r.listByAccount(ctx, accountID, true)
}

func (r *DomainRepo) listByAccount(ctx context.Context, accountID uuid.UUID, staticOnly bool) ([]models.Domain, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM domains WHERE account_id=$1 AND status!='deleted'
			AND (NOT $2::boolean OR EXISTS (SELECT 1 FROM static_sites WHERE domain_id = domains.id))
			ORDER BY type, name`, domainColumns),
		accountID, staticOnly,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		domains = append(domains, *d)
	}
	return domains, rows.Err()
}

// ListWithoutZone returns every live domain that has no DNS zone, oldest
// first.
func (r *DomainRepo) ListWithoutZone(ctx context.Context) ([]models.Domain, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM domains
		WHERE status != 'deleted'
		  AND NOT EXISTS (SELECT 1 FROM accounts WHERE accounts.id=domains.account_id AND accounts.kind='static')
 AND NOT EXISTS (SELECT 1 FROM dns_zones WHERE dns_zones.domain_id = domains.id)
		ORDER BY created_at, id`, domainColumns))
	if err != nil {
		return nil, fmt.Errorf("list domains without a DNS zone: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, fmt.Errorf("scan domain without a DNS zone: %w", err)
		}
		domains = append(domains, *d)
	}
	return domains, rows.Err()
}

func (r *DomainRepo) CountByAccountAndType(ctx context.Context, accountID uuid.UUID, domainType string) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM domains WHERE account_id=$1 AND type=$2 AND status!='deleted'`,
		accountID, domainType,
	).Scan(&count)
	return count, err
}

func (r *DomainRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Domain, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM domains WHERE id=$1`, domainColumns), id)
	d, err := scanDomain(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return d, err
}

// FindByIDForUpdate serializes domain removal with inserts of the rows it
// removes with the domain. Call within a transaction and hold the lock
// through that cleanup and the delete.
func (r *DomainRepo) FindByIDForUpdate(ctx context.Context, id uuid.UUID) (*models.Domain, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM domains WHERE id=$1 FOR UPDATE`, domainColumns), id)
	d, err := scanDomain(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return d, err
}

// FindStaticSite returns only the target account's site. Dedicated static
// sites store canonical ASCII names at creation, including IDNA conversion.
func (r *DomainRepo) FindStaticSite(ctx context.Context, accountID uuid.UUID, name string) (*models.Domain, error) {
	d, err := scanDomain(r.db.QueryRowContext(ctx, `SELECT `+domainColumns+` FROM domains
  WHERE account_id=$1 AND name=$2 AND status!='deleted' AND type IN ('main','addon')
  AND EXISTS(SELECT 1 FROM static_sites WHERE domain_id=domains.id)`, accountID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// FindByName prefers a live row and otherwise the most recently created one.
// Canonical comparisons include legacy trailing dots and Unicode spellings.
func (r *DomainRepo) FindByName(ctx context.Context, name string) (*models.Domain, error) {
	domains, err := r.findByNames(ctx, []string{name}, true)
	if err != nil || len(domains) == 0 {
		return nil, err
	}
	return &domains[0], nil
}

// FindActiveByName returns a non-deleted row for the canonical name.
func (r *DomainRepo) FindActiveByName(ctx context.Context, name string) (*models.Domain, error) {
	domains, err := r.FindActiveByNames(ctx, []string{name})
	if err != nil || len(domains) == 0 {
		return nil, err
	}
	return &domains[0], nil
}

// Match strings.TrimSpace on the agent, including Unicode whitespace in
// legacy domain names. PostgreSQL's default btrim only removes ASCII spaces.
const mailDomainWhitespace = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

// ListActiveByMailName returns every non-deleted domain whose canonical
// mail name equals name. The unique index on domains.name is case-sensitive
// while mail routing is not, so callers must check every matching owner.
func (r *DomainRepo) ListActiveByMailName(ctx context.Context, name string) ([]models.Domain, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM domains
		 WHERE status!='deleted'
		   AND lower(btrim(name, $2)) = $1 ORDER BY created_at, id`, domainColumns),
		name, mailDomainWhitespace,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		domains = append(domains, *d)
	}
	return domains, rows.Err()
}

// FindActiveByNames compares names canonically, including legacy spellings.
func (r *DomainRepo) FindActiveByNames(ctx context.Context, names []string) ([]models.Domain, error) {
	return r.findByNames(ctx, names, false)
}

func (r *DomainRepo) findByNames(ctx context.Context, names []string, includeDeleted bool) ([]models.Domain, error) {
	if len(names) == 0 {
		return nil, nil
	}
	names = domainname.LookupNames(names)
	// PostgreSQL cannot apply IDNA mapping. Inspect Unicode candidates in Go
	// so mixed A-label/U-label names cannot evade the ASCII lookup.
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM domains
            WHERE ($2 OR status!='deleted')
              AND (lower(rtrim(btrim(name, $3), '.')) = ANY($1) OR octet_length(name) != char_length(name))
            ORDER BY status='deleted', created_at DESC, id`, domainColumns), pq.Array(names), includeDeleted, mailDomainWhitespace)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		wanted[name] = true
	}
	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, err
		}
		if wanted[domainname.LookupNames([]string{d.Name})[0]] {
			domains = append(domains, *d)
		}
	}
	return domains, rows.Err()
}

// ListRemovedByNames returns the last removed vhost for each name the
// account no longer serves independently. Dedicated aliases reserve names
// on a target vhost and never create or replace a standalone vhost.
func (r *DomainRepo) ListRemovedByNames(ctx context.Context, accountID uuid.UUID, names []string) ([]models.Domain, error) {
	// #nosec G202 -- domainColumns is a constant; every value is a bind parameter
	rows, err := r.db.QueryContext(ctx, `
		WITH vhosts AS (
		    SELECT * FROM domains
		     WHERE account_id = $1 AND lower(name) = ANY($2)
		       AND (type <> 'parked' OR NOT EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND kind = 'static'))
		)
		SELECT DISTINCT ON (lower(name)) `+domainColumns+` FROM vhosts d
		 WHERE status = 'deleted'
		   AND NOT EXISTS (SELECT 1 FROM vhosts n
		                    WHERE n.status <> 'deleted' AND lower(n.name) = lower(d.name))
		 ORDER BY lower(name), created_at DESC`, accountID, pq.Array(lowerAll(names)))
	if err != nil {
		return nil, fmt.Errorf("list removed domains of account %s: %w", accountID, err)
	}
	defer rows.Close() //nolint:errcheck
	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, fmt.Errorf("scan removed domain: %w", err)
		}
		domains = append(domains, *d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list removed domains of account %s: %w", accountID, err)
	}
	return domains, nil
}

func lowerAll(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = strings.ToLower(name)
	}
	return out
}

func (r *DomainRepo) Create(ctx context.Context, d *models.Domain) error {
	if d.MailRouting == "" {
		d.MailRouting = models.DomainMailRoutingLocal
	}
	// Unset mode defaults to testing (auto-rollout, matching the column
	// default); an explicit value is normalised to canonical form.
	if strings.TrimSpace(d.MTASTSMode) == "" {
		d.MTASTSMode = models.MTASTSModeTesting
	} else {
		d.MTASTSMode = models.NormalizeMTASTSMode(d.MTASTSMode)
	}
	d.DirectoryIndexMode = models.NormalizeDirectoryIndexMode(d.DirectoryIndexMode)
	d.PHPVersion = strings.TrimSpace(d.PHPVersion)
	d.WAFMode = models.NormalizeWAFMode(d.WAFMode)
	return withDomainNameWrite(ctx, r.db, d.AccountID, func(query DBTX) error {
		if d.Status != models.DomainStatusDeleted {
			name := domainname.LookupNames([]string{d.Name})[0]
			if err := NewDomainRepo(query).CheckNameAvailable(ctx, d.AccountID, name); err != nil {
				return err
			}
		}
		if d.AliasTargetDomainID != nil {
			if d.Type != models.DomainTypeParked {
				return ErrAliasTargetInvalid
			}
			var live bool
			if err := query.QueryRowContext(ctx, `SELECT `+liveAliasTarget(`$1`, `$2`),
				*d.AliasTargetDomainID, d.AccountID).Scan(&live); err != nil {
				return fmt.Errorf("check alias target: %w", err)
			}
			if !live {
				return ErrAliasTargetInvalid
			}
		}
		if err := query.QueryRowContext(ctx,
			`INSERT INTO domains (account_id, name, type, document_root, status, mail_routing, ssl_enabled, mta_sts_mode, directory_index_mode, php_version, waf_mode, alias_target_domain_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		 RETURNING id, caa_enabled, ownership_token, created_at, updated_at`,
			d.AccountID, d.Name, d.Type, d.DocumentRoot, d.Status, d.MailRouting, d.SSLEnabled,
			d.MTASTSMode, d.DirectoryIndexMode, d.PHPVersion, d.WAFMode, uuidOrNil(d.AliasTargetDomainID),
		).Scan(&d.ID, &d.CAAEnabled, &d.OwnershipToken, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return err
		}
		return createOwnership(ctx, query, d)
	})
}

// createOwnership records the verification a trusted creator names in
// d.OwnershipVerifiedVia, or else 'parent' when the account already
// verified a domain this one sits under. Otherwise d stays unverified.
func createOwnership(ctx context.Context, query DBTX, d *models.Domain) error {
	via := d.OwnershipVerifiedVia
	d.OwnershipVerifiedVia, d.OwnershipVerifiedAt = "", nil
	if d.Status == models.DomainStatusDeleted {
		return nil
	}
	if via == "" {
		// Use the admission lookup for legacy trailing dots and IDNA names.
		parents := domainname.Ancestors(domainname.LookupNames([]string{d.Name})[0])
		if len(parents) == 0 {
			return nil
		}
		found, err := canonicalHostnameIn(ctx, query, `
			SELECT name FROM domains WHERE account_id = $1 AND status <> 'deleted'
			  AND ownership_verified_at IS NOT NULL AND ownership_verified_via <> 'legacy'
			  FOR SHARE`, parents, d.AccountID)
		if err != nil {
			return fmt.Errorf("look up verified parents of %s: %w", d.Name, err)
		}
		if !found {
			return nil
		}
		via = models.OwnershipViaParent
	}
	err := query.QueryRowContext(ctx, `
		UPDATE domains SET ownership_verified_at = NOW(), ownership_verified_via = $2
		 WHERE id = $1 RETURNING ownership_verified_at, ownership_verified_via`,
		d.ID, via).Scan(&d.OwnershipVerifiedAt, &d.OwnershipVerifiedVia)
	if err != nil {
		return fmt.Errorf("record ownership of %s: %w", d.Name, err)
	}
	return nil
}

// MarkOwnershipVerified records that the account owns domain id, proved by
// via. Only explicit owner confirmation may replace a legacy verification.
// Repeated confirmations and removed domains leave the row unchanged.
func (r *DomainRepo) MarkOwnershipVerified(ctx context.Context, id uuid.UUID, via string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE domains
		SET ownership_verified_at = NOW(), ownership_verified_via = $2, updated_at = NOW()
		WHERE id = $1 AND status <> 'deleted'
		  AND (ownership_verified_at IS NULL OR (ownership_verified_via = 'legacy' AND $2 = 'owner'))`, id, via)
	if err != nil {
		return false, fmt.Errorf("mark ownership of %s verified: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark ownership of %s verified: %w", id, err)
	}
	return n == 1, nil
}

// OwnershipVerified reports whether domain id is verified, read fresh so a
// push never relies on a partially loaded model. A missing domain is not.
func (r *DomainRepo) OwnershipVerified(ctx context.Context, id uuid.UUID) (bool, error) {
	var verified bool
	err := r.db.QueryRowContext(ctx,
		`SELECT ownership_verified_at IS NOT NULL FROM domains WHERE id = $1`, id).Scan(&verified)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read ownership of %s: %w", id, err)
	}
	return verified, nil
}

// LegacyOwnership is a live domain the upgrade marked verified.
type LegacyOwnership struct {
	ID        uuid.UUID
	AccountID uuid.UUID
	Name      string
}

// ListOwnershipLegacy pages live domains verified as legacy by ID.
func (r *DomainRepo) ListOwnershipLegacy(ctx context.Context, after uuid.UUID, limit int) ([]LegacyOwnership, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, account_id, name FROM domains
		WHERE ownership_verified_via = 'legacy' AND status <> 'deleted'
		  AND id > $1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list legacy verified domains: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []LegacyOwnership
	for rows.Next() {
		var l LegacyOwnership
		if err := rows.Scan(&l.ID, &l.AccountID, &l.Name); err != nil {
			return nil, fmt.Errorf("scan legacy verified domain: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// WithdrawLegacyOwnership clears a legacy verification. A domain verified
// any other way since keeps it.
func (r *DomainRepo) WithdrawLegacyOwnership(ctx context.Context, id uuid.UUID) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE domains
		SET ownership_verified_at = NULL, ownership_verified_via = NULL, updated_at = NOW()
		WHERE id = $1 AND ownership_verified_via = 'legacy' AND status <> 'deleted'`, id)
	if err != nil {
		return false, fmt.Errorf("withdraw legacy ownership of %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("withdraw legacy ownership of %s: %w", id, err)
	}
	return n == 1, nil
}

// ListOwnershipUnverified pages live unverified domains by ID. Rows can
// leave the result set as workers verify them, so offsets would skip rows.
func (r *DomainRepo) ListOwnershipUnverified(ctx context.Context, includeOld bool, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM domains
		WHERE ownership_verified_at IS NULL AND status <> 'deleted'
		  AND ($1 OR created_at > NOW() - INTERVAL '30 days')
		  AND id > $2 ORDER BY id LIMIT $3`, includeOld, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list unverified domains: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan unverified domain: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// liveAliasTarget is the condition a parked domain's target meets: a live
// main or addon domain of the account. FOR SHARE holds the target until the
// caller commits, so a removal of the target waits and then unlinks the
// parked domain rather than passing between the check and the write.
func liveAliasTarget(target, account string) string {
	return `EXISTS (SELECT 1 FROM domains t
		WHERE t.id = ` + target + ` AND t.account_id = ` + account + `
		  AND t.type IN ('main', 'addon') AND t.status != 'deleted'
		FOR SHARE)`
}

// ListParkedOn returns the live parked domains that show target's site.
func (r *DomainRepo) ListParkedOn(ctx context.Context, targetID uuid.UUID) ([]models.Domain, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM domains
		WHERE alias_target_domain_id=$1 AND type='parked' AND status!='deleted'
		ORDER BY name, id`, domainColumns), targetID)
	if err != nil {
		return nil, fmt.Errorf("list domains parked on %s: %w", targetID, err)
	}
	defer rows.Close() //nolint:errcheck

	var domains []models.Domain
	for rows.Next() {
		d, err := scanDomain(rows)
		if err != nil {
			return nil, fmt.Errorf("scan parked domain: %w", err)
		}
		domains = append(domains, *d)
	}
	return domains, rows.Err()
}

// SetSSLEnabled flips the ssl_enabled flag on a domain. Returns
// sql.ErrNoRows when the id does not exist so callers can map that
// to a 404 instead of a silent no-op. Touches no other column.
func (r *DomainRepo) SetSSLEnabled(ctx context.Context, id uuid.UUID, enabled bool) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET ssl_enabled=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, enabled,
	)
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

// SetDocumentRoot cannot restore a deleted name or overwrite unrelated settings
// from the handler's stale domain snapshot.
//
// A site moved to another folder leaves behind the parked domains that
// followed it and still serve the old folder: they stop following it in the
// same transaction. To move a site together with its parked domains, set
// theirs first with SetAliasTarget, then this one, in one transaction; they
// then serve the new folder already and keep their target.
func (r *DomainRepo) SetDocumentRoot(ctx context.Context, id uuid.UUID, root string) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		domains := NewDomainRepo(db)
		domain, err := domains.FindByID(ctx, id)
		if err != nil {
			return err
		}
		if domain == nil {
			return sql.ErrNoRows
		}
		// Match creates and file cleanup: account before domain. The update
		// rechecks status after waiting, so a removed domain stays removed.
		account, err := NewAccountRepo(db).FindByIDForUpdate(ctx, domain.AccountID)
		if err != nil {
			return fmt.Errorf("lock document root account: %w", err)
		}
		if account == nil {
			return sql.ErrNoRows
		}
		res, err := db.ExecContext(ctx,
			`UPDATE domains SET document_root=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`, id, root)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		folder := models.SiteFolder(account.HomeDir, root)
		if models.SiteFolder(account.HomeDir, domain.DocumentRoot) == folder {
			return nil
		}
		// The account lock keeps SetAliasTarget from linking another
		// parked domain between this read and the write.
		parked, err := domains.ListParkedOn(ctx, id)
		if err != nil {
			return err
		}
		var left []uuid.UUID
		for _, p := range parked {
			if models.SiteFolder(account.HomeDir, p.DocumentRoot) != folder {
				left = append(left, p.ID)
			}
		}
		if len(left) == 0 {
			return nil
		}
		if _, err := db.ExecContext(ctx, `UPDATE domains SET alias_target_domain_id=NULL, updated_at=NOW()
			WHERE id = ANY($1) AND alias_target_domain_id=$2`, pq.Array(left), id); err != nil {
			return fmt.Errorf("unlink parked domains left behind: %w", err)
		}
		return nil
	})
}

// LinkParkedByFolder gives each live parked domain of the account that has
// no target the site models.ParkedTargets finds for its folder, and returns
// the parked domains it linked. Imports and adoptions call it after they
// create domains, so the order in which they did does not matter. A target
// already recorded is never changed.
func (r *DomainRepo) LinkParkedByFolder(ctx context.Context, accountID uuid.UUID) ([]uuid.UUID, error) {
	var linked []uuid.UUID
	err := inTx(ctx, r.db, func(db DBTX) error {
		// Account first, as SetAliasTarget and SetDocumentRoot take it.
		account, err := NewAccountRepo(db).FindByIDForUpdate(ctx, accountID)
		if err != nil {
			return fmt.Errorf("lock parked domains account: %w", err)
		}
		if account == nil {
			return sql.ErrNoRows
		}
		domains, err := NewDomainRepo(db).ListByAccount(ctx, accountID)
		if err != nil {
			return err
		}
		targets := models.ParkedTargets(account.HomeDir, domains)
		for _, d := range domains {
			target, ok := targets[d.ID]
			if !ok || d.AliasTargetDomainID != nil {
				continue
			}
			res, err := db.ExecContext(ctx, `UPDATE domains SET alias_target_domain_id=$2, updated_at=NOW()
				WHERE id=$1 AND alias_target_domain_id IS NULL AND status!='deleted'
				  AND `+liveAliasTarget(`$2`, `domains.account_id`), d.ID, target)
			if err != nil {
				return fmt.Errorf("link parked domain %s: %w", d.Name, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n > 0 {
				linked = append(linked, d.ID)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return linked, nil
}

// SetAliasTarget points a parked domain at target and sets its folder in
// one write. A nil target leaves the parked domain with a folder of its own.
// It answers sql.ErrNoRows for a missing or removed domain and
// ErrAliasTargetInvalid for a target, or a domain, that cannot have one.
func (r *DomainRepo) SetAliasTarget(ctx context.Context, id uuid.UUID, target *uuid.UUID, root string) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		domain, err := NewDomainRepo(db).FindByID(ctx, id)
		if err != nil {
			return err
		}
		if domain == nil {
			return sql.ErrNoRows
		}
		// Account before domain, as SetDocumentRoot and file cleanup do.
		if _, err := NewAccountRepo(db).FindByIDForUpdate(ctx, domain.AccountID); err != nil {
			return fmt.Errorf("lock document root account: %w", err)
		}
		res, err := db.ExecContext(ctx,
			`UPDATE domains SET document_root=$2, alias_target_domain_id=$3, updated_at=NOW()
			 WHERE id=$1 AND status!='deleted'
			   AND ($3::uuid IS NULL OR (type='parked' AND id != $3 AND `+liveAliasTarget(`$3`, `domains.account_id`)+`))`,
			id, root, uuidOrNil(target))
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		current, err := NewDomainRepo(db).FindByID(ctx, id)
		if err != nil {
			return err
		}
		if current == nil || current.Status == models.DomainStatusDeleted {
			return sql.ErrNoRows
		}
		return ErrAliasTargetInvalid
	})
}

func (r *DomainRepo) SetMailRouting(ctx context.Context, id uuid.UUID, routing string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET mail_routing=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, routing,
	)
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

func (r *DomainRepo) SetMailRoutingAndMTASTSMode(ctx context.Context, id uuid.UUID, routing, mode string) error {
	mode = models.NormalizeMTASTSMode(mode)
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET mail_routing=$2, mta_sts_mode=$3, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, routing, mode,
	)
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

// SetMTASTSMode persists a domain's MTA-STS policy mode in canonical
// lowercase form. Returns sql.ErrNoRows when no live domain matched.
func (r *DomainRepo) SetMTASTSMode(ctx context.Context, id uuid.UUID, mode string) error {
	mode = models.NormalizeMTASTSMode(mode)
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET mta_sts_mode=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, mode,
	)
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

// SetDirectoryIndexMode persists the whole-site autoindex mode for a
// domain. mode is normalized to default/enabled/disabled.
func (r *DomainRepo) SetDirectoryIndexMode(ctx context.Context, id uuid.UUID, mode string) error {
	mode = models.NormalizeDirectoryIndexMode(mode)
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET directory_index_mode=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, mode,
	)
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

// SetPHPVersion persists the per-domain PHP version override. Empty
// means the domain inherits the account's runtime version. The value
// is validated against the runtime catalog at the API layer before it
// reaches this setter. Returns sql.ErrNoRows for missing/deleted rows
// so callers map that to a 404.
func (r *DomainRepo) SetPHPVersion(ctx context.Context, id uuid.UUID, version string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET php_version=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, strings.TrimSpace(version),
	)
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

// SetWAFMode persists the per-domain WAF mode. The value is
// validated at the API layer; this setter still normalizes so the
// column only ever holds canonical modes. Returns sql.ErrNoRows for
// missing/deleted rows so callers map that to a 404.
func (r *DomainRepo) SetWAFMode(ctx context.Context, id uuid.UUID, mode string) error {
	mode = models.NormalizeWAFMode(mode)
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET waf_mode=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, mode,
	)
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

// SetCAAEnabled turns the panel's CAA records on or off for a domain.
// Returns sql.ErrNoRows for missing/deleted rows.
func (r *DomainRepo) SetCAAEnabled(ctx context.Context, id uuid.UUID, enabled bool) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE domains SET caa_enabled=$2, updated_at=NOW() WHERE id=$1 AND status!='deleted'`,
		id, enabled,
	)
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

// DomainHome places a live domain relative to the node reporting on
// it, by the node its account is homed on. Names are the agent's
// vocabulary; the partial unique index on live names makes the lookup
// unambiguous.
func (r *DomainRepo) DomainHome(ctx context.Context, nodeID uuid.UUID, name string) (models.ResourceHome, error) {
	var owner uuid.NullUUID
	err := r.db.QueryRowContext(ctx,
		`SELECT a.node_id FROM domains d JOIN accounts a ON a.id = d.account_id
		 WHERE d.name=$1 AND d.status!='deleted' AND a.status!='deleted'`, name,
	).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return models.ResourceUnknown, nil
	}
	if err != nil {
		return models.ResourceUnknown, err
	}
	return models.HomeFor(nodeID, owner), nil
}

// UpdateSSLStatus persists cert metadata the agent on nodeID reported
// in a cert_renewed event: it parses the new cert and emits expiry,
// issuer and fingerprint, and the panel records them. Domain
// identification is by name because the agent's renewer doesn't know
// the panel-side UUID. The write only matches a domain whose account is
// homed on nodeID; any other name is a no-op.
func (r *DomainRepo) UpdateSSLStatus(ctx context.Context, nodeID uuid.UUID, name string, expiresAt time.Time, issuer, fingerprint string) error {
	// Lock the placement row as well as the updated domain. A join alone
	// can authorize against an old snapshot after waiting for a row lock.
	_, err := r.db.ExecContext(ctx,
		`UPDATE domains d SET
		    ssl_expires_at=$3, ssl_issuer=$4, ssl_fingerprint=$5,
		    updated_at=NOW()
		 WHERE d.name=$2 AND d.status!='deleted'
		   AND EXISTS (
		       SELECT 1 FROM accounts a
		       WHERE a.id = d.account_id AND a.node_id = $1 AND a.status!='deleted'
		       FOR SHARE OF a)`,
		nodeID, name, expiresAt, issuer, fingerprint,
	)
	return err
}

// SetCustomSSL stores a sealed cert+key and flips ssl_mode='custom'.
func (r *DomainRepo) SetCustomSSL(ctx context.Context, id uuid.UUID, certEnc, keyEnc []byte, expiresAt time.Time, issuer, fingerprint string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE domains SET
		    ssl_mode='custom', custom_cert_encrypted=$2, custom_key_encrypted=$3,
		    ssl_enabled=true, ssl_expires_at=$4, ssl_issuer=$5, ssl_fingerprint=$6,
		    updated_at=NOW()
		 WHERE id=$1 AND status!='deleted'`,
		id, certEnc, keyEnc, expiresAt, issuer, fingerprint,
	)
	return err
}

// ClearCustomSSL reverts to ACME and drops the stored cert/key.
// ssl_enabled is left alone — caller may still want HTTPS via ACME.
func (r *DomainRepo) ClearCustomSSL(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE domains SET
		    ssl_mode='acme', custom_cert_encrypted=NULL, custom_key_encrypted=NULL,
		    ssl_expires_at=NULL, ssl_issuer='', ssl_fingerprint='',
		    updated_at=NOW()
		 WHERE id=$1 AND status!='deleted'`,
		id,
	)
	return err
}

// LoadCustomSSL returns the sealed cert/key for the agent push hook.
func (r *DomainRepo) LoadCustomSSL(ctx context.Context, id uuid.UUID) (certEnc, keyEnc []byte, err error) {
	err = r.db.QueryRowContext(ctx,
		`SELECT custom_cert_encrypted, custom_key_encrypted FROM domains WHERE id=$1 AND status!='deleted'`,
		id,
	).Scan(&certEnc, &keyEnc)
	if err != nil {
		return nil, nil, err
	}
	return certEnc, keyEnc, nil
}

// Delete marks the domain deleted and removes its DNS zone in the same
// transaction, recording the zone's cluster holders so the removal is
// carried out even if no event follows. Callers that lock rows first take
// the DNS fleet lock before them.
func (r *DomainRepo) Delete(ctx context.Context, id uuid.UUID) error {
	return inTx(ctx, r.db, func(db DBTX) error {
		if err := LockDNSFleetActivation(ctx, db); err != nil {
			return err
		}
		if err := RecordZoneDeletions(ctx, db, id, uuid.Nil, false); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM dns_zones WHERE domain_id=$1`, id); err != nil {
			return fmt.Errorf("delete DNS zone of domain %s: %w", id, err)
		}
		// Parked domains that showed this site keep their folder and no
		// longer follow it.
		if _, err := db.ExecContext(ctx,
			`UPDATE domains SET alias_target_domain_id=NULL, updated_at=NOW() WHERE alias_target_domain_id=$1`, id); err != nil {
			return fmt.Errorf("unlink domains parked on %s: %w", id, err)
		}
		_, err := db.ExecContext(ctx,
			`UPDATE domains SET status='deleted', updated_at=NOW() WHERE id=$1`, id)
		return err
	})
}

func (r *DomainRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM domains WHERE account_id=$1 AND status!='deleted'`, accountID,
	).Scan(&count)
	return count, err
}

// SubdomainRepo

type SubdomainRepo struct {
	db DBTX
}

func NewSubdomainRepo(db DBTX) *SubdomainRepo {
	return &SubdomainRepo{db: db}
}

// ListSubdomains returns the live children of a domain.
func (r *DomainRepo) ListSubdomains(ctx context.Context, domainID uuid.UUID) ([]models.Subdomain, error) {
	return NewSubdomainRepo(r.db).ListByDomain(ctx, domainID)
}

func (r *SubdomainRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.Subdomain, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, domain_id, account_id, prefix, document_root, status, created_at, updated_at
		 FROM subdomains WHERE domain_id=$1 AND status!='deleted' ORDER BY prefix`, domainID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var subs []models.Subdomain
	for rows.Next() {
		var s models.Subdomain
		if err := rows.Scan(&s.ID, &s.DomainID, &s.AccountID, &s.Prefix,
			&s.DocumentRoot, &s.Status, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, err
		}
		subs = append(subs, s)
	}
	return subs, rows.Err()
}

// ListByAccount returns the account's live subdomains of live domains.
func (r *SubdomainRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.Subdomain, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT s.id, s.domain_id, s.account_id, s.prefix, s.document_root, s.status, s.created_at, s.updated_at
		 FROM subdomains s JOIN domains d ON d.id = s.domain_id
		 WHERE s.account_id=$1 AND s.status!='deleted' AND d.status!='deleted'
		 ORDER BY s.prefix, s.id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var subs []models.Subdomain
	for rows.Next() {
		var s models.Subdomain
		if err := rows.Scan(&s.ID, &s.DomainID, &s.AccountID, &s.Prefix,
			&s.DocumentRoot, &s.Status, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, err
		}
		subs = append(subs, s)
	}
	return subs, rows.Err()
}

// ActiveFQDNExists reports whether a non-deleted subdomain of a
// non-deleted domain answers to fqdn (lower-case, canonical).
func (r *SubdomainRepo) ActiveFQDNExists(ctx context.Context, fqdn string) (bool, error) {
	return canonicalHostnameIn(ctx, r.db, `SELECT s.prefix || '.' || btrim(d.name, $1)
        FROM subdomains s JOIN domains d ON d.id = s.domain_id
        WHERE s.status != 'deleted' AND d.status != 'deleted'`, []string{fqdn}, mailDomainWhitespace)
}

func (r *SubdomainRepo) Create(ctx context.Context, s *models.Subdomain) error {
	return withDomainNameWrite(ctx, r.db, s.AccountID, func(query DBTX) error {
		if s.Status != models.DomainStatusDeleted {
			// Lock the parent until the insert commits, so domain removal
			// either sees this subdomain or finishes first and prevents it.
			parent, err := NewDomainRepo(query).FindByIDForUpdate(ctx, s.DomainID)
			if err != nil {
				return fmt.Errorf("load subdomain parent: %w", err)
			}
			if parent == nil || parent.Status == models.DomainStatusDeleted || parent.AccountID != s.AccountID {
				return fmt.Errorf("subdomain parent is not a live domain of the account: %w", sql.ErrNoRows)
			}
			name := domainname.LookupNames([]string{s.Prefix + "." + strings.TrimSpace(parent.Name)})[0]
			if err := NewDomainRepo(query).CheckNameAvailable(ctx, s.AccountID, name); err != nil {
				return err
			}
		}
		return query.QueryRowContext(ctx,
			`INSERT INTO subdomains (domain_id, account_id, prefix, document_root, status)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id, created_at, updated_at`,
			s.DomainID, s.AccountID, s.Prefix, s.DocumentRoot, s.Status,
		).Scan(&s.ID, &s.CreatedAt, &s.UpdatedAt)
	})
}

func (r *SubdomainRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Subdomain, error) {
	var s models.Subdomain
	err := r.db.QueryRowContext(ctx,
		`SELECT id, domain_id, account_id, prefix, document_root, status, created_at, updated_at
		 FROM subdomains WHERE id=$1`, id,
	).Scan(&s.ID, &s.DomainID, &s.AccountID, &s.Prefix, &s.DocumentRoot, &s.Status, &s.CreatedAt, &s.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &s, err
}

func (r *SubdomainRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE subdomains SET status='deleted', updated_at=NOW() WHERE id=$1`, id)
	return err
}

// CountByAccount counts the account's live subdomains. A subdomain under a
// removed domain is not live, even on a row that predates removal
// cascading to subdomains.
func (r *SubdomainRepo) CountByAccount(ctx context.Context, accountID uuid.UUID) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM subdomains s JOIN domains d ON d.id = s.domain_id
		 WHERE s.account_id=$1 AND s.status!='deleted' AND d.status!='deleted'`, accountID,
	).Scan(&count)
	return count, err
}
