-- Remove the demo reseller and account user created by the historical
-- 000014 migration. A row is deleted only while every seeded identity
-- field is unchanged and the user has never logged in. Rows that retain
-- the published password hash but were repurposed are suspended below
-- instead of being destroyed.
--
-- users.status and users.updated_at are deliberately NOT part of the
-- identity match. The published credential was first mitigated in place
-- by suspending both rows, which moved updated_at; treating that as
-- "repurposed" would leave the seed rows on every panel that already
-- applied the stop-gap. last_login_at plus the dependency checks below
-- are what prove the identity was never used.

-- Delete the seeded account only when its row is unchanged and no table
-- references it. Creating a domain, mailbox, database, or other resource
-- does not update accounts.updated_at, so row fields alone cannot prove
-- that cascading the account is safe.
DO $cleanup$
DECLARE
    seed_account_id UUID;
    account_fk RECORD;
    has_dependent_rows BOOLEAN;
BEGIN
    FOR seed_account_id IN
        SELECT a.id
          FROM accounts a
          JOIN users u ON u.id = a.user_id
          JOIN users r ON r.id = u.parent_id
          JOIN plans p ON p.id = a.plan_id
         WHERE r.email = 'reseller@demo.local'
           AND r.username = 'demo_reseller'
           AND r.password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
           AND r.role = 'reseller'
           AND r.display_name = 'Demo Reseller'
           AND r.last_login_at IS NULL
           AND r.plan_id IS NULL
           AND r.totp_secret IS NULL
           AND r.totp_enabled = FALSE
           AND r.backup_codes IS NULL
           AND r.allowed_node_ids IS NULL
           AND u.email = 'user@demo.local'
           AND u.username = 'demo_user'
           AND u.password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
           AND u.role = 'account'
           AND u.display_name = 'Demo User'
           AND u.last_login_at IS NULL
           AND u.plan_id IS NULL
           AND u.totp_secret IS NULL
           AND u.totp_enabled = FALSE
           AND u.backup_codes IS NULL
           AND u.allowed_node_ids IS NULL
           AND p.name = 'Starter'
           AND p.description = 'Default starter plan'
           AND p.disk_space_mb = 1024
           AND p.bandwidth_mb = 10240
           AND p.memory_mb = 0
           AND p.cpu_cores = 0
           AND p.max_domains = 1
           AND p.max_subdomains = 5
           AND p.max_parked_domains = 0
           AND p.max_email_accounts = 5
           AND p.max_email_forwarders = 10
           AND p.max_email_lists = 0
           AND p.email_quota_mb = 250
           AND p.max_databases = 1
           AND p.max_database_users = 1
           AND p.apps_enabled = ARRAY['file-manager', 'db-manager', 'webmail', 'dns-manager']::text[]
           AND p.is_default = TRUE
           AND p.created_by IS NULL
           AND p.cpu_limit = 800
           AND p.pmem_mb = 6144
           AND p.vmem_mb = 0
           AND p.max_entry_procs = 40
           AND p.nproc = 200
           AND p.io_limit = 0
           AND p.iops_limit = 1024
           AND p.inodes_soft = 0
           AND p.inodes_hard = 0
           AND p.mysql_cpu_limit = 0
           AND p.mysql_io_limit = 0
           AND p.dedicated_ip = FALSE
           AND p.outbound_mail_per_hour = 0
           AND p.redis_max_memory_mb = 0
           AND p.created_at = p.updated_at
           AND a.main_domain = 'demo.example.com'
           AND a.home_dir = '/home/demo_user'
           AND a.status = 'active'
           AND a.node_id IS NULL
           AND a.db_cluster_id IS NULL
           AND a.disk_used_mb = 0
           AND a.bandwidth_used_mb = 0
           AND a.cpu_pct_5min = 0
           AND a.concurrent_procs = 0
           AND a.error_count_5min = 0
           AND a.memory_used_mb = 0
           AND a.memory_limit_mb = 0
           AND a.override_disk_space_mb IS NULL
           AND a.override_bandwidth_mb IS NULL
           AND a.override_max_domains IS NULL
           AND a.override_max_subdomains IS NULL
           AND a.override_max_email_accounts IS NULL
           AND a.override_max_databases IS NULL
           AND a.override_redis_max_memory_mb IS NULL
           AND a.redis_used_mb = 0
           AND a.runtime_name = 'php'
           AND a.runtime_version = '8.4'
           AND a.php_ini_overrides = '{}'::jsonb
           AND a.spam_filter_mode = 'standard'
           AND a.spam_subject_prefix = '[SPAM]'
           AND a.spam_allowlist = '{}'::text[]
           AND a.spam_blocklist = '{}'::text[]
           AND a.spam_score_threshold = 0
           AND a.created_at = a.updated_at
           FOR UPDATE OF a
    LOOP
        has_dependent_rows := FALSE;
        FOR account_fk IN
            SELECT c.conrelid::regclass AS table_name,
                   a.attname AS column_name
              FROM pg_constraint c
              JOIN pg_attribute a
                ON a.attrelid = c.conrelid
               AND a.attnum = c.conkey[1]
             WHERE c.contype = 'f'
               AND c.confrelid = 'accounts'::regclass
               AND cardinality(c.conkey) = 1
        LOOP
            EXECUTE format(
                'SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)',
                account_fk.table_name,
                account_fk.column_name
            ) INTO has_dependent_rows USING seed_account_id;
            EXIT WHEN has_dependent_rows;
        END LOOP;

        IF NOT has_dependent_rows THEN
            DELETE FROM accounts WHERE id = seed_account_id;
        END IF;
    END LOOP;
