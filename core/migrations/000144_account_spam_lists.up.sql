-- Per-tenant spam allow/block lists and an optional score override,
-- pushed into the agent's MailSpamPolicy. Empty arrays / 0 threshold
-- mean "use the mode defaults with no custom senders".
ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS spam_allowlist        TEXT[]           NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS spam_blocklist        TEXT[]           NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS spam_score_threshold  DOUBLE PRECISION NOT NULL DEFAULT 0;
