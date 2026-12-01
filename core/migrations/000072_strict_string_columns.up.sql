-- Backfill historical NULLs and lock down NOT NULL on string columns the
-- application has always treated as plain Go strings. Production code paths
-- write '' or actual values via the repo layer; the schema permitting NULL
-- caused test seeds to crash the scanner with `converting NULL to string is
-- unsupported`. Aligning the schema with the Go types removes the foot-gun.
UPDATE users SET display_name = '' WHERE display_name IS NULL;
ALTER TABLE users ALTER COLUMN display_name SET DEFAULT '';
ALTER TABLE users ALTER COLUMN display_name SET NOT NULL;

UPDATE accounts SET home_dir = '' WHERE home_dir IS NULL;
ALTER TABLE accounts ALTER COLUMN home_dir SET DEFAULT '';
ALTER TABLE accounts ALTER COLUMN home_dir SET NOT NULL;
