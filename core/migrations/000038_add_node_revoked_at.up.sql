-- revoked_at is the operator's escape hatch for a compromised or
-- retired node. A non-NULL value causes the panel's gRPC server to
-- refuse mTLS connections whose client cert CN matches the node id.
--
-- We do NOT immediately delete the node row because audit + recovery
-- require the record to survive — unrevocation is a one-line UPDATE
-- (via phpanelctl) rather than a recovery dance.
ALTER TABLE nodes
    ADD COLUMN revoked_at TIMESTAMPTZ;

-- Partial index on non-NULL rows only. Active fleets typically have
-- zero revoked nodes, so the full-table index would be almost empty
-- and only useful for the cold "list all revoked nodes" admin query.
CREATE INDEX idx_nodes_revoked ON nodes(revoked_at) WHERE revoked_at IS NOT NULL;
