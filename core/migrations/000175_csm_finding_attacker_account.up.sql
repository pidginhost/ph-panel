-- attacker is the cross-host key of CSM's fleet correlation contract: the
-- finding's source address, or the one subnet of a mail or SMTP spray.
-- It stays NULL for findings with no remote source. account_id is the
-- panel account the finding resolved to on the reporting node; tenant_id
-- keeps the text CSM sent. Rows ingested before this migration keep NULL
-- in both and age out with retention.
ALTER TABLE csm_findings
    ADD COLUMN attacker   TEXT,
    ADD COLUMN account_id UUID REFERENCES accounts(id) ON DELETE SET NULL;

CREATE INDEX csm_findings_attacker_seen_idx
    ON csm_findings (attacker, last_seen_at DESC)
    WHERE attacker IS NOT NULL;

-- Serves the admin account filter and the SET NULL on account delete.
CREATE INDEX csm_findings_account_seen_idx
    ON csm_findings (account_id, last_seen_at DESC)
    WHERE account_id IS NOT NULL;

-- The alert rule, the fleet attacker view and retention range over
-- last_seen_at alone.
CREATE INDEX csm_findings_seen_idx
    ON csm_findings (last_seen_at);
