DROP INDEX IF EXISTS csm_verdicts_created_idx;
ALTER TABLE csm_verdicts DROP COLUMN IF EXISTS nonce;
