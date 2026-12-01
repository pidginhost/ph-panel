DROP INDEX IF EXISTS idx_installed_apps_subdomain_path;
DROP INDEX IF EXISTS idx_installed_apps_domain_path;

CREATE UNIQUE INDEX idx_installed_apps_domain_path
    ON installed_apps(domain_id, install_path);

ALTER TABLE installed_apps DROP COLUMN subdomain_id;
