-- The folder an app was installed into, exactly as the install sent it to
-- the node. Uninstall and the cron commands of the install use it instead
-- of the domain's current root, which can change after the install. NULL
-- means the panel does not know the folder; uninstall then refuses to
-- delete files. Adding a nullable column without a default does not
-- rewrite the table, and a panel of the previous version keeps working:
-- it names its columns and leaves this one NULL.
ALTER TABLE installed_apps ADD COLUMN document_root TEXT;

-- A subdomain install was sent the subdomain's folder, which never changes.
-- An empty one would have sent the node to its default folder, the main
-- site's, so it is left unknown.
UPDATE installed_apps i
SET document_root = s.document_root
FROM subdomains s
WHERE i.subdomain_id = s.id
  AND COALESCE(s.document_root, '') <> '';

-- A domain install was sent the domain's root at that time plus the
-- install path. Only the current root is ever filled in, and only when
-- nothing suggests that it was another one at the install. Root changes
-- leave an audit entry (action update, resource domain, field
-- document_root), but entries can be missing, so the absence of one is not
-- enough. Both must hold:
--   no change is recorded since one hour before the install was stored (the
--   install reads the root before its row is stored, and the entry is
--   written after the change commits);
--   the last change before that set exactly the current root, or there is
--   none and the current root is one the panel gives a new domain: empty
--   (the node reads it as public_html), <home>/public_html (main domain),
--   public_html (blank folder) or public_html/<domain> (suggested folder).
-- Every other folder stays unknown.
WITH changes AS NOT MATERIALIZED (
    SELECT a.resource_id, a.created_at, a.details->>'document_root' AS root
    FROM audit_logs a
    WHERE a.action = 'update'
      AND a.resource_type = 'domain'
      AND a.details->>'field' = 'document_root'
), roots AS (
    SELECT i.id, COALESCE(d.document_root, '') AS root
    FROM installed_apps i
    JOIN domains d ON d.id = i.domain_id
    JOIN accounts a ON a.id = d.account_id
    LEFT JOIN LATERAL (
        SELECT c.created_at, c.root FROM changes c
        WHERE c.resource_id = d.id::text
        ORDER BY c.created_at DESC
        LIMIT 1
    ) latest ON true
    WHERE i.subdomain_id IS NULL
      AND CASE
              WHEN latest.created_at IS NULL THEN COALESCE(d.document_root, '') IN (
                  '', 'public_html', 'public_html/' || lower(d.name),
                  rtrim(a.home_dir, '/') || '/public_html')
              ELSE latest.created_at < i.created_at - interval '1 hour'
                   AND latest.root = COALESCE(d.document_root, '')
          END
)
UPDATE installed_apps i
SET document_root = CASE
        WHEN i.install_path = '' THEN r.root
        ELSE rtrim(COALESCE(NULLIF(r.root, ''), 'public_html'), '/') || i.install_path
    END
FROM roots r
WHERE i.id = r.id;
