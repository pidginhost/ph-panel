-- The dropped secrets are gone. The columns come back nullable so the rows
-- written since the up migration stay valid.
ALTER TABLE csm_agent_secrets
    ADD COLUMN IF NOT EXISTS webui_token_hash    BYTEA,
    ADD COLUMN IF NOT EXISTS webui_token_enc     BYTEA,
    ADD COLUMN IF NOT EXISTS upstream_token_hash BYTEA UNIQUE,
    ADD COLUMN IF NOT EXISTS upstream_token_enc  BYTEA;
