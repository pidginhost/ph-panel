-- Restoring the full constraints fails while a deleted row and a live row
-- share a name. That is deliberate: resolving it means deleting history
-- rows (and, for mailboxes, their webmail data), which a rollback must not
-- do silently.
DROP INDEX IF EXISTS idx_subdomains_domain_prefix_active;
ALTER TABLE subdomains ADD CONSTRAINT subdomains_domain_id_prefix_key UNIQUE (domain_id, prefix);

DROP INDEX IF EXISTS idx_email_accounts_domain_local_part_active;
ALTER TABLE email_accounts ADD CONSTRAINT email_accounts_domain_id_local_part_key UNIQUE (domain_id, local_part);