END
$cleanup$;

-- Keep real tenants created below the untouched reseller. Move their
-- ownership and hierarchy to a current owner, preferring the reseller's
-- original parent when that parent is not another published seed. If no
-- safe owner exists, the references keep the seed rows in place and the
-- final update suspends them.
WITH seed_reseller AS (
    SELECT id, parent_id
      FROM users
     WHERE email = 'reseller@demo.local'
       AND username = 'demo_reseller'
       AND password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
       AND role = 'reseller'
       AND display_name = 'Demo Reseller'
       AND last_login_at IS NULL
       AND plan_id IS NULL
       AND totp_secret IS NULL
       AND totp_enabled = FALSE
       AND backup_codes IS NULL
       AND allowed_node_ids IS NULL
       AND parent_id IS NOT NULL
), replacement_owner AS (
    SELECT r.id AS reseller_id,
           COALESCE(
               (SELECT p.id
                  FROM users p
                 WHERE p.id = r.parent_id
                   AND p.role = 'owner'
                   AND p.status = 'active'
                   AND p.password_hash NOT IN (
                       '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe',
                       '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
                   )),
               (SELECT o.id
                  FROM users o
                 WHERE o.role = 'owner'
                   AND o.status = 'active'
                   AND o.password_hash NOT IN (
                       '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe',
                       '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
                   )
                 ORDER BY o.created_at, o.id
                 LIMIT 1)
           ) AS owner_id
      FROM seed_reseller r
)
UPDATE accounts a
   SET reseller_id = r.owner_id,
       updated_at = NOW()
  FROM replacement_owner r
 WHERE a.reseller_id = r.reseller_id
   AND r.owner_id IS NOT NULL;

WITH seed_reseller AS (
    SELECT id, parent_id
      FROM users
     WHERE email = 'reseller@demo.local'
       AND username = 'demo_reseller'
       AND password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
       AND role = 'reseller'
       AND display_name = 'Demo Reseller'
       AND last_login_at IS NULL
       AND plan_id IS NULL
       AND totp_secret IS NULL
       AND totp_enabled = FALSE
       AND backup_codes IS NULL
       AND allowed_node_ids IS NULL
       AND parent_id IS NOT NULL
), replacement_owner AS (
    SELECT r.id AS reseller_id,
           COALESCE(
               (SELECT p.id
                  FROM users p
                 WHERE p.id = r.parent_id
                   AND p.role = 'owner'
                   AND p.status = 'active'
                   AND p.password_hash NOT IN (
                       '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe',
                       '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
                   )),
               (SELECT o.id
                  FROM users o
                 WHERE o.role = 'owner'
                   AND o.status = 'active'
                   AND o.password_hash NOT IN (
                       '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe',
                       '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
                   )
                 ORDER BY o.created_at, o.id
                 LIMIT 1)
           ) AS owner_id
      FROM seed_reseller r
), seed_account_user AS (
    SELECT u.id
      FROM users u
      JOIN seed_reseller r ON r.id = u.parent_id
     WHERE u.email = 'user@demo.local'
       AND u.username = 'demo_user'
       AND u.password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
       AND u.role = 'account'
       AND u.display_name = 'Demo User'
       AND u.last_login_at IS NULL
       AND u.plan_id IS NULL
       AND u.totp_secret IS NULL
       AND u.totp_enabled = FALSE
       AND u.backup_codes IS NULL
       AND u.allowed_node_ids IS NULL
)
UPDATE users u
   SET parent_id = r.owner_id,
       updated_at = NOW()
  FROM replacement_owner r
 WHERE u.parent_id = r.reseller_id
   AND r.owner_id IS NOT NULL
   AND (
       u.id NOT IN (SELECT id FROM seed_account_user)
       OR EXISTS (SELECT 1 FROM accounts a WHERE a.user_id = u.id OR a.reseller_id = u.id)
       OR EXISTS (SELECT 1 FROM users child WHERE child.parent_id = u.id)
       OR EXISTS (SELECT 1 FROM plans p WHERE p.created_by = u.id)
   );

