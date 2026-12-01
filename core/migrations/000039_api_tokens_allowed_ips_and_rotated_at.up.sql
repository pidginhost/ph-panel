-- allowed_ips: optional list of CIDR ranges (or single-host /32 masks)
-- the token may be presented from. Empty/NULL means "any origin" so
-- the column is backwards-compatible with tokens issued before this
-- migration. CIDR type (rather than INET) because the values are
-- ranges by intent; PostgreSQL rejects host bits under a mask, which
-- is exactly the validation we want at the data layer.
--
-- rotated_at: set by the /rotate endpoint when an operator requests
-- a fresh plaintext without changing the token's identity (id, name,
-- scopes, expires_at, allowlist all preserved). NULL on create, moved
-- to NOW() on each rotation so the admin UI can show "last rotated"
-- alongside created_at.
ALTER TABLE api_tokens
    ADD COLUMN allowed_ips CIDR[] NOT NULL DEFAULT '{}',
    ADD COLUMN rotated_at  TIMESTAMPTZ;
