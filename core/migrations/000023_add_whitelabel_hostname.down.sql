DROP INDEX IF EXISTS idx_whitelabel_hostname;
ALTER TABLE whitelabel_settings DROP COLUMN IF EXISTS client_hostname;
