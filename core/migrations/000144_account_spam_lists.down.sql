ALTER TABLE accounts
    DROP COLUMN IF EXISTS spam_allowlist,
    DROP COLUMN IF EXISTS spam_blocklist,
    DROP COLUMN IF EXISTS spam_score_threshold;
