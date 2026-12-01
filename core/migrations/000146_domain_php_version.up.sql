-- Per-domain PHP version override (MultiPHP). Empty string means the
-- domain inherits the account's runtime_version. No CHECK constraint on
-- the value: valid versions come from the runtime catalog and grow per
-- agent release (same reasoning as accounts.runtime_version in 000044);
-- the API layer validates against the catalog.
ALTER TABLE domains ADD COLUMN php_version TEXT NOT NULL DEFAULT '';
