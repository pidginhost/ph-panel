DROP INDEX IF EXISTS csm_findings_seen_idx;
ALTER TABLE csm_findings
    DROP COLUMN IF EXISTS account_id,
    DROP COLUMN IF EXISTS attacker;
