DROP INDEX IF EXISTS idx_databases_install_path;
ALTER TABLE databases DROP COLUMN IF EXISTS install_path;
