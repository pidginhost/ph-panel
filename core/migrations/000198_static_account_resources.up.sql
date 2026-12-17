ALTER TABLE accounts ADD CONSTRAINT static_account_resources
    CHECK (kind <> 'static' OR (runtime_name = 'static' AND runtime_version = '' AND db_cluster_id IS NULL));

-- Importers and administrative repairs can bypass the account HTTP routes.
-- The account kind is immutable, so the foreign key and this read suffice.
CREATE FUNCTION hosting_resource_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM accounts WHERE id = NEW.account_id AND kind = 'static') THEN
        RAISE EXCEPTION 'not_available_on_static' USING ERRCODE = 'check_violation', CONSTRAINT = 'hosting_resource_only';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON cron_jobs FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON installed_apps FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON databases FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON database_users FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON email_accounts FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON email_forwarders FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
CREATE TRIGGER hosting_resource_only BEFORE INSERT OR UPDATE OF account_id ON subdomains FOR EACH ROW EXECUTE FUNCTION hosting_resource_only();
