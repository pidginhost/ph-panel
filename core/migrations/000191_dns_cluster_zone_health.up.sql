-- The latest DNS cluster health sample of each zone copy: the zone on its
-- primary and on every publisher that copies it. A sample replaces the
-- whole table and is written only from complete inventories read under
-- one zone ownership view. serial, primary_serial and expires_in are what
-- this sample saw (NULL when it saw nothing); the last_ok columns keep the
-- last complete reading with contents, first_lag_at when the current lag
-- (behind or ahead) was first seen, and first_pending_at when an empty copy
-- that has never held contents was first seen waiting for its first transfer.
CREATE TABLE dns_cluster_zone_health (
    node_id               UUID        NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    zone                  TEXT        NOT NULL,
    state                 TEXT        NOT NULL CHECK (state IN ('equal', 'behind', 'ahead', 'missing', 'expired', 'unknown')),
    serial                BIGINT,
    primary_serial        BIGINT,
    expires_in            INT,
    last_ok_serial        BIGINT,
    last_ok_expires_in    INT,
    last_apply_generation BIGINT,
    last_apply_state      TEXT,
    reason                TEXT        NOT NULL DEFAULT '',
    first_lag_at          TIMESTAMPTZ,
    first_pending_at      TIMESTAMPTZ,
    last_ok_at            TIMESTAMPTZ,
    checked_at            TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (node_id, zone)
);

-- One poller across replicas: whoever holds the lease samples once
-- next_poll_at is due and schedules the next poll five minutes later.
-- participants are the cluster nodes the latest sample saw (publishers,
-- staged candidates and zone primaries); node alerts cover only them.
CREATE TABLE dns_cluster_health_poll (
    id               BOOLEAN     PRIMARY KEY DEFAULT true CHECK (id),
    claim_token      UUID,
    claimant         TEXT        NOT NULL DEFAULT '',
    claim_expires_at TIMESTAMPTZ,
    next_poll_at     TIMESTAMPTZ NOT NULL DEFAULT '-infinity',
    last_poll_at     TIMESTAMPTZ,
    last_error       TEXT        NOT NULL DEFAULT '',
    participants     UUID[]      NOT NULL DEFAULT '{}'
);
INSERT INTO dns_cluster_health_poll DEFAULT VALUES;

-- When the node's current run of retries began: set by the first
-- outcome that schedules a retry, cleared by one that does not. Alerts
-- wait for a problem to last a poll interval instead of reacting to one
-- attempt.
ALTER TABLE dns_cluster_node_state ADD COLUMN problem_since TIMESTAMPTZ;
UPDATE dns_cluster_node_state SET problem_since = NOW() WHERE attempts > 0;

CREATE FUNCTION dns_cluster_problem_since() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.attempts = 0 THEN
        NEW.problem_since := NULL;
    ELSIF NEW.problem_since IS NULL THEN
        NEW.problem_since := NOW();
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER dns_cluster_problem_since
    BEFORE INSERT OR UPDATE ON dns_cluster_node_state
    FOR EACH ROW EXECUTE FUNCTION dns_cluster_problem_since();

-- When the agent's reported cluster state last changed, so one heartbeat
-- is never an alert.
ALTER TABLE node_dns_identity ADD COLUMN state_changed_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE FUNCTION node_dns_identity_state_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' OR NEW.state IS DISTINCT FROM OLD.state THEN
        NEW.state_changed_at := NOW();
    ELSE
        NEW.state_changed_at := OLD.state_changed_at;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER node_dns_identity_state_changed
    BEFORE INSERT OR UPDATE ON node_dns_identity
    FOR EACH ROW EXECUTE FUNCTION node_dns_identity_state_changed();
