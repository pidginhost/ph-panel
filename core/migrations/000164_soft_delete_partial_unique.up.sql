-- Mailboxes and subdomains are soft-deleted: the row keeps status='deleted'
-- for history while the node removes the resource. The original UNIQUE
-- constraints still counted those rows, so a deleted mailbox or subdomain
-- name could never be created again. Uniqueness now covers live rows only,
-- as 000045 did for domains.name and 000057 for users.username.
ALTER TABLE email_accounts DROP CONSTRAINT IF EXISTS email_accounts_domain_id_local_part_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_email_accounts_domain_local_part_active
    ON email_accounts(domain_id, local_part)
    WHERE status <> 'deleted';

ALTER TABLE subdomains DROP CONSTRAINT IF EXISTS subdomains_domain_id_prefix_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_subdomains_domain_prefix_active
    ON subdomains(domain_id, prefix)
    WHERE status <> 'deleted';
