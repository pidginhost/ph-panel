-- CSM integration state. The agent renders these secrets into its CSM
-- drop-in; the panel keeps encrypted copies so it can verify signed findings,
-- answer verdict callbacks, and authenticate the upstream threat-intel lookup.
CREATE TABLE csm_agent_secrets (
    node_id             UUID PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    webui_token_hash    BYTEA NOT NULL,
    webui_token_enc     BYTEA NOT NULL,
    webhook_hmac_hash   BYTEA NOT NULL,
    webhook_hmac_enc    BYTEA NOT NULL,
    upstream_token_hash BYTEA NOT NULL UNIQUE,
    upstream_token_enc  BYTEA NOT NULL,
    verdict_hmac_hash   BYTEA NOT NULL,
    verdict_hmac_enc    BYTEA NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX csm_agent_secrets_webhook_hash_idx
    ON csm_agent_secrets (webhook_hmac_hash);

CREATE INDEX csm_agent_secrets_verdict_hash_idx
    ON csm_agent_secrets (verdict_hmac_hash);

-- Signed per-finding webhook ingest. The remote_finding_id is panel-derived
-- from stable CSM fields and dedupes webhook retries for the same node.
CREATE TABLE csm_findings (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id           UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    remote_finding_id TEXT NOT NULL,
    hostname          TEXT NOT NULL DEFAULT '',
    check_name        TEXT NOT NULL,
    severity          INTEGER NOT NULL,
    message           TEXT NOT NULL DEFAULT '',
    details           TEXT NOT NULL DEFAULT '',
    source_ip         TEXT,
    tenant_id         TEXT,
    domain            TEXT,
    mailbox           TEXT,
    payload           JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at       TIMESTAMPTZ NOT NULL,
    first_seen_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_seen_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    occurrences       INTEGER NOT NULL DEFAULT 1,
    UNIQUE (node_id, remote_finding_id)
);

CREATE INDEX csm_findings_node_seen_idx
    ON csm_findings (node_id, last_seen_at DESC);

CREATE INDEX csm_findings_check_seen_idx
    ON csm_findings (check_name, last_seen_at DESC);

CREATE INDEX csm_findings_tenant_seen_idx
    ON csm_findings (tenant_id, last_seen_at DESC)
    WHERE tenant_id IS NOT NULL;

-- Advisory verdict callbacks are append-only audit records. CSM still owns
-- the final local block decision and treats callback errors as fail-open.
CREATE TABLE csm_verdicts (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id    UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    ip         INET NOT NULL,
    reason     TEXT NOT NULL,
    severity   TEXT,
    source     TEXT,
    verdict    TEXT NOT NULL CHECK (verdict IN ('block', 'allow')),
    tenant_id  TEXT,
    note       TEXT,
    payload    JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX csm_verdicts_node_created_idx
    ON csm_verdicts (node_id, created_at DESC);
