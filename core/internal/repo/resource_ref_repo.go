package repo

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// ResourceRef is one resource the panel expects an agent to hold, named the
// way the agent's ListResources names it.
type ResourceRef struct {
	AccountID    uuid.UUID
	ResourceType string
	ResourceID   string
}

// panelResourcesSQL yields (account_id, resource_type, resource_id) for every
// live panel row of each kind the agent reports. resource_id reproduces the
// key the push hooks send to the agent: the domain name, the subdomain FQDN,
// the mailbox address, "<source>:<destination>" for a forwarder (one source
// can forward to several addresses), "<engine>:<username>" for a database
// user, and the cron job id. Ownership checks also use these rows,
// but include shared physical namespaces that the agent lists separately.
const panelResourcesSQL = `
SELECT a.id AS account_id, 'tenant' AS resource_type, a.id::text AS resource_id
  FROM accounts a
UNION ALL
SELECT d.account_id, 'domain', d.name
  FROM domains d
 WHERE d.status <> 'deleted'
UNION ALL
SELECT s.account_id, 'subdomain', s.prefix || '.' || d.name
  FROM subdomains s
  JOIN domains d ON d.id = s.domain_id
 WHERE s.status <> 'deleted'
UNION ALL
SELECT e.account_id, 'email', e.local_part || '@' || d.name
  FROM email_accounts e
  JOIN domains d ON d.id = e.domain_id
 WHERE e.status <> 'deleted'
UNION ALL
SELECT b.account_id, 'database', b.name
  FROM databases b
UNION ALL
SELECT u.account_id, 'database_user', u.engine || ':' || u.username
  FROM database_users u
UNION ALL
SELECT c.account_id, 'cron_job', c.id::text
  FROM cron_jobs c`

// A withheld forwarder still belongs to the account, but the scanner
// must not report it missing or schedule a repair for it.
const forwarderRefsSQL = `
UNION ALL
SELECT f.account_id, 'email_forwarder', f.source || ':' || f.destination
  FROM email_forwarders f`

// ResourceRefRepo reads the panel's resource inventory in agent vocabulary.
type ResourceRefRepo struct {
	db DBTX
}

func NewResourceRefRepo(db DBTX) *ResourceRefRepo {
	return &ResourceRefRepo{db: db}
}

// ListByNode returns every resource of every live account homed on nodeID.
// The static agent lists a site once, with its aliases inside the vhost.
// Only this inventory omits those names. Owners must still protect them.
func (r *ResourceRefRepo) ListByNode(ctx context.Context, nodeID uuid.UUID) ([]ResourceRef, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT res.account_id, res.resource_type, res.resource_id
		   FROM (`+panelResourcesSQL+forwarderRefsSQL+`
		     JOIN domains d ON d.id = f.domain_id AND d.account_id = f.account_id
		    WHERE d.status <> 'deleted' AND d.ownership_verified_at IS NOT NULL
		   ) res
		   JOIN accounts a ON a.id = res.account_id
		  WHERE a.node_id = $1
		    AND a.status <> 'deleted'
		    AND NOT (a.kind = 'static' AND res.resource_type = 'domain' AND EXISTS (
		        SELECT 1 FROM domains alias
		         WHERE alias.account_id = a.id AND alias.name = res.resource_id
		           AND alias.type = 'parked' AND alias.status <> 'deleted'
		    ))`,
		nodeID)
	if err != nil {
		return nil, fmt.Errorf("list resources for node %s: %w", nodeID, err)
	}
	defer rows.Close() //nolint:errcheck

	var out []ResourceRef
	for rows.Next() {
		var ref ResourceRef
		if err := rows.Scan(&ref.AccountID, &ref.ResourceType, &ref.ResourceID); err != nil {
			return nil, fmt.Errorf("scan resource ref: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate resource refs: %w", err)
	}
	return out, nil
}

// Owners returns live accounts whose artifacts an action on this resource
// could affect, on any node. Domains and subdomains share vhost paths. A
// database's owner login shares the standalone database-user namespace,
// including the mysql/mariadb engine alias. These extra ownership claims
// must not enter ListByNode: the agent does not list them as extra resources.
// Case variants also block actions on names already in use, except for a
// forwarder's remote local part, whose case belongs to the receiving server.
func (r *ResourceRefRepo) Owners(ctx context.Context, resourceType, resourceID string) ([]uuid.UUID, error) {
	types := []string{resourceType}
	if resourceType == "domain" || resourceType == "subdomain" {
		types = []string{"domain", "subdomain"}
	}
	keySQL := "lower(res.resource_id)"
	key := strings.ToLower(resourceID)
	if resourceType == "email_forwarder" {
		keySQL = `lower(split_part(res.resource_id, ':', 1)) || ':' ||
		    split_part(split_part(res.resource_id, ':', 2), '@', 1) || '@' ||
		    lower(split_part(split_part(res.resource_id, ':', 2), '@', 2))`
		source, destination, _ := strings.Cut(resourceID, ":")
		local, domain, _ := strings.Cut(destination, "@")
		key = strings.ToLower(source) + ":" + local + "@" + strings.ToLower(domain)
	}
	if resourceType == "database_user" {
		keySQL = "regexp_replace(lower(res.resource_id), '^mysql:', 'mariadb:')"
		if username, ok := strings.CutPrefix(key, "mysql:"); ok {
			key = "mariadb:" + username
		}
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT res.account_id
		   FROM (`+panelResourcesSQL+forwarderRefsSQL+`
		     UNION ALL
		     SELECT b.account_id, 'database_user', b.engine || ':' || b.username
		       FROM databases b WHERE b.username <> ''
		   ) res
		   JOIN accounts a ON a.id = res.account_id
		  WHERE a.status <> 'deleted'
		    AND res.resource_type = ANY($1::text[])
		    AND `+keySQL+` = $2
		  ORDER BY res.account_id`,
		pq.Array(types), key)
	if err != nil {
		return nil, fmt.Errorf("find owners of %s %q: %w", resourceType, resourceID, err)
	}
	defer rows.Close() //nolint:errcheck

	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan resource owner: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate resource owners: %w", err)
	}
	return out, nil
}
