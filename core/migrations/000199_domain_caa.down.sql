DELETE FROM dns_records WHERE type = 'CAA' AND managed;
DELETE FROM system_settings WHERE key LIKE 'dns.caa.%';
ALTER TABLE domains DROP COLUMN caa_enabled;