WITH seed_reseller AS (
    SELECT id, parent_id
      FROM users
     WHERE email = 'reseller@demo.local'
       AND username = 'demo_reseller'
       AND password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
       AND role = 'reseller'
       AND display_name = 'Demo Reseller'
       AND last_login_at IS NULL
       AND plan_id IS NULL
       AND totp_secret IS NULL
       AND totp_enabled = FALSE
       AND backup_codes IS NULL
       AND allowed_node_ids IS NULL
       AND parent_id IS NOT NULL
), replacement_owner AS (
    SELECT r.id AS reseller_id,
           COALESCE(
               (SELECT p.id
                  FROM users p
                 WHERE p.id = r.parent_id
                   AND p.role = 'owner'
                   AND p.status = 'active'
                   AND p.password_hash NOT IN (
                       '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe',
                       '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
                   )),
               (SELECT o.id
                  FROM users o
                 WHERE o.role = 'owner'
                   AND o.status = 'active'
                   AND o.password_hash NOT IN (
                       '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe',
                       '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
                   )
                 ORDER BY o.created_at, o.id
                 LIMIT 1)
           ) AS owner_id
      FROM seed_reseller r
)
UPDATE plans p
   SET created_by = r.owner_id,
       updated_at = NOW()
 FROM replacement_owner r
 WHERE p.created_by = r.reseller_id
   AND r.owner_id IS NOT NULL;

-- Audit log and webhook actors are retained with user_id set to NULL.
-- API tokens, preferences, and whitelabel settings are evidence that a
-- seed identity was used, so preserve and suspend that user instead of
-- cascading those rows away.
DELETE FROM users u
 WHERE u.email = 'user@demo.local'
   AND u.username = 'demo_user'
   AND u.password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
   AND u.role = 'account'
   AND u.display_name = 'Demo User'
   AND u.last_login_at IS NULL
   AND u.plan_id IS NULL
   AND u.totp_secret IS NULL
   AND u.totp_enabled = FALSE
   AND u.backup_codes IS NULL
   AND u.allowed_node_ids IS NULL
   AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.user_id = u.id OR a.reseller_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM users child WHERE child.parent_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM plans p WHERE p.created_by = u.id)
   AND NOT EXISTS (SELECT 1 FROM api_tokens t WHERE t.user_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM preferences p WHERE p.user_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM whitelabel_settings w WHERE w.user_id = u.id);

DELETE FROM users u
 WHERE u.email = 'reseller@demo.local'
   AND u.username = 'demo_reseller'
   AND u.password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK'
   AND u.role = 'reseller'
   AND u.display_name = 'Demo Reseller'
   AND u.last_login_at IS NULL
   AND u.plan_id IS NULL
   AND u.totp_secret IS NULL
   AND u.totp_enabled = FALSE
   AND u.backup_codes IS NULL
   AND u.allowed_node_ids IS NULL
   AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.user_id = u.id OR a.reseller_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM users child WHERE child.parent_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM plans p WHERE p.created_by = u.id)
   AND NOT EXISTS (SELECT 1 FROM api_tokens t WHERE t.user_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM preferences p WHERE p.user_id = u.id)
   AND NOT EXISTS (SELECT 1 FROM whitelabel_settings w WHERE w.user_id = u.id);

-- A seed row may have been renamed or attached to real data without a
-- password rotation. Preserve that data, but make the published
-- credential unusable and invalidate DB-backed authorization checks.
UPDATE users
   SET password_hash = '!disabled-published-demo-credential',
       status = 'suspended',
       updated_at = NOW()
 WHERE password_hash = '$2a$10$L5XhtFMyZgfBzcO1eJgO6.KBC5EOs/ZKfDlitqKYF5jWLR5LwYkFK';
