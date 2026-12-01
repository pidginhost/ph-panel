-- Replace the original UNIQUE(name) with a partial unique index that
-- excludes soft-deleted rows. Without this, deleting a domain and
-- re-adding the same name fails with "domain_already_exists" because
-- the deleted-but-retained row still occupies the slot.
--
-- Soft-delete is preserved on purpose: the row keeps history (DNS
-- changes, billing logs) and only stops being visible in the tenant's
-- active list. The exclusion just lets a fresh tenant claim the
-- name. Caught when re-adding a deleted domain failed.
ALTER TABLE domains DROP CONSTRAINT IF EXISTS domains_name_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_domains_name_active
    ON domains(name)
    WHERE status <> 'deleted';
