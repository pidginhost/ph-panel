-- Replace the original UNIQUE(username) with a partial unique index
-- that excludes soft-deleted rows. Without this, terminating an
-- account leaves the user row in status='deleted' but its
-- username still occupies the slot, and re-creating an account
-- with the same username (a common test / re-onboarding pattern)
-- fails with "duplicate key value violates unique constraint
-- users_username_key" 23505.
--
-- Mirrors what migration 000045 already did for domains.name. Soft-
-- delete on users is preserved on purpose (audit trail, login
-- history, billing references).
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_username_key;
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username_active
    ON users(username)
    WHERE status <> 'deleted';
