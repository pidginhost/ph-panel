-- Keep direct database writes inside the desired-state limits enforced by
-- the account API and mail agent. Repair any values written before these
-- constraints existed so the migration can be applied safely.
UPDATE accounts
SET spam_allowlist = spam_allowlist[1:256],
    spam_blocklist = spam_blocklist[1:256],
    spam_score_threshold = CASE
        WHEN spam_score_threshold BETWEEN 0 AND 1000 THEN spam_score_threshold
        ELSE 0
    END
WHERE cardinality(spam_allowlist) > 256
   OR cardinality(spam_blocklist) > 256
   OR NOT (spam_score_threshold BETWEEN 0 AND 1000);

ALTER TABLE accounts
    ADD CONSTRAINT accounts_spam_allowlist_size_check
        CHECK (cardinality(spam_allowlist) <= 256),
    ADD CONSTRAINT accounts_spam_blocklist_size_check
        CHECK (cardinality(spam_blocklist) <= 256),
    ADD CONSTRAINT accounts_spam_score_threshold_check
        CHECK (spam_score_threshold BETWEEN 0 AND 1000);
