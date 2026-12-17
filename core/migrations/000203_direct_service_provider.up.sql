-- Direct clients belong to an existing owner and have exactly one node.
-- A reseller client retains the reseller's current node allocation.
ALTER TABLE service_clients
    ALTER COLUMN reseller_id DROP NOT NULL,
    ADD COLUMN owner_id uuid REFERENCES users(id),
    ADD COLUMN node_id uuid REFERENCES nodes(id),
    ADD CONSTRAINT service_provider_scope CHECK (
        (reseller_id IS NOT NULL AND owner_id IS NULL AND node_id IS NULL)
        OR (reseller_id IS NULL AND owner_id IS NOT NULL AND node_id IS NOT NULL)
    );
