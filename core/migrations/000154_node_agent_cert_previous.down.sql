ALTER TABLE nodes
    DROP COLUMN IF EXISTS agent_cert_prev_valid_until,
    DROP COLUMN IF EXISTS agent_cert_prev_fingerprint;
