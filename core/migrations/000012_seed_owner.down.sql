-- Remove only an unused, untouched copy of the plan inserted by the up
-- migration. A plan that was edited or assigned to an account is live data.
DELETE FROM plans p
 WHERE p.name = 'Starter'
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
   AND p.max_ftp_accounts = 2
   AND p.apps_enabled = ARRAY['file-manager', 'db-manager', 'webmail', 'dns-manager']::text[]
   AND p.is_default = TRUE
   AND p.created_by IS NULL
   AND p.created_at = p.updated_at
   AND NOT EXISTS (SELECT 1 FROM accounts a WHERE a.plan_id = p.id);

-- Older binaries also inserted a published owner credential here. A
-- current install may instead contain a real operator with the same
-- email, so revoke only the historical hash and preserve the row.
UPDATE users
   SET password_hash = '!disabled-published-owner-credential',
       status = 'suspended',
       updated_at = NOW()
 WHERE password_hash = '$2a$10$lTC0f.gUdVl7hoJdVDBxJexDdv7EMj8zcxjikgOH59qYRoMMiDPRe';
