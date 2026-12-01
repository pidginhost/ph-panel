-- A fleet nameserver edit that adds publishers is staged: the new nodes
-- receive every zone as candidates and the setting is written only once
-- they hold all of it. Canceled stages keep their candidates until each
-- acknowledged its cleanup.
CREATE TABLE dns_ns_stage_jobs (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- dns.nameservers revision the stage replaces; 0 when none was set.
    base_revision       BIGINT NOT NULL CHECK (base_revision >= 0),
    -- Proposed list, the same {name, node_id} entries the setting stores.
    entries             JSONB NOT NULL CHECK (jsonb_typeof(entries) = 'array'
                            AND jsonb_array_length(entries) BETWEEN 1 AND 4),
    -- Nodes the stage adds as publishers; kept for cancellation cleanup.
    candidates          UUID[] NOT NULL CHECK (cardinality(candidates) BETWEEN 1 AND 4),
    phase               TEXT NOT NULL DEFAULT 'staging'
                            CHECK (phase IN ('staging', 'canceling', 'activated', 'canceled')),
    blocked_reason      TEXT NOT NULL DEFAULT '',
    zones_total         INT NOT NULL DEFAULT 0 CHECK (zones_total >= 0),
    zones_ready         INT NOT NULL DEFAULT 0 CHECK (zones_ready >= 0 AND zones_ready <= zones_total),
    -- Inventory fingerprint and per-node desired generations of the latest
    -- verification pass; activation discards evidence when they changed.
    fingerprint         BYTEA CHECK (fingerprint IS NULL OR octet_length(fingerprint) = 32),
    target_generations  JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(target_generations) = 'object'),
    activated_revision  BIGINT CHECK (activated_revision IS NULL OR activated_revision > 0),
    -- Set once every participant applied the activated publisher set.
    converged_at        TIMESTAMPTZ,
    claim_token         UUID,
    claim_expires_at    TIMESTAMPTZ,
    created_by          UUID REFERENCES users(id) ON DELETE SET NULL,
    canceled_by         UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    checked_at          TIMESTAMPTZ,
    activated_at        TIMESTAMPTZ,
    cancel_requested_at TIMESTAMPTZ,
    canceled_at         TIMESTAMPTZ,
    CHECK ((phase = 'activated') = (activated_at IS NOT NULL AND activated_revision IS NOT NULL)),
    CHECK ((phase IN ('canceling', 'canceled')) = (cancel_requested_at IS NOT NULL)),
    CHECK ((phase = 'canceled') = (canceled_at IS NOT NULL)),
    CHECK (converged_at IS NULL OR phase = 'activated'),
    CHECK ((claim_token IS NULL) = (claim_expires_at IS NULL))
);

-- One unfinished (staging or canceling) stage at a time.
CREATE UNIQUE INDEX dns_ns_stage_jobs_one_unfinished ON dns_ns_stage_jobs ((true))
    WHERE phase IN ('staging', 'canceling');
CREATE INDEX dns_ns_stage_jobs_created ON dns_ns_stage_jobs (created_at DESC, id DESC);

-- Starting, canceling or activating a stage changes the publisher set every
-- snapshot and publication barrier is built from.
CREATE TRIGGER dns_cluster_ns_stage_inserted
    AFTER INSERT ON dns_ns_stage_jobs
    FOR EACH ROW EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_cluster_ns_stage_phase
    AFTER UPDATE OF phase ON dns_ns_stage_jobs
    FOR EACH ROW WHEN (OLD.phase IS DISTINCT FROM NEW.phase)
    EXECUTE FUNCTION dns_cluster_mark_all_dirty();
CREATE TRIGGER dns_zone_wake_ns_stage_inserted
    AFTER INSERT ON dns_ns_stage_jobs
    FOR EACH ROW EXECUTE FUNCTION dns_zone_publication_wake();
CREATE TRIGGER dns_zone_wake_ns_stage_phase
    AFTER UPDATE OF phase ON dns_ns_stage_jobs
    FOR EACH ROW WHEN (OLD.phase IS DISTINCT FROM NEW.phase)
    EXECUTE FUNCTION dns_zone_publication_wake();
