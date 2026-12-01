-- Per-tenant cron jobs (GL #42). Agent renders to /etc/cron.d/phpanel-<user>.
CREATE TABLE cron_jobs (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id   UUID NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    schedule     VARCHAR(255) NOT NULL,
    command      TEXT NOT NULL,
    comment      VARCHAR(255) NOT NULL DEFAULT '',
    enabled      BOOLEAN NOT NULL DEFAULT true,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_cron_jobs_account ON cron_jobs (account_id);
