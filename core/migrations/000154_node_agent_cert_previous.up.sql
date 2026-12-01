-- Revocation is per certificate: the handshake accepts the leaf whose
-- fingerprint is recorded in agent_cert_fingerprint, not any leaf the CA
-- ever signed for the node. A renewal records the leaf that
-- authenticated it here so the agent keeps working until it has stored
-- the new cert, and for no longer than agent_cert_prev_valid_until.
-- Bootstrap clears both columns.
ALTER TABLE nodes
    ADD COLUMN agent_cert_prev_fingerprint TEXT,
    ADD COLUMN agent_cert_prev_valid_until TIMESTAMPTZ;
