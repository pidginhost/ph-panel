-- The panel no longer answers CSM threat-intel lookups, and the agent now
-- keeps the CSM web UI token on the node. Neither secret has a panel-side
-- reader, so the panel stops storing them. Dropping upstream_token_hash
-- drops its unique constraint with it.
ALTER TABLE csm_agent_secrets
    DROP COLUMN IF EXISTS webui_token_hash,
    DROP COLUMN IF EXISTS webui_token_enc,
    DROP COLUMN IF EXISTS upstream_token_hash,
    DROP COLUMN IF EXISTS upstream_token_enc;
