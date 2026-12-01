-- TSIG keys a DNS primary signs zone transfers and NOTIFY with, one row per
-- generation. Rows are never deleted while the node exists. id is a single
-- column handle for the ENCRYPTION_KEY rotation, which updates by one key.
CREATE TABLE dns_cluster_tsig_keys (
    id              UUID NOT NULL DEFAULT gen_random_uuid() UNIQUE,
    primary_node_id UUID NOT NULL REFERENCES nodes(id) ON DELETE RESTRICT,
    generation      INT NOT NULL CHECK (generation >= 1),
    secret_enc      BYTEA NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (primary_node_id, generation)
);
