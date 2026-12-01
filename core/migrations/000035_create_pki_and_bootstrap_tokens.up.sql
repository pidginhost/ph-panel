-- PKI material backing the mTLS bootstrap flow.
--
-- pki_material holds two singleton rows, keyed by kind:
--   'ca_root'     — self-signed root CA issued once at first startup
--   'panel_cert'  — panel's own leaf cert (client + server auth), signed by
--                   the root CA at first startup, rotated out-of-band
-- Private keys are AES-256-GCM encrypted with the ENCRYPTION_KEY before
-- persistence.
CREATE TABLE pki_material (
    kind                  TEXT PRIMARY KEY
                                 CHECK (kind IN ('ca_root', 'panel_cert')),
    cert_pem              TEXT NOT NULL,
    private_key_encrypted BYTEA NOT NULL,
    not_before            TIMESTAMPTZ NOT NULL,
    not_after             TIMESTAMPTZ NOT NULL,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Single-use tokens minted by the panel and pasted (out-of-band) into the
-- agent's bootstrap config. Tokens are stored as a SHA-256 hash so a leak
-- of the database row cannot be replayed against an agent.
CREATE TABLE bootstrap_tokens (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    node_id     UUID        NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    token_hash  BYTEA       NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- At most one unconsumed token per node. Re-issuing invalidates prior
-- pending tokens by deleting them (the API layer does this explicitly).
CREATE UNIQUE INDEX idx_bootstrap_tokens_pending
    ON bootstrap_tokens (node_id)
    WHERE consumed_at IS NULL;

CREATE INDEX idx_bootstrap_tokens_token_hash
    ON bootstrap_tokens (token_hash);

-- Persisted outcome of a successful Finalize. bootstrapped_at is the only
-- field agent code needs to consult ("has this node completed bootstrap?");
-- the cert metadata is kept for future revocation and expiry alerting.
ALTER TABLE nodes
    ADD COLUMN agent_cert_fingerprint TEXT,
    ADD COLUMN agent_cert_not_after   TIMESTAMPTZ,
    ADD COLUMN bootstrapped_at        TIMESTAMPTZ;
