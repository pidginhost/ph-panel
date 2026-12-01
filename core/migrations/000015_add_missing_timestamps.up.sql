-- Add missing timestamp columns for consistency across all models.

-- email_forwarders: missing updated_at
ALTER TABLE email_forwarders ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

-- api_tokens: missing updated_at
ALTER TABLE api_tokens ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

-- app_registry: missing both created_at and updated_at
ALTER TABLE app_registry ADD COLUMN created_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
ALTER TABLE app_registry ADD COLUMN updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

-- preferences: missing created_at
ALTER TABLE preferences ADD COLUMN created_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
