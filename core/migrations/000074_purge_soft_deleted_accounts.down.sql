-- Re-creating purged rows is not possible: the original row data is
-- gone and the cascade wiped every dependent record. Down migration
-- is a no-op so rollback does not fail.
SELECT 1;
