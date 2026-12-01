-- A whitelabel client hostname decides whose branding the panel serves to
-- anyone who opens that name, and hostnames are case-insensitive. Claims are
-- stored in lowercase with no trailing dot and are unique in any case.
--
-- The old index is case-sensitive, and normalizing can make two rows equal,
-- so it goes first; the new index is built once duplicates are resolved.
DROP INDEX IF EXISTS idx_whitelabel_hostname;

UPDATE whitelabel_settings
   SET client_hostname = lower(rtrim(btrim(client_hostname), '.'))
 WHERE client_hostname <> lower(rtrim(btrim(client_hostname), '.'));

-- Only owners and resellers own whitelabel settings. A tenant row could only
-- be written while the API still accepted tenants; drop its claim so it
-- cannot hold a name an owner or reseller needs.
UPDATE whitelabel_settings w
   SET client_hostname = ''
  FROM users u
 WHERE u.id = w.user_id
   AND u.role NOT IN ('owner', 'reseller')
   AND w.client_hostname <> '';

-- Claims that differed only in case now collide. Keep one per name: the
-- owner's, otherwise the oldest.
WITH ranked AS (
    SELECT w.id,
           row_number() OVER (
               PARTITION BY w.client_hostname
               ORDER BY (u.role = 'owner') DESC, w.created_at, w.id
           ) AS claim_rank
      FROM whitelabel_settings w
      JOIN users u ON u.id = w.user_id
     WHERE w.client_hostname <> ''
)
UPDATE whitelabel_settings w
   SET client_hostname = ''
  FROM ranked
 WHERE ranked.id = w.id
   AND ranked.claim_rank > 1;

CREATE UNIQUE INDEX idx_whitelabel_client_hostname_lower
    ON whitelabel_settings (lower(client_hostname))
 WHERE client_hostname <> '';
