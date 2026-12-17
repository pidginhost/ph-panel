-- Refuse a downgrade while direct clients exist. Never convert their scope.
ALTER TABLE service_clients
    ALTER COLUMN reseller_id SET NOT NULL,
    DROP CONSTRAINT service_provider_scope,
    DROP COLUMN node_id,
    DROP COLUMN owner_id;
