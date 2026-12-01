-- DNS names compare case-insensitively (RFC 4343), so the one-live-row-
-- per-name rule has to as well. Before this, "Example.COM" could be added
-- next to another account's "example.com", and web, DNS and SSL then acted
-- on both.

-- Block concurrent inserts between the cleanup and the index build.
LOCK TABLE domains IN SHARE ROW EXCLUSIVE MODE;

-- Existing rows that differ only in case: the earliest created row (lowest
-- id on a tie) keeps the name, because only the first of them could have
-- been added legitimately. The others get the soft delete the domain API
-- uses. A migration cannot reach the agents, so a retired row's site stays
-- on its node until an operator deletes it from the admin Orphans page,
-- where the orphan scan reports it. Stored names are not rewritten.
UPDATE domains d
SET status = 'deleted', updated_at = NOW()
FROM (
    SELECT id,
           row_number() OVER (PARTITION BY lower(name) ORDER BY created_at, id) AS rank
    FROM domains
    WHERE status <> 'deleted'
) ranked
WHERE d.id = ranked.id
  AND ranked.rank > 1;

DROP INDEX IF EXISTS idx_domains_name_active;
CREATE UNIQUE INDEX idx_domains_name_lower_active
    ON domains (lower(name))
    WHERE status <> 'deleted';
