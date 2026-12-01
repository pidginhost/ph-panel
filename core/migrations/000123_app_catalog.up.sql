CREATE TABLE IF NOT EXISTS app_catalog (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug        VARCHAR(64)  NOT NULL,
    name        VARCHAR(128) NOT NULL,
    version     VARCHAR(32)  NOT NULL,
    category    VARCHAR(64)  NOT NULL DEFAULT '',
    icon        VARCHAR(255) NOT NULL DEFAULT '',
    description TEXT         NOT NULL DEFAULT '',
    enabled     BOOLEAN      NOT NULL DEFAULT TRUE,
    manifest    JSONB        NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT now(),
    UNIQUE(slug)
);
CREATE INDEX IF NOT EXISTS idx_app_catalog_enabled ON app_catalog(enabled);
