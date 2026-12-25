package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

const staticSiteColumns = `domain_id, spa_mode, previous_document_root, active_release, confirmed, created_at, updated_at`

// StaticSiteRepo stores which domains have static hosting turned on.
type StaticSiteRepo struct {
	db DBTX
}

func NewStaticSiteRepo(db DBTX) *StaticSiteRepo {
	return &StaticSiteRepo{db: db}
}

// Find returns the domain's static site, or nil when the feature is off.
func (r *StaticSiteRepo) Find(ctx context.Context, domainID uuid.UUID) (*models.StaticSite, error) {
	return r.find(ctx, domainID, "")
}

// FindForUpdate is Find with the row locked until the caller's transaction
// ends.
func (r *StaticSiteRepo) FindForUpdate(ctx context.Context, domainID uuid.UUID) (*models.StaticSite, error) {
	return r.find(ctx, domainID, " FOR UPDATE")
}

func (r *StaticSiteRepo) find(ctx context.Context, domainID uuid.UUID, lock string) (*models.StaticSite, error) {
	var s models.StaticSite
	// #nosec G202 -- lock is one of two fixed clauses; the id is a bind parameter
	err := r.db.QueryRowContext(ctx, `SELECT `+staticSiteColumns+` FROM static_sites WHERE domain_id=$1`+lock, domainID).
		Scan(&s.DomainID, &s.SPAMode, &s.PreviousDocumentRoot, &s.ActiveRelease, &s.Confirmed, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load static site of %s: %w", domainID, err)
	}
	return &s, nil
}

// Upsert turns the feature on for s.DomainID, or stores every field of s
// over the existing row.
func (r *StaticSiteRepo) Upsert(ctx context.Context, s *models.StaticSite) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO static_sites (domain_id, spa_mode, previous_document_root, active_release, confirmed)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (domain_id) DO UPDATE SET
		    spa_mode = EXCLUDED.spa_mode,
		    previous_document_root = EXCLUDED.previous_document_root,
		    active_release = EXCLUDED.active_release,
		    confirmed = EXCLUDED.confirmed,
		    updated_at = NOW()
		RETURNING created_at, updated_at`,
		s.DomainID, s.SPAMode, s.PreviousDocumentRoot, uuidOrNil(s.ActiveRelease), s.Confirmed,
	).Scan(&s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store static site of %s: %w", s.DomainID, err)
	}
	return nil
}

// Delete turns the feature off. Deleting a site that is off is not an error.
func (r *StaticSiteRepo) Delete(ctx context.Context, domainID uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM static_sites WHERE domain_id=$1`, domainID); err != nil {
		return fmt.Errorf("delete static site of %s: %w", domainID, err)
	}
	return nil
}

// FindLive returns domainID with its static site when it is a live domain of
// accountID with a live version or a dedicated static placeholder, otherwise nil.
func (r *StaticSiteRepo) FindLive(ctx context.Context, accountID, domainID uuid.UUID) (*models.LiveStaticSite, error) {
	var s models.LiveStaticSite
	err := r.db.QueryRowContext(ctx, `
		SELECT d.name, d.type, COALESCE(d.document_root, ''), COALESCE(a.home_dir, ''), s.spa_mode,
            COALESCE(s.active_release,'00000000-0000-0000-0000-000000000000'::uuid),
            a.kind,s.canonical_name,s.active_release IS NULL,
            ARRAY(SELECT p.name FROM domains p WHERE a.kind='static' AND p.account_id=a.id
                  AND p.alias_target_domain_id=d.id AND p.status<>'deleted' AND p.type='parked' ORDER BY p.name)
        FROM static_sites s
		JOIN domains d ON d.id = s.domain_id
		JOIN accounts a ON a.id = d.account_id
		WHERE s.domain_id = $1 AND d.account_id = $2 AND d.status <> 'deleted' AND (s.active_release IS NOT NULL OR a.kind='static')`,
		domainID, accountID,
	).Scan(&s.Name, &s.Type, &s.DocumentRoot, &s.HomeDir, &s.SPAMode, &s.ActiveRelease,
		&s.AccountKind, &s.CanonicalName, &s.Placeholder, pq.Array(&s.Aliases))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load live static site of %s: %w", domainID, err)
	}
	return &s, nil
}

