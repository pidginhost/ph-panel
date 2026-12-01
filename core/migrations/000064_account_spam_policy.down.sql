ALTER TABLE accounts
    DROP COLUMN IF EXISTS spam_subject_prefix,
    DROP COLUMN IF EXISTS spam_filter_mode;

