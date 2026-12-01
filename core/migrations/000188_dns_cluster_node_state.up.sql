-- Per-node DNS cluster reconciliation state. The sealed desired request is
-- the exact snapshot sent for desired_generation and the only thing a retry
-- resends. A node needs a new snapshot built while dirty_revision is ahead
-- of reconciled_revision; a worker clears only the revision it captured.
-- claim_token fences every write a worker makes under its lease.
CREATE TABLE dns_cluster_node_state (
    node_id              UUID PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    desired_generation   BIGINT NOT NULL DEFAULT 0 CHECK (desired_generation >= 0),
    desired_digest       BYTEA CHECK (octet_length(desired_digest) = 32),
    desired_request_enc  BYTEA,
    desired_primary      BOOLEAN NOT NULL DEFAULT false,
    applied_generation   BIGINT NOT NULL DEFAULT 0 CHECK (applied_generation >= 0),
    applied_digest       BYTEA CHECK (octet_length(applied_digest) = 32),
    -- The sealed request the agent last applied: the baseline that decides
    -- whether a snapshot adds access.
    applied_request_enc  BYTEA,
    -- When the agent first reported applied_generation as applied.
    applied_at           TIMESTAMPTZ,
    last_state           TEXT NOT NULL DEFAULT 'idle' CHECK (last_state IN (
                             'idle', 'sending', 'in_progress', 'applied', 'conflicts',
                             'failed', 'blocked', 'rejected', 'waiting', 'stale')),
    last_reason          TEXT NOT NULL DEFAULT '',
    applied_zones        BIGINT NOT NULL DEFAULT 0 CHECK (applied_zones >= 0),
    conflict_count       BIGINT NOT NULL DEFAULT 0 CHECK (conflict_count >= 0),
    failed_zones         BIGINT NOT NULL DEFAULT 0 CHECK (failed_zones >= 0),
    conflicts            JSONB NOT NULL DEFAULT '[]',
    last_result_at       TIMESTAMPTZ,
    dirty_revision       BIGINT NOT NULL DEFAULT 0,
    reconciled_revision  BIGINT NOT NULL DEFAULT 0,
    next_attempt_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    attempts             INT NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    incompatible         BOOLEAN NOT NULL DEFAULT false,
    incompatible_version TEXT NOT NULL DEFAULT '',
    claim_token          UUID,
    claim_expires_at     TIMESTAMPTZ,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((desired_generation = 0) = (desired_request_enc IS NULL)),
    CHECK ((desired_generation = 0) = (desired_digest IS NULL))
);

CREATE INDEX dns_cluster_node_state_due ON dns_cluster_node_state (next_attempt_at);

-- Why the zone's latest publication attempt failed, empty once it passed,
-- and why it waits without failing (its primary has not applied the
-- cluster role for the current publishers yet). A zone with nothing to do
-- now (confirmed at its current revision and primary, on a node without
-- DNS, or waiting for its primary) is parked at 'infinity', so the due
-- index range never holds it. A new revision makes it due in its own row
-- update; owner, DNS and primary changes go through the wake inbox below;
-- the reconciler's five-minute sweep un-parks anything a lost wake left.
-- publication_waits_primary marks the zones parked until their primary
-- applies its role; only those wake on a primary apply or fleet change.
ALTER TABLE dns_zones
    ADD COLUMN publication_last_error    TEXT NOT NULL DEFAULT '',
    ADD COLUMN publication_wait_reason   TEXT NOT NULL DEFAULT '',
    ADD COLUMN publication_waits_primary BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX dns_zones_publication_due ON dns_zones (publication_next_attempt_at);
CREATE INDEX dns_zones_waiting_for_primary ON dns_zones (domain_id) WHERE publication_waits_primary;

CREATE FUNCTION dns_zone_revision_due() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.publication_next_attempt_at := LEAST(NEW.publication_next_attempt_at, NOW());
    RETURN NEW;
END;
$$;
CREATE TRIGGER dns_zone_revision_due
    BEFORE UPDATE OF serial ON dns_zones
    FOR EACH ROW WHEN (OLD.serial IS DISTINCT FROM NEW.serial)
    EXECUTE FUNCTION dns_zone_revision_due();

