-- The folder a WordPress was installed into, exactly as the install sent it
-- to the node. The domain's root can change after the install, so uninstall
-- uses this folder and deletes nothing when it is NULL, which means that the
-- panel does not know it.
--
-- files_state is what became of the files of the install: 'written' when the
-- node finished it, 'failed' when it did not finish, 'none' when a WordPress
-- was already there and it wrote nothing, 'removing' when the node was asked
-- to remove them and did not say that it finished, 'refused' when it could
-- not and the install is still there, 'removed' when it removed them. NULL
-- means that the answer of the node is not known, as for every install from
-- before this column.
--
-- Nullable columns without a default do not rewrite the table. A panel of
-- the previous version names its columns and leaves these NULL.
ALTER TABLE databases
    ADD COLUMN document_root TEXT,
    ADD COLUMN files_state TEXT CHECK (files_state IN ('written', 'failed', 'none', 'removing', 'refused', 'removed'));

-- Only the WordPress installer links a database named wp_... to a domain,
-- with an install path that is empty or starts with a slash. Databases of
-- apps, shared, imported, adopted and hand-made ones keep NULL.
--
-- The rules are those of migration 000196. Audit entries of root changes can
-- be missing, so an older root is never taken from them. The folder is the
-- current root plus the install path, and only when both hold:
--   no change is recorded since one hour before the install;
--   the last change before that set exactly the current root, or there is
--   none and the current root is one the panel gives a new domain, or an
--   absolute one inside the home, which a root change never stores.
WITH changes AS NOT MATERIALIZED (
    SELECT a.resource_id, a.created_at, a.details->>'document_root' AS root
    FROM audit_logs a
    WHERE a.action = 'update'
      AND a.resource_type = 'domain'
      AND a.details->>'field' = 'document_root'
), certain AS (
    SELECT db.id, COALESCE(d.document_root, '') AS root
    FROM databases db
    JOIN domains d ON d.id = db.domain_id AND d.account_id = db.account_id
    JOIN accounts acc ON acc.id = d.account_id
    LEFT JOIN LATERAL (
        SELECT c.created_at, c.root FROM changes c
        WHERE c.resource_id = d.id::text
        ORDER BY c.created_at DESC
        LIMIT 1
    ) latest ON true
    WHERE d.status <> 'deleted'
      AND db.name LIKE 'wp\_%'
      AND (db.install_path = '' OR db.install_path LIKE '/%')
      AND NOT EXISTS (SELECT 1 FROM installed_apps i WHERE i.database_id = db.id)
      AND CASE
              WHEN latest.created_at IS NULL THEN
                  COALESCE(d.document_root, '') IN (
                      '', 'public_html', 'public_html/' || lower(d.name))
                  OR (acc.home_dir LIKE '/_%'
                      AND starts_with(d.document_root, rtrim(acc.home_dir, '/') || '/'))
              ELSE latest.created_at < db.created_at - interval '1 hour'
                  AND latest.root = COALESCE(d.document_root, '')
          END
)
UPDATE databases db
SET document_root = CASE
        WHEN db.install_path = '' THEN c.root
        ELSE rtrim(COALESCE(NULLIF(c.root, ''), 'public_html'), '/') || db.install_path
    END
FROM certain c
WHERE db.id = c.id;
