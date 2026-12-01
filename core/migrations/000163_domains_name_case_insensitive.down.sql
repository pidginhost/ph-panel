-- Rows soft-deleted by the up migration stay deleted.
DROP INDEX IF EXISTS idx_domains_name_lower_active;
CREATE UNIQUE INDEX IF NOT EXISTS idx_domains_name_active
    ON domains(name)
    WHERE status <> 'deleted';
