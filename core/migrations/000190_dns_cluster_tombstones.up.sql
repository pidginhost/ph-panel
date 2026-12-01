-- A deleted zone stays recorded until every node that held it, or may
-- have accepted it, confirmed the removal. One deletion id covers every
-- holder. Rows outlive the domain, account and node rows on purpose:
-- there are no foreign keys, so nothing cascades them away.
-- primary_delete: 'pending' until the primary applied the durable
-- delete, 'deleted' while its absence is being verified, 'none' for
-- secondary holders, which acknowledge through their removal snapshot
-- (target_generation and target_digest).
CREATE TABLE dns_cluster_tombstones (
    deletion_id       UUID        NOT NULL,
    zone              TEXT        NOT NULL,
    node_id           UUID        NOT NULL,
    account_id        UUID        NOT NULL,
    is_primary        BOOLEAN     NOT NULL,
    tenant_deleted    BOOLEAN     NOT NULL,
    primary_delete    TEXT        NOT NULL CHECK (primary_delete IN ('pending', 'deleted', 'none')),
    target_generation BIGINT      CHECK (target_generation IS NULL OR target_generation > 0),
    target_digest     BYTEA       CHECK (target_digest IS NULL OR octet_length(target_digest) = 32),
    attempts          INT         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    retry_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error        TEXT        NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    acked_at          TIMESTAMPTZ,
    PRIMARY KEY (deletion_id, node_id),
    CHECK ((target_generation IS NULL) = (target_digest IS NULL)),
    CHECK (is_primary = (primary_delete <> 'none'))
);
CREATE INDEX dns_cluster_tombstones_pending_zone ON dns_cluster_tombstones (zone) WHERE acked_at IS NULL;
CREATE INDEX dns_cluster_tombstones_pending_node ON dns_cluster_tombstones (node_id) WHERE acked_at IS NULL;
CREATE INDEX dns_cluster_tombstones_pending_account ON dns_cluster_tombstones (account_id) WHERE acked_at IS NULL;
CREATE INDEX dns_cluster_tombstones_due ON dns_cluster_tombstones (retry_at) WHERE acked_at IS NULL;

-- What was deleted, where and when never changes, and an acknowledgement
-- is final.
CREATE FUNCTION dns_cluster_tombstone_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.deletion_id <> OLD.deletion_id OR NEW.zone <> OLD.zone OR NEW.node_id <> OLD.node_id
       OR NEW.account_id <> OLD.account_id OR NEW.is_primary <> OLD.is_primary
       OR NEW.tenant_deleted <> OLD.tenant_deleted OR NEW.created_at <> OLD.created_at
       OR (OLD.acked_at IS NOT NULL AND NEW.acked_at IS DISTINCT FROM OLD.acked_at) THEN
        RAISE EXCEPTION 'DNS cluster tombstone % for node % is immutable', OLD.deletion_id, OLD.node_id;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER dns_cluster_tombstone_immutable
    BEFORE UPDATE ON dns_cluster_tombstones
    FOR EACH ROW EXECUTE FUNCTION dns_cluster_tombstone_immutable();
