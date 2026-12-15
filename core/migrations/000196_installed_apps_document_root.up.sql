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
-- install path. Only the account API changes a domain's root, and it
-- writes an audit entry (action update, resource domain, field
-- document_root) for each change; audit_logs is never pruned. The entry is
-- written after the change commits, and the install reads the root seconds
-- before its row is stored, so a change within an hour of created_at
-- cannot be placed before or after the install and leaves the folder
-- unknown. When the last recorded root is not the domain's root, an entry
-- is missing (a failed audit write, or an edit outside the panel) and the
-- folder is unknown as well. Otherwise:
--   no change after the install: the current root;
--   changed after it: the root of the last change before it, unknown when
--   there is none (the root the domain was created with is not recorded).
WITH changes AS NOT MATERIALIZED (
    SELECT a.resource_id, a.created_at, a.details->>'document_root' AS root
    FROM audit_logs a
    WHERE a.action = 'update'
      AND a.resource_type = 'domain'
      AND a.details->>'field' = 'document_root'
), roots AS (
    SELECT i.id,
           CASE
               WHEN latest.created_at IS NULL THEN COALESCE(d.document_root, '')
               WHEN latest.root IS DISTINCT FROM COALESCE(d.document_root, '') THEN NULL
               WHEN EXISTS (
                   SELECT 1 FROM changes c
                   WHERE c.resource_id = d.id::text
                     AND c.created_at BETWEEN i.created_at - interval '1 hour'
                                          AND i.created_at + interval '1 hour'
               ) THEN NULL
               WHEN latest.created_at < i.created_at THEN COALESCE(d.document_root, '')
               ELSE earlier.root
           END AS root
    FROM installed_apps i
    JOIN domains d ON d.id = i.domain_id
    LEFT JOIN LATERAL (
        SELECT c.created_at, c.root FROM changes c
        WHERE c.resource_id = d.id::text
        ORDER BY c.created_at DESC
        LIMIT 1
    ) latest ON true
    LEFT JOIN LATERAL (
        SELECT c.root FROM changes c
        WHERE c.resource_id = d.id::text AND c.created_at < i.created_at
        ORDER BY c.created_at DESC
        LIMIT 1
    ) earlier ON true
    WHERE i.subdomain_id IS NULL
)
UPDATE installed_apps i
SET document_root = CASE
        WHEN i.install_path = '' THEN r.root
        ELSE rtrim(COALESCE(NULLIF(r.root, ''), 'public_html'), '/') || i.install_path
    END
FROM roots r
WHERE i.id = r.id
  AND r.root IS NOT NULL;
