ALTER TABLE accounts
    DROP CONSTRAINT IF EXISTS accounts_spam_score_threshold_check,
    DROP CONSTRAINT IF EXISTS accounts_spam_blocklist_size_check,
    DROP CONSTRAINT IF EXISTS accounts_spam_allowlist_size_check;
