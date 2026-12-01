ALTER TABLE whitelabel_settings ADD COLUMN client_hostname TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_whitelabel_hostname ON whitelabel_settings (client_hostname) WHERE client_hostname != '';
