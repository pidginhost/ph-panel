-- Refuse to relabel deploys made by a service as user sessions on downgrade.
ALTER TABLE static_deploys
    DROP CONSTRAINT static_deploys_source_check,
    ADD CONSTRAINT static_deploys_source_check CHECK (source IN ('session', 'api_token')),
    DROP COLUMN service_credential_id;
ALTER TABLE api_tokens DROP COLUMN service_credential_id;
ALTER TABLE audit_logs DROP COLUMN on_behalf_of, DROP COLUMN actor_credential_id, DROP COLUMN actor_type;
ALTER TABLE accounts DROP COLUMN billing_hold;
DROP TABLE service_removals;
DROP TABLE service_accounts;
DROP TABLE service_credentials;
DROP TABLE service_clients;
