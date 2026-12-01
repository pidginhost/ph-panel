CREATE TYPE account_status AS ENUM ('active', 'suspended', 'deleted');

CREATE TABLE accounts (
    id                          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id                     UUID NOT NULL REFERENCES users(id),
    reseller_id                 UUID NOT NULL REFERENCES users(id),
    plan_id                     UUID REFERENCES plans(id),
    main_domain                 VARCHAR(255),
    home_dir                    VARCHAR(500),
    status                      account_status NOT NULL DEFAULT 'active',
    disk_used_mb                BIGINT NOT NULL DEFAULT 0,
    bandwidth_used_mb           BIGINT NOT NULL DEFAULT 0,
    override_disk_space_mb      BIGINT,
    override_bandwidth_mb       BIGINT,
    override_max_domains        INT,
    override_max_subdomains     INT,
    override_max_email_accounts INT,
    override_max_databases      INT,
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_accounts_user ON accounts(user_id);
CREATE INDEX idx_accounts_reseller ON accounts(reseller_id);
