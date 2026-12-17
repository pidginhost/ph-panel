ALTER TABLE accounts DROP CONSTRAINT static_account_resources;
DROP TRIGGER hosting_resource_only ON cron_jobs;
DROP TRIGGER hosting_resource_only ON installed_apps;
DROP TRIGGER hosting_resource_only ON databases;
DROP TRIGGER hosting_resource_only ON database_users;
DROP TRIGGER hosting_resource_only ON email_accounts;
DROP TRIGGER hosting_resource_only ON email_forwarders;
DROP TRIGGER hosting_resource_only ON subdomains;
DROP FUNCTION hosting_resource_only();
