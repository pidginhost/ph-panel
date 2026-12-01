DROP INDEX IF EXISTS idx_nodes_provision_state;
DROP INDEX IF EXISTS idx_nodes_provider_id;
ALTER TABLE nodes
    DROP COLUMN IF EXISTS provision_spec,
    DROP COLUMN IF EXISTS provision_error,
    DROP COLUMN IF EXISTS provision_state,
    DROP COLUMN IF EXISTS provider_vm_id,
    DROP COLUMN IF EXISTS provider_id;

DROP TABLE IF EXISTS providers;
