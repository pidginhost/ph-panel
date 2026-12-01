ALTER TABLE installed_apps
    ADD COLUMN subdomain_id uuid REFERENCES subdomains(id) ON DELETE CASCADE;

-- Replace the unconditional unique index with two partial indexes:
-- one for domain-level installs (subdomain_id IS NULL),
-- one for subdomain-level installs (subdomain_id IS NOT NULL).
DROP INDEX IF EXISTS idx_installed_apps_domain_path;

CREATE UNIQUE INDEX idx_installed_apps_domain_path
    ON installed_apps(domain_id, install_path)
    WHERE subdomain_id IS NULL;

CREATE UNIQUE INDEX idx_installed_apps_subdomain_path
    ON installed_apps(subdomain_id, install_path)
    WHERE subdomain_id IS NOT NULL;
