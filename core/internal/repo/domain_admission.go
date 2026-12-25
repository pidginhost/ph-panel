package repo

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
)

// Domain and subdomain names share a namespace, including ancestor ownership.
// A unique index on either table cannot protect this read/check/write sequence.
// Hold the lock through the caller's transaction (account creation included).
func withDomainNameWrite(ctx context.Context, db DBTX, accountID uuid.UUID, write func(DBTX) error) error {
	if pool, ok := db.(*sql.DB); ok {
		tx, err := pool.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin domain admission: %w", err)
		}
		defer tx.Rollback() //nolint:errcheck
		if err := withDomainNameWrite(ctx, tx, accountID, write); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit domain admission: %w", err)
		}
		return nil
	}
	// Account first, as in the plan-limit guard. File cleanup holds this
	// lock until the wipe ends; taking the name lock first could deadlock
	// with a creator that already holds the account lock.
	if _, err := NewAccountRepo(db).FindByIDForUpdate(ctx, accountID); err != nil {
		return fmt.Errorf("lock domain account: %w", err)
	}
	if err := lockDomainNames(ctx, db); err != nil {
		return err
	}
	return write(db)
}

func lockDomainNames(ctx context.Context, db DBTX) error {
	const lockKey int64 = 0x7068646f6d61696e // "phdomain"
	if _, err := db.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
		return fmt.Errorf("lock domain admission: %w", err)
	}
	return nil
}

// CheckTransferOwnership validates the new owner in the transfer transaction.
// The caller has already locked this account and staged its new owner.
func (r *DomainRepo) CheckTransferOwnership(ctx context.Context, id uuid.UUID) error {
	return withDomainNameWrite(ctx, r.db, id, func(db DBTX) error {
		domains := NewDomainRepo(db)
		live, err := domains.ListByAccount(ctx, id)
		if err != nil {
			return err
		}
		for _, d := range live {
			if err := domains.CheckNameOwnership(ctx, id, d.Name); err != nil {
				return err
			}
		}
		return nil
	})
}

// CheckNameAvailable must be repeated under withDomainNameWrite before insert.
func (r *DomainRepo) CheckNameAvailable(ctx context.Context, accountID uuid.UUID, name string) error {
	return r.checkNameAvailable(ctx, accountID, name, false)
}

// CheckMainDomain allows selecting a domain already hosted by this account.
// The setting alone does not reserve a new name.
func (r *DomainRepo) CheckMainDomain(ctx context.Context, accountID uuid.UUID, name string) error {
	return r.checkNameAvailable(ctx, accountID, name, true)
}

func (r *DomainRepo) checkNameAvailable(ctx context.Context, accountID uuid.UUID, name string, allowHosted bool) error {
	domains, err := r.FindActiveByNames(ctx, []string{name})
	if err != nil {
		return fmt.Errorf("look up domain %q: %w", name, err)
	}
	selectingOwn := allowHosted && len(domains) == 1 && domains[0].AccountID == accountID
	if len(domains) != 0 && !selectingOwn {
		return fmt.Errorf("%w: %s", domainname.ErrTaken, name)
	}
	exists, err := NewSubdomainRepo(r.db).ActiveFQDNExists(ctx, name)
	if err != nil {
		return fmt.Errorf("look up subdomain %q: %w", name, err)
	}
	if exists {
		return fmt.Errorf("%w: %s is a subdomain", domainname.ErrTaken, name)
	}
	alias, err := canonicalHostnameIn(ctx, r.db, `SELECT 'www.' || btrim(d.name, $1)
      FROM domain_site_rules s JOIN domains d ON d.id=s.domain_id
      WHERE s.kind='canonical_name' AND d.status!='deleted'`, []string{name}, mailDomainWhitespace)
	if err != nil {
		return fmt.Errorf("look up preferred names: %w", err)
	}
	if alias {
		return fmt.Errorf("%w: %s is served by its parent domain", domainname.ErrTaken, name)
	}
	pending, err := ZoneDeletionPending(ctx, r.db, name)
	if err != nil {
		return err
	}
	if pending {
		return fmt.Errorf("%w: %s: %w", domainname.ErrTaken, name, ErrZoneDeletionPending)
	}
	return r.CheckNameOwnership(ctx, accountID, name)
}

// CheckNameOwnership checks both directions: admitting a parent after a foreign
// child must not bypass the rule enforced when the child is admitted second.
func (r *DomainRepo) CheckNameOwnership(ctx context.Context, accountID uuid.UUID, name string) error {
	names := domainname.LookupNames([]string{name})
	name = names[0]
	rows, err := r.db.QueryContext(ctx, `
        SELECT name FROM domains d
        WHERE NOT EXISTS (
          SELECT 1 FROM service_accounts mine JOIN service_accounts theirs
            ON theirs.client_id=mine.client_id AND theirs.owner=mine.owner
          WHERE mine.account_id=$1 AND theirs.account_id=d.account_id
            AND mine.wanted!='removed' AND theirs.wanted!='removed')
          AND status != 'deleted' AND account_id != $1
          AND (lower(rtrim(btrim(name, $4), '.')) = ANY($2)
               OR right(lower(rtrim(btrim(name, $4), '.')), length($3)+1) = '.' || $3
               OR octet_length(name) != char_length(name))`,
		accountID, pq.Array(domainname.Ancestors(name)), name, mailDomainWhitespace)
	if err != nil {
		return fmt.Errorf("look up ownership of %q: %w", name, err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var conflict string
		if err := rows.Scan(&conflict); err != nil {
			return fmt.Errorf("read domain ownership: %w", err)
		}
		canonical := domainname.LookupNames([]string{conflict})
		if domainname.Covers(canonical, name) || domainname.Covers(names, canonical[0]) {
			return fmt.Errorf("%w: %s overlaps %s", domainname.ErrForeignOwner, name, conflict)
		}
	}
	return rows.Err()
}

// Hostnames are operator-supplied and may mix Unicode and punycode labels.
// Comparing only a fully Unicode spelling and a fully ASCII spelling misses
// those mixtures, so canonicalise each candidate before comparing.
func canonicalHostnameIn(ctx context.Context, db DBTX, query string, names []string, args ...any) (bool, error) {
	wanted := make(map[string]bool, len(names))
	for _, name := range domainname.LookupNames(names) {
		wanted[name] = true
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if wanted[domainname.LookupNames([]string{name})[0]] {
			return true, nil
		}
	}
	return false, rows.Err()
}

// canonicalHostnameCoveredBy reports whether a canonical name returned by
// query equals name or sits under it.
func canonicalHostnameCoveredBy(ctx context.Context, db DBTX, query, name string) (bool, error) {
	parent := []string{domainname.LookupNames([]string{name})[0]}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return false, err
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return false, err
		}
		if domainname.Covers(parent, domainname.LookupNames([]string{host})[0]) {
			return true, nil
		}
	}
	return false, rows.Err()
}
