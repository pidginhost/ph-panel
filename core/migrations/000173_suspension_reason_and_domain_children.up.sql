-- Why the panel suspended an account on its own. 'bandwidth' marks a
-- suspension by the bandwidth cap enforcer, which lifts only those. Empty
-- for an active account and for a suspension an operator set.
ALTER TABLE accounts ADD COLUMN IF NOT EXISTS suspension_reason TEXT NOT NULL DEFAULT '';

-- Domain removal used to leave the domain's mailboxes and subdomains live,
-- and older releases its forwarders too. Retire them as removal now does.
-- A migration cannot reach the nodes, which may still hold them: the orphan
-- scan reports them there for deletion (operator guide, Orphans and drift).
UPDATE email_accounts SET status = 'deleted', updated_at = NOW()
 WHERE status <> 'deleted'
   AND domain_id IN (SELECT id FROM domains WHERE status = 'deleted');
UPDATE subdomains SET status = 'deleted', updated_at = NOW()
 WHERE status <> 'deleted'
   AND domain_id IN (SELECT id FROM domains WHERE status = 'deleted');
DELETE FROM email_forwarders
 WHERE domain_id IN (SELECT id FROM domains WHERE status = 'deleted');
