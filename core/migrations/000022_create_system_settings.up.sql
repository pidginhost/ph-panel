CREATE TABLE system_settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);

-- Seed default branding keys
INSERT INTO system_settings (key, value) VALUES
    ('branding.name', ''),
    ('branding.logo_url', ''),
    ('branding.primary_color', ''),
    ('branding.contact_email', ''),
    ('branding.contact_phone', ''),
    ('branding.contact_url', '')
ON CONFLICT (key) DO NOTHING;
