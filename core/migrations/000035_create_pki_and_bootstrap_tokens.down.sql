ALTER TABLE nodes
    DROP COLUMN IF EXISTS bootstrapped_at,
    DROP COLUMN IF EXISTS agent_cert_not_after,
    DROP COLUMN IF EXISTS agent_cert_fingerprint;

DROP TABLE IF EXISTS bootstrap_tokens;
DROP TABLE IF EXISTS pki_material;
