-- The verdict callback now requires CSM's per-request nonce and answers a
-- nonce once per node, so a captured request cannot be replayed inside
-- its five-minute timestamp window. Rows written before this migration
-- have no nonce; NULLs never collide in the unique index.
ALTER TABLE csm_verdicts ADD COLUMN nonce TEXT;

CREATE UNIQUE INDEX csm_verdicts_node_nonce_idx
    ON csm_verdicts (node_id, nonce);

-- Retention prunes verdicts by created_at alone.
CREATE INDEX csm_verdicts_created_idx
    ON csm_verdicts (created_at);
