-- Per-account php.ini overrides (GL #40). API enforces whitelist + caps.
ALTER TABLE accounts
    ADD COLUMN php_ini_overrides JSONB NOT NULL DEFAULT '{}'::jsonb;
