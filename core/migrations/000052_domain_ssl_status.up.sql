-- SSL status detail (GL #33). The agent's renewer parses these out
-- of every newly-issued cert and emits them on the cert_renewed
-- event; the panel's control.ReportEvents handler rolls them onto
-- the matching domain so admins + tenants can see "this cert
-- expires in N days, issued by Let's Encrypt R3" without having
-- to ssh into a node.
--
-- ssl_expires_at already exists from migration #4; this migration
-- adds the issuer + fingerprint columns plus an index for the
-- "expiring soon" view.
ALTER TABLE domains
    ADD COLUMN ssl_issuer      VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN ssl_fingerprint VARCHAR(95)  NOT NULL DEFAULT '';
-- 95 chars: "sha256:" + 64 hex chars + room for a colon-separated
-- representation if we ever switch off the bare hex format.

-- Helps the alerting evaluator's "expiring soon" rule + the admin
-- Domains page filter without requiring a full table scan.
CREATE INDEX IF NOT EXISTS idx_domains_ssl_expires_at
    ON domains (ssl_expires_at)
    WHERE ssl_expires_at IS NOT NULL AND status != 'deleted';
