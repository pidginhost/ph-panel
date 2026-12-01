ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS spam_filter_mode TEXT NOT NULL DEFAULT 'standard',
    ADD COLUMN IF NOT EXISTS spam_subject_prefix TEXT NOT NULL DEFAULT '[SPAM]';