-- Publication wakes: which parked zones to make due. kind 'owner' names a
-- domain, an account or a node whose DNS setting changed, and wakes every
-- zone it owns; 'primary' names a node that applied a new snapshot and
-- wakes only its zones waiting for their primary; 'fleet' wakes every zone
-- waiting for its primary. Like the marks inbox, writing one takes no zone
-- row lock, so owner changes never lock zones against record edits.
CREATE TABLE dns_zone_publication_wakes (
    id         BIGSERIAL PRIMARY KEY,
    kind       TEXT NOT NULL CHECK (kind IN ('owner', 'primary', 'fleet')),
    domain_id  UUID,
    account_id UUID,
    node_id    UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE FUNCTION dns_zone_publication_wake() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME = 'domains' THEN
        INSERT INTO dns_zone_publication_wakes (kind, domain_id) VALUES ('owner', NEW.id);
    ELSIF TG_TABLE_NAME = 'accounts' THEN
        INSERT INTO dns_zone_publication_wakes (kind, account_id) VALUES ('owner', NEW.id);
    ELSIF TG_TABLE_NAME = 'nodes' THEN
        INSERT INTO dns_zone_publication_wakes (kind, node_id) VALUES ('owner', NEW.id);
    ELSIF TG_TABLE_NAME = 'dns_cluster_node_state' THEN
        INSERT INTO dns_zone_publication_wakes (kind, node_id) VALUES ('primary', NEW.node_id);
    ELSE
        INSERT INTO dns_zone_publication_wakes (kind) VALUES ('fleet');
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER dns_zone_wake_domain_owner
    AFTER UPDATE OF account_id ON domains
    FOR EACH ROW WHEN (OLD.account_id IS DISTINCT FROM NEW.account_id)
    EXECUTE FUNCTION dns_zone_publication_wake();
CREATE TRIGGER dns_zone_wake_account_node
    AFTER UPDATE OF node_id ON accounts
    FOR EACH ROW WHEN (OLD.node_id IS DISTINCT FROM NEW.node_id)
    EXECUTE FUNCTION dns_zone_publication_wake();
CREATE TRIGGER dns_zone_wake_node_dns
    AFTER UPDATE OF dns_enabled ON nodes
    FOR EACH ROW WHEN (OLD.dns_enabled IS DISTINCT FROM NEW.dns_enabled)
    EXECUTE FUNCTION dns_zone_publication_wake();
-- A primary that applied a new snapshot may now allow its publishers.
CREATE TRIGGER dns_zone_wake_primary_applied
    AFTER UPDATE OF applied_request_enc ON dns_cluster_node_state
    FOR EACH ROW WHEN (OLD.applied_request_enc IS DISTINCT FROM NEW.applied_request_enc)
    EXECUTE FUNCTION dns_zone_publication_wake();
-- A new publisher set changes what every primary must allow.
CREATE TRIGGER dns_zone_wake_fleet_nameservers
    AFTER INSERT OR UPDATE ON system_settings
    FOR EACH ROW WHEN (NEW.key = 'dns.nameservers')
    EXECUTE FUNCTION dns_zone_publication_wake();

-- Dirty marks are an inbox the reconciler folds into the state rows; a NULL
-- node_id marks every node. Writing one takes no lock another transaction
-- can hold, so any transaction can mark in its own commit.
CREATE TABLE dns_cluster_dirty_marks (
    id         BIGSERIAL PRIMARY KEY,
    node_id    UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Every change that can alter any node's snapshot marks every node in the
-- same transaction; the worker's digest comparison drops the no-ops.
CREATE FUNCTION dns_cluster_mark_all_dirty() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO dns_cluster_dirty_marks (node_id) VALUES (NULL);
    RETURN NULL;
END;
$$;

CREATE TRIGGER dns_cluster_zone_inventory
    AFTER INSERT OR DELETE ON dns_zones
    FOR EACH STATEMENT EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_cluster_zone_confirmed
    AFTER UPDATE OF primary_confirmed_at ON dns_zones
    FOR EACH ROW WHEN (OLD.primary_confirmed_at IS DISTINCT FROM NEW.primary_confirmed_at)
    EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_cluster_domain_owner
    AFTER UPDATE OF name, account_id ON domains
    FOR EACH ROW WHEN (OLD.name IS DISTINCT FROM NEW.name OR OLD.account_id IS DISTINCT FROM NEW.account_id)
    EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_cluster_account_node
    AFTER UPDATE OF node_id ON accounts
    FOR EACH ROW WHEN (OLD.node_id IS DISTINCT FROM NEW.node_id)
    EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_cluster_node_addresses
    AFTER UPDATE OF ip_address, ipv6_address, dns_enabled ON nodes
    FOR EACH ROW WHEN (OLD.ip_address IS DISTINCT FROM NEW.ip_address
                       OR OLD.ipv6_address IS DISTINCT FROM NEW.ipv6_address
                       OR OLD.dns_enabled IS DISTINCT FROM NEW.dns_enabled)
    EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_cluster_fleet_nameservers
    AFTER INSERT OR UPDATE ON system_settings
    FOR EACH ROW WHEN (NEW.key = 'dns.nameservers')
    EXECUTE FUNCTION dns_cluster_mark_all_dirty();
