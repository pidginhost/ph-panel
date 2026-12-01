DROP INDEX IF EXISTS idx_domains_name_active;
ALTER TABLE domains ADD CONSTRAINT domains_name_key UNIQUE (name);
