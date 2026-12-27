package repo

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// accountHasLiveSite is the condition that a live domain of the account a.id
// has a static site with a live version.
const accountHasLiveSite = `EXISTS (SELECT 1 FROM static_sites s JOIN domains d ON d.id = s.domain_id
		                WHERE d.account_id = a.id AND d.status <> 'deleted' AND s.active_release IS NOT NULL)`

// AccountHasLive reports whether a domain of accountID has a static site
// with a live version.
func (r *StaticSiteRepo) AccountHasLive(ctx context.Context, accountID uuid.UUID) (bool, error) {
	var live bool
	if err := r.db.QueryRowContext(ctx, `SELECT `+accountHasLiveSite+` FROM (SELECT $1::uuid AS id) a`, accountID).Scan(&live); err != nil {
		return false, fmt.Errorf("look up live static sites of account %s: %w", accountID, err)
	}
	return live, nil
}

// AccountFolders lists, as stored or relative to the home, the folders the
// static sites of accountID's live domains need besides their document
// roots: the root from before the first deploy, and sites/<domain> of every
// domain whose site is on or that had a version which was not removed. The
// domain except is left out.
func (r *StaticSiteRepo) AccountFolders(ctx context.Context, accountID, except uuid.UUID) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT s.previous_document_root
		  FROM static_sites s JOIN domains d ON d.id = s.domain_id
		 WHERE d.account_id = $1 AND d.id <> $2 AND d.status <> 'deleted' AND s.previous_document_root IS NOT NULL
		UNION ALL
		SELECT 'sites/' || d.name
		  FROM domains d
		 WHERE d.account_id = $1 AND d.id <> $2 AND d.status <> 'deleted'
		   AND (EXISTS (SELECT 1 FROM static_sites s WHERE s.domain_id = d.id)
		     OR EXISTS (SELECT 1 FROM static_deploys p
		                 WHERE p.domain_id = d.id AND p.finish_seq IS NOT NULL AND p.state <> 'removed'))`, accountID, except)
	if err != nil {
		return nil, fmt.Errorf("list the static site folders of account %s: %w", accountID, err)
	}
	defer rows.Close() //nolint:errcheck
	var folders []string
	for rows.Next() {
		var folder string
		if err := rows.Scan(&folder); err != nil {
			return nil, fmt.Errorf("scan static site folder: %w", err)
		}
		folders = append(folders, folder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the static site folders of account %s: %w", accountID, err)
	}
	return folders, nil
}

// StaticSiteRoots are the document roots of a domain with a static site, or
// parked on one, as stored.
type StaticSiteRoots struct {
	Domain               string
	HomeDir              string
	DocumentRoot         string
	PreviousDocumentRoot *string
}

// AccountRoots lists the live domains of accountID whose static site is on,
// and those parked on them.
func (r *StaticSiteRepo) AccountRoots(ctx context.Context, accountID uuid.UUID) ([]StaticSiteRoots, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.name, a.home_dir, d.document_root, s.previous_document_root
		  FROM domains d
		  JOIN accounts a ON a.id = d.account_id
		  JOIN static_sites s ON s.domain_id = COALESCE(d.alias_target_domain_id, d.id)
		 WHERE d.account_id = $1 AND d.status <> 'deleted'
		 ORDER BY lower(d.name)`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list the static sites of account %s: %w", accountID, err)
	}
	defer rows.Close() //nolint:errcheck
	var out []StaticSiteRoots
	for rows.Next() {
		var s StaticSiteRoots
		if err := rows.Scan(&s.Domain, &s.HomeDir, &s.DocumentRoot, &s.PreviousDocumentRoot); err != nil {
			return nil, fmt.Errorf("scan static site of account %s: %w", accountID, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the static sites of account %s: %w", accountID, err)
	}
	return out, nil
}
