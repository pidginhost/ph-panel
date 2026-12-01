-- Alerts derived from node_events + pki_material per ROADMAP #11.
--
-- The evaluator runs on a 5-minute ticker. Each rule produces a fact set
-- keyed by (rule, scope_key); the diff against `alerts` drives state
-- transitions: insert on first fire, bump last_fired_at while still firing,
-- stamp resolved_at when the fact disappears. UNIQUE (rule, scope_key) is
-- the de-dup primitive — at most one open alert per (rule, scope) at a
-- time, with re-firing after resolution promoting the row back via UPSERT.
CREATE TABLE alerts (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    rule             TEXT NOT NULL,
    scope_key        TEXT NOT NULL,
    node_id          UUID REFERENCES nodes(id) ON DELETE CASCADE,
    severity         TEXT NOT NULL CHECK (severity IN ('warn', 'error')),
    message          TEXT NOT NULL,
    metadata         JSONB NOT NULL DEFAULT '{}'::jsonb,
    first_fired_at   TIMESTAMPTZ NOT NULL,
    last_fired_at    TIMESTAMPTZ NOT NULL,
    resolved_at      TIMESTAMPTZ,
    silenced_reason  TEXT,
    last_notified_at TIMESTAMPTZ,
    notify_count     INTEGER NOT NULL DEFAULT 0,
    UNIQUE (rule, scope_key)
);

-- Hot path: notifier picks unresolved rows ordered by last_fired_at.
CREATE INDEX alerts_unresolved_idx
    ON alerts (rule, last_fired_at DESC)
    WHERE resolved_at IS NULL;

-- Admin UI "alerts on this node" lookup.
CREATE INDEX alerts_node_idx ON alerts (node_id, last_fired_at DESC);

-- Channel configurations are encrypted at rest with the panel's
-- ENCRYPTION_KEY (AES-256-GCM via core/internal/crypto). Plaintext shape
-- depends on `kind` — for webhook: {"url": "...", "secret": "..."}.
-- The CHECK on `kind` is widened in a follow-up migration when SMTP lands.
CREATE TABLE alert_channels (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name         TEXT NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('webhook')),
    config_enc   BYTEA NOT NULL,
    enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    min_severity TEXT NOT NULL DEFAULT 'warn'
        CHECK (min_severity IN ('warn', 'error')),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Append-only audit trail of every delivery attempt. The notifier consults
-- this table to decide whether a still-firing alert is due for re-notify
-- (via alerts.last_notified_at) and operators consult it to confirm a
-- webhook reached its target.
CREATE TABLE alert_deliveries (
    id           BIGSERIAL PRIMARY KEY,
    alert_id     UUID NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
    channel_id   UUID NOT NULL REFERENCES alert_channels(id) ON DELETE CASCADE,
    state        TEXT NOT NULL CHECK (state IN ('firing', 'resolved')),
    delivered_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status       TEXT NOT NULL CHECK (status IN ('sent', 'failed')),
    http_status  INTEGER,
    error        TEXT
);

CREATE INDEX alert_deliveries_alert_idx
    ON alert_deliveries (alert_id, delivered_at DESC);
