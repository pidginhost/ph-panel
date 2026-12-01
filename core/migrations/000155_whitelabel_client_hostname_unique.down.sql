-- Hostnames stay normalized; only the case-insensitive index is reverted.
DROP INDEX IF EXISTS idx_whitelabel_client_hostname_lower;
CREATE UNIQUE INDEX idx_whitelabel_hostname
    ON whitelabel_settings (client_hostname)
 WHERE client_hostname != '';