// abandonedStaticSites are the sites ListAbandoned returns, without their
// age.
const abandonedStaticSites = `
		FROM static_sites s
		JOIN domains d ON d.id = s.domain_id
		JOIN accounts a ON a.id = d.account_id
		WHERE NOT s.confirmed AND s.previous_document_root IS NOT NULL
		  AND d.status <> 'deleted' AND a.status = 'active' AND NOT a.billing_hold
		  AND NOT EXISTS (SELECT 1 FROM static_deploys p WHERE p.domain_id = s.domain_id AND p.state = 'applying')
		  AND NOT EXISTS (SELECT 1 FROM static_activations v WHERE v.domain_id = s.domain_id AND v.running_until IS NOT NULL)`

// ListAbandoned returns the sites whose switch, or its undoing, was left
// unfinished: not confirmed, with a previous document root, unchanged for
// age, and with no applying deploy or unfinished activation, which finishes
// it. Those of an account that is not active or on billing hold wait for it, as its deploys do.
func (r *StaticSiteRepo) ListAbandoned(ctx context.Context, age time.Duration) ([]models.StaticSite, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT s.domain_id, s.spa_mode, s.previous_document_root, s.active_release, s.confirmed, s.created_at, s.updated_at`+
		abandonedStaticSites+` AND s.updated_at < NOW() - $1::interval
		ORDER BY s.updated_at`, intervalArg(age))
	if err != nil {
		return nil, fmt.Errorf("list abandoned static site switches: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.StaticSite
	for rows.Next() {
		var s models.StaticSite
		if err := rows.Scan(&s.DomainID, &s.SPAMode, &s.PreviousDocumentRoot, &s.ActiveRelease, &s.Confirmed,
			&s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan abandoned static site switch: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list abandoned static site switches: %w", err)
	}
	return out, nil
}

// StillAbandoned reports whether listed, as ListAbandoned returned it, was
// not changed since and got no applying deploy or activation. The caller holds the
// site's row, and with it every finish of a deploy of the site.
func (r *StaticSiteRepo) StillAbandoned(ctx context.Context, listed models.StaticSite) (bool, error) {
	var still bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+abandonedStaticSites+`
		  AND s.domain_id = $1 AND s.updated_at = $2 AND s.active_release IS NOT DISTINCT FROM $3)`,
		listed.DomainID, listed.UpdatedAt, uuidOrNil(listed.ActiveRelease)).Scan(&still)
	if err != nil {
		return false, fmt.Errorf("look up the abandoned switch of %s: %w", listed.DomainID, err)
	}
	return still, nil
}

// LockOfAccount locks the static_sites rows of the account's domains, in one
// order. Who deletes the account calls it before locking the account, as a
// switch of a site locks the site's row first.
func (r *StaticSiteRepo) LockOfAccount(ctx context.Context, accountID uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `SELECT 1 FROM static_sites
		WHERE domain_id IN (SELECT id FROM domains WHERE account_id=$1)
		ORDER BY domain_id FOR UPDATE`, accountID); err != nil {
		return fmt.Errorf("lock the static sites of account %s: %w", accountID, err)
	}
	return nil
}

// MarkAccount records, for good, that a site of accountID was switched. A
// version made over SFTP leaves no deploy behind that would tell.
func (r *StaticSiteRepo) MarkAccount(ctx context.Context, accountID uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE accounts SET had_static_site=TRUE WHERE id=$1 AND NOT had_static_site`, accountID); err != nil {
		return fmt.Errorf("mark account %s as having a static site: %w", accountID, err)
	}
	return nil
}

// AccountHasAny reports whether any domain of accountID has static hosting
// turned on, or ever had a deploy or a live version.
func (r *StaticSiteRepo) AccountHasAny(ctx context.Context, accountID uuid.UUID) (bool, error) {
	var found bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM static_sites s JOIN domains d ON d.id = s.domain_id WHERE d.account_id = $1)
		    OR EXISTS (SELECT 1 FROM static_deploys WHERE account_id = $1)
		    OR EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND had_static_site)`, accountID).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look up static sites of account %s: %w", accountID, err)
	}
	return found, nil
}
