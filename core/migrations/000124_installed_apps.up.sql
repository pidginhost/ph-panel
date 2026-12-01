CREATE TABLE IF NOT EXISTS installed_apps (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id   uuid NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain_id    uuid NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    app_slug     VARCHAR(64)  NOT NULL,
    app_version  VARCHAR(32)  NOT NULL,
    install_path TEXT         NOT NULL DEFAULT '',
    database_id  uuid REFERENCES databases(id) ON DELETE SET NULL,
    status       VARCHAR(32)  NOT NULL DEFAULT 'installed',
    url          TEXT         NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_installed_apps_domain_path
    ON installed_apps(domain_id, install_path);
CREATE INDEX IF NOT EXISTS idx_installed_apps_account ON installed_apps(account_id);
