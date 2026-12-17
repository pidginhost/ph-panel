-- The folder an app was installed into, exactly as the install sent it to
-- the node. Uninstall and the cron commands of the install use it instead
-- of the domain's current root, which can change after the install. NULL
-- means the panel does not know the folder; uninstall then refuses to
-- delete files.
--
-- wrote_nothing marks an install for which the node found an earlier
-- install of the app in the folder and wrote nothing. The files there are
-- not this install's, so its uninstall removes only the record.
--
-- Neither column rewrites the table, and a panel of the previous version
-- keeps working: it names its columns and leaves these at their defaults.
ALTER TABLE installed_apps
    ADD COLUMN document_root TEXT,
    ADD COLUMN wrote_nothing BOOLEAN NOT NULL DEFAULT false;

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
--   none and the current root cannot or need not come from a change:
--     an absolute path inside the account's home, as the main domain and
--     imported domains get. The only writer of root changes, the account
--     document-root endpoint, has refused absolute paths since it exists
--     and stores home-relative ones, so such a root is the first one;
--     a home-relative root the panel gives a new domain: public_html
--     (blank folder), public_html/<domain> (suggested folder), or empty,
--     which the node reads as public_html.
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
                      '', 'public_html', 'public_html/' || lower(d.name))
                  OR (a.home_dir LIKE '/_%'
                      AND starts_with(d.document_root, rtrim(a.home_dir, '/') || '/'))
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
