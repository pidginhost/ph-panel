CREATE TABLE whitelabel_settings (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    brand_name     VARCHAR(255) NOT NULL DEFAULT '',
    logo_url       TEXT NOT NULL DEFAULT '',
    primary_color  VARCHAR(7) NOT NULL DEFAULT '#4F46E5',
    contact_email  VARCHAR(255) NOT NULL DEFAULT '',
    contact_phone  VARCHAR(50) NOT NULL DEFAULT '',
    contact_url    TEXT NOT NULL DEFAULT '',
    client_url_path TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(user_id)
);

COMMENT ON TABLE whitelabel_settings IS 'Per-owner/reseller branding and contact customization';
COMMENT ON COLUMN whitelabel_settings.user_id IS 'Owner or reseller user who owns this config';
COMMENT ON COLUMN whitelabel_settings.primary_color IS 'Hex color code e.g. #4F46E5';
COMMENT ON COLUMN whitelabel_settings.client_url_path IS 'Optional custom URL path for client portal';
