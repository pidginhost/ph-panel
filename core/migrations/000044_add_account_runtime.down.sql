ALTER TABLE accounts
    DROP CONSTRAINT IF EXISTS accounts_runtime_name_check;

ALTER TABLE accounts
    DROP COLUMN IF EXISTS runtime_version,
    DROP COLUMN IF EXISTS runtime_name;
