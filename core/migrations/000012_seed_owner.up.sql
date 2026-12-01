-- Historical content seeded a default `admin@phpanel.local` user with a
-- well-known password. We removed that seed in favor of having operators
-- create their owner account during install. The Starter plan seed
-- stays so installs come up with a usable default plan. The cleanup of
-- any rows already inserted on existing deploys lives in
-- 000073_remove_seed_owner.up.sql.
INSERT INTO plans (name, description, disk_space_mb, bandwidth_mb, max_domains, max_subdomains, max_email_accounts, max_email_forwarders, max_databases, max_ftp_accounts, apps_enabled, is_default)
VALUES (
    'Starter',
    'Default starter plan',
    1024,
    10240,
    1,
    5,
    5,
    10,
    1,
    2,
    '{file-manager,db-manager,webmail,dns-manager}',
    TRUE
) ON CONFLICT (name) DO NOTHING;
