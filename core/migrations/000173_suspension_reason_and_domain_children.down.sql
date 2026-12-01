-- The retired mail and subdomain rows stay retired: the nodes may already
-- have dropped them, and restoring them would bring back what removal took.
ALTER TABLE accounts DROP COLUMN IF EXISTS suspension_reason;
